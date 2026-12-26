// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/url"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

const (
	// maxBody holds the biggest config.toml even when each of its bytes is one that
	// JSON writes in six, such as a control character, with room for the rest.
	maxBody       = 6*config.MaxFile + 16<<10
	maxHeaders    = 16 << 10
	headerTimeout = 10 * time.Second
	bodyTimeout   = 10 * time.Second
	uploadTimeout = 10 * time.Minute // a jar sent, of at most mods.MaxJarSize
)

// Backend does what the requests ask for. user is the account of whoever asks,
// according to the kernel. The methods are called concurrently. An *Error
// chooses the status of the response; see writeError for the others.
type Backend interface {
	// Status only looks for the players if it is told to, because that makes
	// Minecraft write a line in its log if there are any.
	Status(players bool) Status
	Start(user string) error
	Stop(user string, o StopOptions) error
	Restart(user string, o StopOptions) error
	// Cancel ends a stop or a restart before Minecraft begins to stop, and returns when
	// it has ended. It refuses if the operation in progress is not the one called id.
	Cancel(user, id string) error
	// Kill refuses if the Minecraft that there is, or the restart, is not the one that o
	// names.
	Kill(user string, o KillOptions) (Killed, error)
	Command(ctx context.Context, user, line string) ([]string, error)
	// Completion returns what completes the commands of the installed game, or nil
	// while there is none.
	Completion() *complete.Data
	// Players returns the people in Minecraft's lists and those who play: these first, then
	// administrators and listed, then banned, and last, with the whitelist off, some that
	// the server has seen.
	Players() (PlayerList, error)
	// PlayersPlan says what applying changes would do, and changes nothing.
	PlayersPlan(ctx context.Context, changes []PlayerChange) (PlayersPlan, error)
	// ApplyPlayers calls on from its own goroutine only and goes on if ctx ends. It fails with
	// ErrNeedsRestart, and nothing done, if a level needs a restart that r does not agree to.
	// Otherwise who fails does not prevent the others, and the error says each of them. With
	// Minecraft stopped it changes the files, and an unknown account is ErrStartFirst.
	ApplyPlayers(ctx context.Context, user string, r ApplyPlayersRequest, on func(Progress)) error
	// MaintenancePlan says what has to be agreed to before closing the server to all but
	// its administrators, or opening it, and changes nothing.
	MaintenancePlan(ctx context.Context, on bool) (MaintenancePlan, error)
	// SetMaintenance calls on from its own goroutine only and goes on if ctx ends.
	SetMaintenance(ctx context.Context, user string, r MaintenanceRequest, on func(Progress)) error
	// KnownPlayers returns the names of the whitelist and of the players that the
	// server has seen, which a command line can complete.
	KnownPlayers() []string
	// Settings returns the value of each setting of settings.Catalog.
	Settings() (Settings, error)
	// SetSetting saves a value. It fails with ErrSettingsChanged if the file is not
	// the one of ch.Revision.
	SetSetting(user string, ch SettingChange) error
	// SetSettings saves all the values of ch, or none. A value that is not valid is
	// an Error with the setting in Keys; it fails with ErrSettingsChanged if a file
	// that would change is not the one of its revision.
	SetSettings(user string, ch SettingsChanges) error
	// SettingsFile returns the content of SettingsConfig or SettingsProperties.
	SettingsFile(name string) (SettingsFile, error)
	// SaveSettingsFile replaces the content of one, if it is valid. It fails with
	// ErrSettingsChanged if the file is not the one of f.Revision.
	SaveSettingsFile(user string, f SettingsFile) error
	// Setup calls on from its own goroutine only. ctx ends if the client leaves.
	Setup(ctx context.Context, user string, r SetupRequest, on func(Progress)) error
	// SetupOptions and SetupPlan only read what the loaders publish. An empty loader
	// is the first one, and an empty version the newest. ctx ends if the client leaves.
	SetupOptions(ctx context.Context, loader string, unstable bool) (SetupOptions, error)
	SetupPlan(ctx context.Context, loader, version string, unstable bool) (SetupPlan, error)
	// SetupVersions has all the versions of which SetupOptions has the newest.
	SetupVersions(ctx context.Context, loader string, unstable bool) (SetupVersions, error)
	// SetupMods asks Modrinth for the mods that a setup suggests; Paper has none.
	SetupMods(ctx context.Context, loader, game string, unstable bool) (SetupMods, error)
	// These are the functions of package logs: Matching, or Before if q is zero,
	// FollowUntil and Search. ctx ends if the client leaves or the server shuts
	// down. Follow only returns nil when there will be no more lines.
	Logs(ctx context.Context, before *logs.Cursor, q logs.Query, limit int) (logs.Page, error)
	Follow(ctx context.Context, from logs.Cursor, emit func(logs.Line) error) error
	SearchLogs(ctx context.Context, q logs.Query, emit func(logs.Line) error) error
	// Backup calls on from its own goroutine only and goes on if ctx ends. Its last step is
	// daemon.backup.done with the ID, the time (RFC 3339) and i18n.Size of the backup.
	Backup(ctx context.Context, user string, r BackupRequest, on func(Progress)) error
	Backups(q backup.Query) (BackupList, error)
	BackupInfo(id string) (backup.Info, error)
	KeepBackup(user, id string) (backup.Info, error)
	// RenameBackup gives a backup a name, or takes it away if name is empty.
	RenameBackup(user, id, name string) (backup.Info, error)
	DeleteBackup(user, id string) error
	// FreeBackups removes nothing, with ErrFreeChanged, unless ids are what an offer
	// made with protect would name now.
	FreeBackups(ctx context.Context, user string, ids []string, protect ...string) error
	BackupPlan(ctx context.Context) (BackupPlan, error)
	RestorePlan(ctx context.Context, id string) (RestorePlan, error)
	// Restore calls on from its own goroutine only and goes on if ctx ends.
	Restore(ctx context.Context, user string, r RestoreRequest, on func(Progress)) error
	DeletePlan(ctx context.Context) (DeletePlan, error)
	// DeleteServer calls on from its own goroutine only and goes on if ctx ends. Its last
	// step is delete.done with the ID of its backup and where the logs went.
	DeleteServer(ctx context.Context, user string, r DeleteRequest, on func(Progress)) error
	// Mods reads the folder of mods or plugins and asks nobody.
	Mods() (Mods, error)
	// ModsPlan says what applying changes would do, and changes nothing.
	ModsPlan(ctx context.Context, changes []state.ModChange) (ModsPlan, error)
	// ApplyMods calls on from its own goroutine only and goes on if ctx ends. It fails with
	// ErrPlanChanged, and nothing touched, if r.Changes would not do what r.Plan said.
	ApplyMods(ctx context.Context, user string, r ApplyModsRequest, on func(Progress)) error
	// CheckMod asks Modrinth now for a newer version of the jar file of the folder, and saves
	// it with what the last look for updates found.
	CheckMod(ctx context.Context, user, file string) (ModCheck, error)
	// UploadMod keeps the jar in body, of size bytes or -1 if not known, to be added as name.
	// It reads at most mods.MaxJarSize of body, and ctx ends if the client leaves.
	UploadMod(ctx context.Context, user, name string, body io.Reader, size int64) (ModUpload, error)
	// SearchMods and ModCard ask Modrinth and save nothing.
	SearchMods(ctx context.Context, q ModQuery) (ModResults, error)
	ModCard(ctx context.Context, q ModQuery) (ModCard, error)
	// Updates is what the last look found, without looking again.
	Updates() (Updates, error)
	// CheckUpdates looks for updates now and saves what it finds. ctx ends if the client leaves.
	CheckUpdates(ctx context.Context, user string) (Updates, error)
	// UpdatePlan and UpgradePlan change nothing: they say what applying the updates or
	// changing the game to version would do.
	UpdatePlan(ctx context.Context) (ChangePlan, error)
	UpgradePlan(ctx context.Context, version string, unstable bool) (ChangePlan, error)
	// ApplyUpdates calls on from its own goroutine only and goes on if ctx ends.
	ApplyUpdates(ctx context.Context, user string, r ApplyRequest, on func(Progress)) error
	// Upgrade calls on from its own goroutine only and goes on if ctx ends.
	Upgrade(ctx context.Context, user string, r UpgradeRequest, on func(Progress)) error
}

type cancelRequest struct {
	ID string `json:"id"`
}

type backupRequest struct {
	ID string `json:"id"`
}

type modRequest struct {
	File string `json:"file"`
}

type renameRequest struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

const maxFree = 10_000

type freeRequest struct {
	IDs     []string `json:"ids"`
	Protect []string `json:"protect,omitempty"`
}

type commandRequest struct {
	Line string `json:"line"`
}

type commandResponse struct {
	Lines []string `json:"lines"`
}

// streamed is one line of the answer to following or searching the logs. The last
// one has Done, and without it the answer is incomplete.
type streamed struct {
	Line   *logs.Line     `json:"line,omitempty"`
	Errors []i18n.Message `json:"errors,omitempty"`
	Done   bool           `json:"done,omitempty"`
}

type errorResponse struct {
	Errors []i18n.Message `json:"errors"`
	Keys   []string       `json:"keys,omitempty"` // see Error
	Free   *FreeOffer     `json:"free,omitempty"` // see Error
}

// NewServer returns the server of the API, for a Unix socket. It has no limit on
// the time of a whole exchange, because some answers take minutes.
func NewServer(b Backend, logger *log.Logger) *http.Server {
	closing, shut := context.WithCancel(context.Background())
	h := &handler{b: b, log: logger, bodyTimeout: bodyTimeout, uploadTimeout: uploadTimeout, closing: closing, conns: make(map[net.Conn]http.ConnState)}
	srv := &http.Server{
		Handler:                      h,
		ConnState:                    h.connState,
		ConnContext:                  withPeer,
		ErrorLog:                     logger,
		ReadHeaderTimeout:            headerTimeout,
		IdleTimeout:                  time.Minute,
		MaxHeaderBytes:               maxHeaders,
		DisableGeneralOptionsHandler: true, // it would answer without our header
	}
	srv.RegisterOnShutdown(shut)
	return srv
}

type handler struct {
	b             Backend
	log           *log.Logger
	bodyTimeout   time.Duration
	uploadTimeout time.Duration
	closing       context.Context // ends when the server starts to shut down

	mu      sync.Mutex
	conns   map[net.Conn]http.ConnState // new and active ones
	running int                         // calls to ServeHTTP, each for one of the active
}

// request is one that passed the common checks.
type request struct {
	*http.Request
	user string
	body []byte
}

// route serves a path, with a function for each method.
type route map[string]func(*handler, *response, *request) error

var routes = map[string]route{
	"/v1/status":        {"GET": (*handler).status},
	"/v1/start":         {"POST": action(Backend.Start)},
	"/v1/stop":          {"POST": stopping(Backend.Stop)},
	"/v1/restart":       {"POST": stopping(Backend.Restart)},
	"/v1/cancel":        {"POST": (*handler).cancel},
	"/v1/kill":          {"POST": (*handler).kill},
	"/v1/command":       {"POST": (*handler).command},
	"/v1/completion":    {"GET": (*handler).completion},
	"/v1/players":       {"GET": (*handler).players},
	"/v1/players/plan":  {"POST": (*handler).playersPlan},
	"/v1/players/apply": {"POST": (*handler).applyPlayers},
	"/v1/players/known": {"GET": (*handler).knownPlayers},
	"/v1/setup":         {"POST": (*handler).setup},

	"/v1/maintenance":      {"POST": (*handler).setMaintenance},
	"/v1/maintenance/plan": {"GET": (*handler).maintenancePlan},

	"/v1/setup/options":  {"GET": (*handler).setupOptions},
	"/v1/setup/plan":     {"GET": (*handler).setupPlan},
	"/v1/setup/versions": {"GET": (*handler).setupVersions},
	"/v1/setup/mods":     {"GET": (*handler).setupMods},
	"/v1/settings":       {"GET": (*handler).settings, "POST": (*handler).setSetting},
	"/v1/settings/batch": {"POST": (*handler).setSettings},
	"/v1/settings/file":  {"GET": (*handler).settingsFile, "PUT": (*handler).saveSettingsFile},

	"/v1/backups":         {"GET": (*handler).backups, "POST": (*handler).backup},
	"/v1/backups/info":    {"GET": (*handler).backupInfo},
	"/v1/backups/keep":    {"POST": (*handler).keepBackup},
	"/v1/backups/rename":  {"POST": (*handler).renameBackup},
	"/v1/backups/delete":  {"POST": (*handler).deleteBackup},
	"/v1/backups/free":    {"POST": (*handler).freeBackups},
	"/v1/backups/plan":    {"GET": (*handler).backupPlan},
	"/v1/backups/restore": {"GET": (*handler).restorePlan, "POST": (*handler).restore},
	"/v1/server/delete":   {"GET": (*handler).deletePlan, "POST": (*handler).deleteServer},

	"/v1/mods":        {"GET": (*handler).mods},
	"/v1/mods/plan":   {"POST": (*handler).modsPlan},
	"/v1/mods/apply":  {"POST": (*handler).applyMods},
	"/v1/mods/check":  {"POST": (*handler).checkMod},
	"/v1/mods/search": {"GET": (*handler).searchMods},
	"/v1/mods/card":   {"GET": (*handler).modCard},
	uploadPath:        {"POST": (*handler).uploadMod},

	"/v1/updates":       {"GET": (*handler).updates},
	"/v1/updates/check": {"POST": (*handler).checkUpdates},
	"/v1/updates/plan":  {"GET": (*handler).updatePlan},
	"/v1/updates/apply": {"POST": (*handler).applyUpdates},
	"/v1/upgrade":       {"POST": (*handler).upgrade},
	"/v1/upgrade/plan":  {"GET": (*handler).upgradePlan},

	"/v1/logs":        {"GET": (*handler).logs},
	"/v1/logs/follow": {"GET": (*handler).follow},
	"/v1/logs/search": {"GET": (*handler).search},
}

// response remembers whether the answer has begun.
type response struct {
	http.ResponseWriter
	begun bool
}

func (w *response) WriteHeader(code int) {
	w.begun = true
	w.ResponseWriter.WriteHeader(code)
}

func (w *response) Write(p []byte) (int, error) {
	w.begun = true
	return w.ResponseWriter.Write(p)
}

// Unwrap is for http.ResponseController.
func (w *response) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (h *handler) ServeHTTP(rw http.ResponseWriter, r *http.Request) {
	h.mu.Lock()
	h.running++
	h.mu.Unlock()
	defer func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.running--
	}()
	w := &response{ResponseWriter: rw}
	w.Header().Set(protocolHeader, strconv.Itoa(Protocol))
	defer func() {
		v := recover()
		if v == nil {
			return
		}
		LogPanic(h.log, fmt.Sprintf("%s %q", r.Method, r.URL.Path), v)
		if w.begun {
			panic(http.ErrAbortHandler) // cut the connection, or it would look complete
		}
		writeError(w, Fail(http.StatusInternalServerError, "api.internal"))
	}()
	if err := h.route(w, r); err != nil {
		writeError(w, err)
	}
}

// LogPanic writes a panic that was recovered in this goroutine, and where it was.
// Each line is an entry of its own, because the logger may not allow line breaks.
func LogPanic(l *log.Logger, where string, v any) {
	l.Printf("panic in %s: %v", where, v)
	for line := range strings.Lines(string(debug.Stack())) {
		l.Print(line)
	}
}

func (h *handler) route(w *response, r *http.Request) error {
	// For the whole body, also if we refuse the request without looking at it:
	// net/http reads what is left of it before it answers.
	http.NewResponseController(w).SetReadDeadline(time.Now().Add(h.bodyTimeout))
	if r.Header.Get(protocolHeader) != strconv.Itoa(Protocol) {
		return &Error{Code: http.StatusBadRequest, Msgs: Messages(ErrProtocol)}
	}
	rt, ok := routes[r.URL.Path]
	if !ok {
		return Fail(http.StatusNotFound, "api.not_found", r.URL.Path)
	}
	serve, ok := rt[r.Method]
	if !ok {
		w.Header().Set("Allow", strings.Join(slices.Sorted(maps.Keys(rt)), ", "))
		return Fail(http.StatusMethodNotAllowed, "api.method", r.URL.Path, r.Method)
	}
	who, ok := r.Context().Value(peerKey{}).(peer)
	if !ok || who.err != nil {
		h.log.Printf("unknown peer: %v", who.err)
		return Fail(http.StatusForbidden, "api.unknown_peer")
	}
	var body []byte
	if r.URL.Path != uploadPath { // that one reads its own
		var err error
		if body, err = h.readBody(w, r); err != nil {
			return err
		}
	}
	return serve(h, w, &request{Request: r, user: accountName(who.uid), body: body})
}

func (h *handler) readBody(w *response, r *http.Request) ([]byte, error) {
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxBody))
	var tooBig *http.MaxBytesError
	if errors.As(err, &tooBig) {
		return nil, Fail(http.StatusRequestEntityTooLarge, "api.too_large")
	}
	if err != nil {
		return nil, Fail(http.StatusBadRequest, "api.bad_request", err.Error())
	}
	// There is nothing left to read, and it would cancel a long request.
	http.NewResponseController(w).SetReadDeadline(time.Time{})
	return body, nil
}

// decoded reads the JSON body of r.
func decoded[T any](r *request) (v T, err error) {
	if err = json.Unmarshal(r.body, &v); err != nil {
		err = Fail(http.StatusBadRequest, "api.bad_request", err.Error())
	}
	return v, err
}

// jsonOf answers err if there is one, else v, or no content if v is nil.
func jsonOf(w *response, v any, err error) error {
	switch {
	case err != nil:
		return err
	case v == nil:
		w.WriteHeader(http.StatusNoContent)
	default:
		writeJSON(w, http.StatusOK, v)
	}
	return nil
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(v) // it fails only if the client left
}

// writeError answers with the status of err if it is an *Error. Any other with a
// translation is a request that the server cannot fulfil in its current state.
func writeError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	var e *Error
	var keys []string
	if errors.As(err, &e) {
		code, keys = e.Code, e.Keys
	} else if translatable(err) {
		code = http.StatusConflict
	}
	writeJSON(w, code, errorResponse{Errors: Messages(err), Keys: keys, Free: freeOf(err)})
}

func freeOf(err error) *FreeOffer {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Free
	}
	return nil
}

func action(do func(Backend, string) error) func(*handler, *response, *request) error {
	return func(h *handler, w *response, r *request) error {
		return jsonOf(w, nil, do(h.b, r.user))
	}
}

// stopping is action for what takes options.
func stopping(do func(Backend, string, StopOptions) error) func(*handler, *response, *request) error {
	return func(h *handler, w *response, r *request) error {
		o, err := decoded[StopOptions](r)
		if err != nil {
			return err
		}
		if !validID(o.ID) {
			return Fail(http.StatusBadRequest, "api.bad_request", "id")
		}
		return action(func(b Backend, user string) error { return do(b, user, o) })(h, w, r)
	}
}

func (h *handler) cancel(w *response, r *request) error {
	req, err := decoded[cancelRequest](r)
	if err != nil {
		return err
	}
	return jsonOf(w, nil, h.b.Cancel(r.user, req.ID))
}

func (h *handler) kill(w *response, r *request) error {
	o, err := decoded[KillOptions](r)
	if err != nil {
		return err
	}
	if !validID(o.Restart) {
		return Fail(http.StatusBadRequest, "api.bad_request", "restart")
	}
	k, err := h.b.Kill(r.user, o)
	return jsonOf(w, k, err)
}

func (h *handler) status(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, h.b.Status(v.Get("players") == "yes"))
	return nil
}

func (h *handler) command(w *response, r *request) error {
	req, err := decoded[commandRequest](r)
	if err != nil {
		return err
	}
	lines, err := h.b.Command(r.Context(), r.user, req.Line)
	return jsonOf(w, commandResponse{Lines: append([]string{}, lines...)}, err)
}

func (h *handler) completion(w *response, r *request) error {
	data := h.b.Completion()
	if data == nil {
		return Fail(http.StatusNotFound, "api.no_completion")
	}
	writeJSON(w, http.StatusOK, Completion{Data: data})
	return nil
}

func (h *handler) players(w *response, r *request) error {
	list, err := h.b.Players()
	return jsonOf(w, list, err)
}

func (h *handler) playersPlan(w *response, r *request) error {
	req, err := decoded[PlayersPlanRequest](r)
	if err != nil {
		return err
	}
	p, err := h.b.PlayersPlan(r.Context(), req.Changes)
	return jsonOf(w, p, err)
}

func (h *handler) applyPlayers(w *response, r *request) error {
	req, err := decoded[ApplyPlayersRequest](r)
	if err != nil {
		return err
	}
	if !validID(req.ID) {
		return Fail(http.StatusBadRequest, "api.bad_request", "id")
	}
	return progress(w, func(send func(Progress)) error { return h.b.ApplyPlayers(r.Context(), r.user, req, send) })
}

func (h *handler) maintenancePlan(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	on, err := strconv.ParseBool(v.Get("on"))
	if err != nil {
		return Fail(http.StatusBadRequest, "api.bad_request", "on")
	}
	p, err := h.b.MaintenancePlan(r.Context(), on)
	return jsonOf(w, p, err)
}

func (h *handler) setMaintenance(w *response, r *request) error {
	body, err := decoded[struct {
		MaintenanceRequest
		On *bool `json:"on"` // false would open the server, so it has to be said
	}](r)
	if err != nil {
		return err
	}
	if body.On == nil {
		return Fail(http.StatusBadRequest, "api.bad_request", "on")
	}
	req := body.MaintenanceRequest
	req.On = *body.On
	if !validID(req.ID) {
		return Fail(http.StatusBadRequest, "api.bad_request", "id")
	}
	return progress(w, func(send func(Progress)) error { return h.b.SetMaintenance(r.Context(), r.user, req, send) })
}

func (h *handler) knownPlayers(w *response, r *request) error {
	writeJSON(w, http.StatusOK, KnownPlayers{Names: append([]string{}, h.b.KnownPlayers()...)})
	return nil
}

func (h *handler) settings(w *response, r *request) error {
	s, err := h.b.Settings()
	return jsonOf(w, s, err)
}

func (h *handler) setSetting(w *response, r *request) error {
	ch, err := decoded[SettingChange](r)
	if err != nil {
		return err
	}
	return jsonOf(w, nil, h.b.SetSetting(r.user, ch))
}

func (h *handler) setSettings(w *response, r *request) error {
	ch, err := decoded[SettingsChanges](r)
	if err != nil {
		return err
	}
	return jsonOf(w, nil, h.b.SetSettings(r.user, ch))
}

func (h *handler) settingsFile(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	f, err := h.b.SettingsFile(v.Get("name"))
	return jsonOf(w, f, err)
}

func (h *handler) saveSettingsFile(w *response, r *request) error {
	f, err := decoded[SettingsFile](r)
	if err != nil {
		return err
	}
	return jsonOf(w, nil, h.b.SaveSettingsFile(r.user, f))
}

func (h *handler) setup(w *response, r *request) error {
	req, err := decoded[SetupRequest](r)
	if err != nil {
		return err
	}
	if len(req.Mods) > MaxSetupMods || slices.ContainsFunc(req.Mods, func(p ModPick) bool {
		return !mods.ValidName(p.Project) || len(p.Version) > mods.MaxNumber
	}) {
		return Fail(http.StatusBadRequest, "api.bad_request", "mods")
	}
	return progress(w, func(send func(Progress)) error { return h.b.Setup(r.Context(), r.user, req, send) })
}

// progress answers with a Progress per line; an error before the first keeps its status.
func progress(w *response, run func(send func(Progress)) error) error {
	enc, rc := json.NewEncoder(w), http.NewResponseController(w)
	send := func(p Progress) {
		if !w.begun {
			w.Header().Set("Content-Type", "application/x-ndjson")
		}
		enc.Encode(p)
		rc.Flush()
	}
	err := run(send)
	if err != nil && !w.begun {
		return err // with its own status
	}
	msgs := Messages(err)
	for i, m := range msgs {
		last := i == len(msgs)-1
		p := Progress{Error: m, Done: last}
		if last {
			p.Free = freeOf(err)
		}
		send(p)
	}
	if err == nil {
		send(Progress{Done: true})
	}
	return nil
}

func backupID(id string) error {
	if !backup.ValidID(id) {
		return Fail(http.StatusBadRequest, "backup.bad_id", logs.Sanitize(id))
	}
	return nil
}

func (h *handler) backups(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	q := backup.Query{Before: v.Get("before"), After: v.Get("after")}
	for _, id := range []string{q.Before, q.After} {
		if id != "" {
			if err := backupID(id); err != nil {
				return err
			}
		}
	}
	if q.Before != "" && q.After != "" {
		return Fail(http.StatusBadRequest, "backup.two_cursors")
	}
	if v.Has("limit") {
		if q.Limit, err = strconv.Atoi(v.Get("limit")); err != nil || q.Limit < 0 || q.Limit > backup.MaxPage {
			return Fail(http.StatusBadRequest, "api.bad_request", "limit")
		}
	}
	list, err := h.b.Backups(q)
	return jsonOf(w, list, err)
}

func (h *handler) backup(w *response, r *request) error {
	req, err := decoded[BackupRequest](r)
	if err != nil {
		return err
	}
	if !validID(req.ID) {
		return Fail(http.StatusBadRequest, "api.bad_request", "id")
	}
	return progress(w, func(send func(Progress)) error { return h.b.Backup(r.Context(), r.user, req, send) })
}

func (h *handler) keepBackup(w *response, r *request) error {
	req, err := decoded[backupRequest](r)
	if err != nil {
		return err
	}
	if err := backupID(req.ID); err != nil {
		return err
	}
	info, err := h.b.KeepBackup(r.user, req.ID)
	return jsonOf(w, info, err)
}

func (h *handler) renameBackup(w *response, r *request) error {
	req, err := decoded[renameRequest](r)
	if err != nil {
		return err
	}
	if err := backupID(req.ID); err != nil {
		return err
	}
	info, err := h.b.RenameBackup(r.user, req.ID, req.Name)
	return jsonOf(w, info, err)
}

func (h *handler) backupInfo(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	if err := backupID(v.Get("id")); err != nil {
		return err
	}
	info, err := h.b.BackupInfo(v.Get("id"))
	return jsonOf(w, info, err)
}

func (h *handler) deleteBackup(w *response, r *request) error {
	req, err := decoded[backupRequest](r)
	if err != nil {
		return err
	}
	if err := backupID(req.ID); err != nil {
		return err
	}
	return jsonOf(w, nil, h.b.DeleteBackup(r.user, req.ID))
}

func (h *handler) freeBackups(w *response, r *request) error {
	req, err := decoded[freeRequest](r)
	if err != nil {
		return err
	}
	if len(req.IDs) == 0 || len(req.IDs) > maxFree {
		return Fail(http.StatusBadRequest, "api.bad_request", "ids")
	}
	for _, id := range slices.Concat(req.IDs, req.Protect) {
		if err := backupID(id); err != nil {
			return err
		}
	}
	return jsonOf(w, nil, h.b.FreeBackups(r.Context(), r.user, req.IDs, req.Protect...))
}

func (h *handler) mods(w *response, r *request) error {
	m, err := h.b.Mods()
	return jsonOf(w, m, err)
}

func (h *handler) checkMod(w *response, r *request) error {
	req, err := decoded[modRequest](r)
	if err == nil && req.File == "" {
		err = Fail(http.StatusBadRequest, "api.bad_request", "file")
	}
	if err != nil {
		return err
	}
	c, err := h.b.CheckMod(r.Context(), r.user, req.File)
	return jsonOf(w, c, err)
}

func (h *handler) searchMods(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	q := ModQuery{Text: v.Get("q"), Loader: v.Get("loader"), Game: v.Get("game")}
	if o := v.Get("offset"); o != "" {
		if q.Offset, err = strconv.Atoi(o); err != nil || q.Offset < 0 {
			return Fail(http.StatusBadRequest, "api.bad_request", "offset")
		}
	}
	found, err := h.b.SearchMods(r.Context(), q)
	return jsonOf(w, found, err)
}

func (h *handler) modCard(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	if v.Get("name") == "" {
		return Fail(http.StatusBadRequest, "api.bad_request", "name")
	}
	card, err := h.b.ModCard(r.Context(), ModQuery{Name: v.Get("name"), Loader: v.Get("loader"), Game: v.Get("game")})
	return jsonOf(w, card, err)
}

// uploadPath is the route whose body is a jar, streamed to the backend.
const uploadPath = "/v1/mods/upload"

func (h *handler) uploadMod(w *response, r *request) error {
	if r.ContentLength > mods.MaxJarSize {
		return Fail(http.StatusRequestEntityTooLarge, "api.too_large")
	}
	v, err := r.query()
	if err != nil {
		return err
	}
	rc := http.NewResponseController(w)
	rc.SetReadDeadline(time.Now().Add(h.uploadTimeout))
	body := &jarBody{r: http.MaxBytesReader(w, r.Body, mods.MaxJarSize), read: func() { rc.SetReadDeadline(time.Time{}) }}
	up, err := h.b.UploadMod(r.Context(), r.user, v.Get("name"), body, r.ContentLength)
	if body.over {
		err = Fail(http.StatusRequestEntityTooLarge, "api.too_large")
	}
	return jsonOf(w, up, err)
}

// jarBody is the body of an upload. It notes whether it went over its limit, and calls read
// once it is read whole: a deadline left would cancel the request.
type jarBody struct {
	r    io.Reader
	read func()
	over bool
}

func (b *jarBody) Read(p []byte) (int, error) {
	n, err := b.r.Read(p)
	if _, ok := errors.AsType[*http.MaxBytesError](err); ok {
		b.over = true
	} else if err == io.EOF {
		b.read()
	}
	return n, err
}

func (h *handler) modsPlan(w *response, r *request) error {
	req, err := decoded[ModsPlanRequest](r)
	if err != nil {
		return err
	}
	p, err := h.b.ModsPlan(r.Context(), req.Changes)
	return jsonOf(w, p, err)
}

func (h *handler) applyMods(w *response, r *request) error {
	req, err := decoded[ApplyModsRequest](r)
	if err != nil {
		return err
	}
	if !validID(req.ID) {
		return Fail(http.StatusBadRequest, "api.bad_request", "id")
	}
	if req.Plan == "" {
		return Fail(http.StatusBadRequest, "api.bad_request", "plan")
	}
	return progress(w, func(send func(Progress)) error { return h.b.ApplyMods(r.Context(), r.user, req, send) })
}

func (h *handler) updates(w *response, r *request) error {
	u, err := h.b.Updates()
	return jsonOf(w, u, err)
}

func (h *handler) checkUpdates(w *response, r *request) error {
	u, err := h.b.CheckUpdates(r.Context(), r.user)
	return jsonOf(w, u, err)
}

func (h *handler) updatePlan(w *response, r *request) error {
	p, err := h.b.UpdatePlan(r.Context())
	return jsonOf(w, p, err)
}

func (h *handler) applyUpdates(w *response, r *request) error {
	req, err := decoded[ApplyRequest](r)
	if err != nil {
		return err
	}
	if !validID(req.ID) {
		return Fail(http.StatusBadRequest, "api.bad_request", "id")
	}
	return progress(w, func(send func(Progress)) error { return h.b.ApplyUpdates(r.Context(), r.user, req, send) })
}

func (h *handler) upgradePlan(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	p, err := h.b.UpgradePlan(r.Context(), v.Get("version"), v.Get("unstable") == "1")
	return jsonOf(w, p, err)
}

func (h *handler) upgrade(w *response, r *request) error {
	req, err := decoded[UpgradeRequest](r)
	if err != nil {
		return err
	}
	if !validID(req.ID) {
		return Fail(http.StatusBadRequest, "api.bad_request", "id")
	}
	return progress(w, func(send func(Progress)) error { return h.b.Upgrade(r.Context(), r.user, req, send) })
}

func (h *handler) backupPlan(w *response, r *request) error {
	p, err := h.b.BackupPlan(r.Context())
	return jsonOf(w, p, err)
}

func (h *handler) restorePlan(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	if err := backupID(v.Get("id")); err != nil {
		return err
	}
	p, err := h.b.RestorePlan(r.Context(), v.Get("id"))
	return jsonOf(w, p, err)
}

func (h *handler) restore(w *response, r *request) error {
	req, err := decoded[RestoreRequest](r)
	if err != nil {
		return err
	}
	if !validID(req.ID) {
		return Fail(http.StatusBadRequest, "api.bad_request", "id")
	}
	if err := backupID(req.Backup); err != nil {
		return err
	}
	return progress(w, func(send func(Progress)) error { return h.b.Restore(r.Context(), r.user, req, send) })
}

func (h *handler) deletePlan(w *response, r *request) error {
	p, err := h.b.DeletePlan(r.Context())
	return jsonOf(w, p, err)
}

func (h *handler) deleteServer(w *response, r *request) error {
	req, err := decoded[DeleteRequest](r)
	if err != nil {
		return err
	}
	if !validID(req.ID) {
		return Fail(http.StatusBadRequest, "api.bad_request", "id")
	}
	return progress(w, func(send func(Progress)) error { return h.b.DeleteServer(r.Context(), r.user, req, send) })
}

func (h *handler) setupOptions(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	o, err := h.b.SetupOptions(r.Context(), v.Get("loader"), v.Get("unstable") == "1")
	return jsonOf(w, o, err)
}

func (h *handler) setupVersions(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	o, err := h.b.SetupVersions(r.Context(), v.Get("loader"), v.Get("unstable") == "1")
	return jsonOf(w, o, err)
}

func (h *handler) setupMods(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	o, err := h.b.SetupMods(r.Context(), v.Get("loader"), v.Get("version"), v.Get("unstable") == "1")
	return jsonOf(w, o, err)
}

func (h *handler) setupPlan(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	p, err := h.b.SetupPlan(r.Context(), v.Get("loader"), v.Get("version"), v.Get("unstable") == "1")
	return jsonOf(w, p, err)
}

// query returns the parameters of a request.
func (r *request) query() (url.Values, error) {
	v, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return nil, Fail(http.StatusBadRequest, "api.bad_request", err.Error())
	}
	return v, nil
}

// cursor reads what cursorParams wrote.
func cursor(v url.Values) (logs.Cursor, error) {
	offset, err := strconv.ParseInt(v.Get("offset"), 10, 64)
	if err != nil {
		return logs.Cursor{}, Fail(http.StatusBadRequest, "api.bad_request", err.Error())
	}
	return logs.Cursor{File: v.Get("file"), Offset: offset, ID: v.Get("id")}, nil
}

func cursorParams(c logs.Cursor) url.Values {
	return url.Values{"file": {c.File}, "offset": {strconv.FormatInt(c.Offset, 10)}, "id": {c.ID}}
}

// query reads what queryParams wrote.
func query(v url.Values) logs.Query { return logs.Query{Text: v.Get("text"), Level: v.Get("level")} }

func queryParams(q logs.Query) url.Values {
	return url.Values{"text": {q.Text}, "level": {q.Level}}
}

// untilClosing returns a context that ends if the client leaves or the server
// shuts down.
func (h *handler) untilClosing(r *request) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(r.Context())
	stop := context.AfterFunc(h.closing, cancel)
	return ctx, func() { stop(); cancel() }
}

func (h *handler) logs(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	limit, err := strconv.Atoi(v.Get("limit"))
	if err != nil {
		return Fail(http.StatusBadRequest, "api.bad_request", err.Error())
	}
	var before *logs.Cursor
	if v.Has("file") {
		c, err := cursor(v)
		if err != nil {
			return err
		}
		before = &c
	}
	ctx, cancel := h.untilClosing(r)
	defer cancel()
	page, err := h.b.Logs(ctx, before, query(v), limit)
	if err != nil && h.closing.Err() != nil {
		return Fail(http.StatusServiceUnavailable, "api.interrupted")
	}
	if err != nil {
		return err
	}
	writeJSON(w, http.StatusOK, page)
	return nil
}

func (h *handler) follow(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	from, err := cursor(v)
	if err != nil {
		return err
	}
	h.stream(w, r, func(ctx context.Context, emit func(logs.Line) error) error { return h.b.Follow(ctx, from, emit) })
	return nil
}

func (h *handler) search(w *response, r *request) error {
	v, err := r.query()
	if err != nil {
		return err
	}
	h.stream(w, r, func(ctx context.Context, emit func(logs.Line) error) error {
		return h.b.SearchLogs(ctx, query(v), emit)
	})
	return nil
}

// stream sends the lines that run emits. emit does not return until the line is in
// the socket, so a client that does not read holds run instead of filling memory.
func (h *handler) stream(w *response, r *request, run func(context.Context, func(logs.Line) error) error) {
	ctx, cancel := h.untilClosing(r)
	defer cancel()
	enc, rc := json.NewEncoder(w), http.NewResponseController(w)
	// Writing to a client that does not read would not end.
	defer context.AfterFunc(ctx, func() { rc.SetWriteDeadline(time.Now()) })()

	w.Header().Set("Content-Type", "application/x-ndjson")
	w.WriteHeader(http.StatusOK)
	rc.Flush() // the first line can take hours
	err := run(ctx, func(l logs.Line) error {
		if err := enc.Encode(streamed{Line: &l}); err != nil {
			return err
		}
		return rc.Flush()
	})
	if ctx.Err() == nil {
		enc.Encode(streamed{Errors: Messages(err), Done: true})
	}
}
