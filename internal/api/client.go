// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

const (
	maxResponse    = 8 << 20
	maxProgress    = 1 << 20 // one line
	expectContinue = 10 * time.Second
)

// Client talks to the service. Its methods are safe for concurrent use. Besides
// ErrNoDaemon, ErrPermission, ErrProtocol and ErrInterrupted, they return an
// *Error with what the service said.
type Client struct{ http http.Client }

// Dial returns a client for the service behind socket. It does not connect until
// it is used.
func Dial(socket string) *Client {
	var d net.Dialer
	return &Client{http: http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return d.DialContext(ctx, "unix", socket)
		},
		// Connecting costs nothing here, and a kept connection could be closed by
		// the other side just when a command goes into it.
		DisableKeepAlives: true,
		// A jar is sent once the service has looked at its request, so that a refusal
		// reaches the client instead of a connection cut while it sends.
		ExpectContinueTimeout: expectContinue,
	}}}
}

// Status returns everything but the players. It costs little.
func (c *Client) Status(ctx context.Context) (Status, error) {
	var st Status
	err := c.call(ctx, http.MethodGet, "/v1/status", nil, &st)
	return st, err
}

// StatusWithPlayers is Status with the players. It can take almost a second, and if
// there are any Minecraft writes them in its log each time.
func (c *Client) StatusWithPlayers(ctx context.Context) (Status, error) {
	var st Status
	err := c.call(ctx, http.MethodGet, "/v1/status?players=yes", nil, &st)
	return st, err
}

// Start starts Minecraft and waits until it is ready, or returns why it is not.
func (c *Client) Start(ctx context.Context) error {
	return knownError(c.call(ctx, http.MethodPost, "/v1/start", nil, nil))
}

// Stop tells the players, gives them some time and waits until Minecraft has stopped.
// It goes on in the service even if ctx ends: see Cancel. If Minecraft was not running
// it returns ErrAlreadyStopped.
func (c *Client) Stop(ctx context.Context, o StopOptions) error {
	return knownError(c.call(ctx, http.MethodPost, "/v1/stop", o, nil))
}

// Restart is Stop and Start.
func (c *Client) Restart(ctx context.Context, o StopOptions) error {
	return knownError(c.call(ctx, http.MethodPost, "/v1/restart", o, nil))
}

// Cancel ends the stop or the restart called id and returns when it has ended, with
// Minecraft as it was. It fails if that operation has ended or Minecraft has begun to stop:
// see ErrOtherOperation and ErrTooLate.
func (c *Client) Cancel(ctx context.Context, id string) error {
	return knownError(c.call(ctx, http.MethodPost, "/v1/cancel", cancelRequest{id}, nil))
}

// Kill ends Minecraft without saving the world, and does not wait for it. If a restart has
// ended one Minecraft and not launched the next, it stops the restart and waits for that.
func (c *Client) Kill(ctx context.Context, o KillOptions) (Killed, error) {
	var k Killed
	err := c.call(ctx, http.MethodPost, "/v1/kill", o, &k)
	return k, knownError(err)
}

// Command sends a line to the console and returns what Minecraft wrote just
// after. Lines from other sources can slip in.
func (c *Client) Command(ctx context.Context, line string) ([]string, error) {
	var r commandResponse
	err := c.call(ctx, http.MethodPost, "/v1/command", commandRequest{line}, &r)
	return r.Lines, err
}

// Completion returns what completes the commands of the installed game, or nil
// while the service does not know them, which is also the case of a service too old
// to learn them.
func (c *Client) Completion(ctx context.Context) (*complete.Data, error) {
	var r Completion
	err := c.call(ctx, http.MethodGet, "/v1/completion", nil, &r)
	if e, ok := err.(*Error); ok && e.Code == http.StatusNotFound {
		return nil, nil
	}
	return r.Data, err
}

// Players returns who can join, who administers, who is banned and who plays.
func (c *Client) Players(ctx context.Context) (PlayerList, error) {
	var l PlayerList
	err := oldService(c.call(ctx, http.MethodGet, "/v1/players", nil, &l))
	return l, err
}

// PlayersPlan is what applying changes would do.
func (c *Client) PlayersPlan(ctx context.Context, changes []PlayerChange) (PlayersPlan, error) {
	var p PlayersPlan
	err := oldService(c.call(ctx, http.MethodPost, "/v1/players/plan", PlayersPlanRequest{Changes: changes}, &p))
	return p, err
}

// ApplyPlayers goes on in the service if ctx ends. Its error says each person that failed;
// the others are done.
func (c *Client) ApplyPlayers(ctx context.Context, r ApplyPlayersRequest, on func(Progress)) error {
	return knownError(oldService(c.progress(ctx, "/v1/players/apply", r, on)))
}

// MaintenancePlan is what has to be agreed to before closing the server or opening it.
func (c *Client) MaintenancePlan(ctx context.Context, on bool) (MaintenancePlan, error) {
	var p MaintenancePlan
	err := oldService(c.call(ctx, http.MethodGet, "/v1/maintenance/plan?on="+strconv.FormatBool(on), nil, &p))
	return p, knownError(err)
}

// SetMaintenance goes on in the service if ctx ends.
func (c *Client) SetMaintenance(ctx context.Context, r MaintenanceRequest, on func(Progress)) error {
	return knownError(oldService(c.progress(ctx, "/v1/maintenance", r, on)))
}

// KnownPlayers returns the names of the whitelist and of the players that the server
// has seen. A service too old to say them has none.
func (c *Client) KnownPlayers(ctx context.Context) ([]string, error) {
	var r KnownPlayers
	err := c.call(ctx, http.MethodGet, "/v1/players/known", nil, &r)
	if e, ok := err.(*Error); ok && e.Code == http.StatusNotFound {
		return nil, nil
	}
	return r.Names, err
}

// SetupOptions returns what a setup can choose from, with the versions of loader,
// or of the first one if it is empty. With unstable they include test versions.
func (c *Client) SetupOptions(ctx context.Context, loader string, unstable bool) (SetupOptions, error) {
	var o SetupOptions
	err := c.call(ctx, http.MethodGet, "/v1/setup/options?"+setupParams(loader, "", unstable), nil, &o)
	return o, err
}

// SetupVersions returns all the versions of loader, newest first. With unstable they
// include test versions.
func (c *Client) SetupVersions(ctx context.Context, loader string, unstable bool) (SetupVersions, error) {
	var o SetupVersions
	err := c.call(ctx, http.MethodGet, "/v1/setup/versions?"+setupParams(loader, "", unstable), nil, &o)
	return o, err
}

// SetupPlan returns what a setup of version with loader would install, without
// installing anything. An empty version is the newest.
func (c *Client) SetupPlan(ctx context.Context, loader, version string, unstable bool) (SetupPlan, error) {
	var p SetupPlan
	err := c.call(ctx, http.MethodGet, "/v1/setup/plan?"+setupParams(loader, version, unstable), nil, &p)
	return p, err
}

// SetupMods are the mods that a setup suggests for loader and game.
func (c *Client) SetupMods(ctx context.Context, loader, game string, unstable bool) (SetupMods, error) {
	var o SetupMods
	err := c.call(ctx, http.MethodGet, "/v1/setup/mods?"+setupParams(loader, game, unstable), nil, &o)
	return o, err
}

func setupParams(loader, version string, unstable bool) string {
	v := url.Values{"loader": {loader}}
	if version != "" {
		v.Set("version", version)
	}
	if unstable {
		v.Set("unstable", "1")
	}
	return v.Encode()
}

// Settings returns the value of each setting.
func (c *Client) Settings(ctx context.Context) (Settings, error) {
	var s Settings
	err := c.call(ctx, http.MethodGet, "/v1/settings", nil, &s)
	return s, err
}

// SetSetting saves a value, which Minecraft takes at once or when it starts again,
// as settings.Catalog says. If the file has changed since its revision it returns
// ErrSettingsChanged.
func (c *Client) SetSetting(ctx context.Context, ch SettingChange) error {
	return knownError(c.call(ctx, http.MethodPost, "/v1/settings", ch, nil))
}

// SetSettings saves all the values of ch, or none: see Backend.
func (c *Client) SetSettings(ctx context.Context, ch SettingsChanges) error {
	return knownError(c.call(ctx, http.MethodPost, "/v1/settings/batch", ch, nil))
}

// SettingsFile returns the whole content of a file of settings: SettingsConfig or
// SettingsProperties.
func (c *Client) SettingsFile(ctx context.Context, name string) (SettingsFile, error) {
	var f SettingsFile
	err := c.call(ctx, http.MethodGet, "/v1/settings/file?"+url.Values{"name": {name}}.Encode(), nil, &f)
	return f, err
}

// SaveSettingsFile puts f in place of the file, if it is valid. If the file has
// changed since f.Revision it returns ErrSettingsChanged.
func (c *Client) SaveSettingsFile(ctx context.Context, f SettingsFile) error {
	return knownError(c.call(ctx, http.MethodPut, "/v1/settings/file", f, nil))
}

// Setup creates a server, calling on with each step and each warning. It goes on
// in the service even if ctx ends.
func (c *Client) Setup(ctx context.Context, r SetupRequest, on func(Progress)) error {
	return c.progress(ctx, "/v1/setup", r, on)
}

func (c *Client) Backups(ctx context.Context, q backup.Query) (BackupList, error) {
	v := url.Values{}
	if q.Before != "" {
		v.Set("before", q.Before)
	}
	if q.After != "" {
		v.Set("after", q.After)
	}
	if q.Limit != 0 {
		v.Set("limit", strconv.Itoa(q.Limit))
	}
	path := "/v1/backups"
	if len(v) > 0 {
		path += "?" + v.Encode()
	}
	var l BackupList
	err := c.call(ctx, http.MethodGet, path, nil, &l)
	return l, err
}

// CreateBackup goes on in the service if ctx ends. Without room, the *Error may have Free.
// It warns if the service is too old to keep the name.
func (c *Client) CreateBackup(ctx context.Context, r BackupRequest, on func(Progress)) error {
	id := ""
	err := c.progress(ctx, "/v1/backups", r, func(p Progress) {
		if p.Step.Key == "daemon.backup.done" && len(p.Step.Args) > 0 {
			id = p.Step.Args[0]
		}
		on(p)
	})
	if err != nil || r.Name == "" || id == "" {
		return err
	}
	if info, err := c.BackupInfo(ctx, id); err == nil && info.Name == "" {
		on(Progress{Warning: i18n.Message{Key: "backup.name_lost"}})
	}
	return nil
}

// BackupInfo is the ficha of one backup.
func (c *Client) BackupInfo(ctx context.Context, id string) (backup.Info, error) {
	var info backup.Info
	err := c.call(ctx, http.MethodGet, "/v1/backups/info?"+url.Values{"id": {id}}.Encode(), nil, &info)
	return info, err
}

func (c *Client) KeepBackup(ctx context.Context, id string) (backup.Info, error) {
	var info backup.Info
	err := c.call(ctx, http.MethodPost, "/v1/backups/keep", backupRequest{id}, &info)
	return info, err
}

// RenameBackup gives a backup a name, or takes it away if name is empty.
func (c *Client) RenameBackup(ctx context.Context, id, name string) (backup.Info, error) {
	var info backup.Info
	err := c.call(ctx, http.MethodPost, "/v1/backups/rename", renameRequest{id, name}, &info)
	if First(err).Key == "api.not_found" {
		err = Fail(http.StatusNotFound, "api.old_service")
	}
	return info, err
}

func (c *Client) DeleteBackup(ctx context.Context, id string) error {
	return c.call(ctx, http.MethodPost, "/v1/backups/delete", backupRequest{id}, nil)
}

// FreeBackups removes the IDs of a FreeOffer, made with protect, or gives ErrFreeChanged.
func (c *Client) FreeBackups(ctx context.Context, ids []string, protect ...string) error {
	return knownError(c.call(ctx, http.MethodPost, "/v1/backups/free", freeRequest{ids, protect}, nil))
}

func (c *Client) BackupPlan(ctx context.Context) (BackupPlan, error) {
	var p BackupPlan
	err := c.call(ctx, http.MethodGet, "/v1/backups/plan", nil, &p)
	return p, err
}

// Mods are the installed mods or plugins.
func (c *Client) Mods(ctx context.Context) (m Mods, err error) {
	err = c.mods(ctx, http.MethodGet, "", nil, &m)
	return m, err
}

// ModsPlan is what applying changes would do.
func (c *Client) ModsPlan(ctx context.Context, changes []state.ModChange) (p ModsPlan, err error) {
	err = c.mods(ctx, http.MethodPost, "/plan", ModsPlanRequest{Changes: changes}, &p)
	return p, err
}

// ApplyMods goes on in the service if ctx ends. Without room, the *Error may have Free.
func (c *Client) ApplyMods(ctx context.Context, r ApplyModsRequest, on func(Progress)) error {
	return knownError(oldService(c.progress(ctx, "/v1/mods/apply", r, on)))
}

// CheckMod asks Modrinth now for a newer version of the jar file.
func (c *Client) CheckMod(ctx context.Context, file string) (m ModCheck, err error) {
	err = c.mods(ctx, http.MethodPost, "/check", modRequest{file}, &m)
	return m, err
}

// SearchMods finds mods or plugins on Modrinth.
func (c *Client) SearchMods(ctx context.Context, q ModQuery) (r ModResults, err error) {
	v := url.Values{"q": {q.Text}, "loader": {q.Loader}, "game": {q.Game}, "offset": {strconv.Itoa(q.Offset)}}
	err = c.mods(ctx, http.MethodGet, "/search?"+v.Encode(), nil, &r)
	return r, err
}

// ModCard is the project named q.Name on Modrinth with its versions.
func (c *Client) ModCard(ctx context.Context, q ModQuery) (m ModCard, err error) {
	v := url.Values{"name": {q.Name}, "loader": {q.Loader}, "game": {q.Game}}
	err = c.mods(ctx, http.MethodGet, "/card?"+v.Encode(), nil, &m)
	return m, err
}

// UploadMod sends the jar at path to the service, which keeps it a while to be added. Before
// it connects it refuses a name that does not end in .jar, what is not a regular file and a
// file bigger than mods.MaxJarSize.
func (c *Client) UploadMod(ctx context.Context, path string) (ModUpload, error) {
	name := filepath.Base(path)
	if !strings.HasSuffix(name, ".jar") {
		return ModUpload{}, Fail(0, "mods.upload_bad_name", logs.Sanitize(name))
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0) // a named pipe would wait
	if err != nil {
		return ModUpload{}, Fail(0, "mods.upload_cannot_read", logs.Sanitize(path), i18n.Reason(err))
	}
	defer f.Close()
	info, err := f.Stat()
	switch {
	case err != nil:
		return ModUpload{}, Fail(0, "mods.upload_cannot_read", logs.Sanitize(path), i18n.Reason(err))
	case !info.Mode().IsRegular():
		return ModUpload{}, Fail(0, "mods.upload_not_file", logs.Sanitize(path))
	case info.Size() > mods.MaxJarSize:
		return ModUpload{}, Fail(0, "mods.upload_too_big", logs.Sanitize(path), i18n.Size(mods.MaxJarSize))
	}
	target := "http://mcsctl" + uploadPath + "?" + url.Values{"name": {name}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, io.NewSectionReader(f, 0, info.Size()))
	if err != nil {
		return ModUpload{}, err
	}
	req.ContentLength = info.Size()
	req.Header.Set("Expect", "100-continue")
	resp, err := c.do(ctx, req)
	if err != nil {
		return ModUpload{}, oldService(err)
	}
	defer resp.Body.Close()
	var up ModUpload
	return up, readJSON(ctx, resp, &up)
}

// mods is call for the routes of mods.
func (c *Client) mods(ctx context.Context, method, path string, in, out any) error {
	return oldService(c.call(ctx, method, "/v1/mods"+path, in, out))
}

// oldService is err, said as what it is when an older service does not have the route.
func oldService(err error) error {
	if First(err).Key == "api.not_found" {
		return Fail(http.StatusNotFound, "api.old_service")
	}
	return err
}

// Updates is what the service found the last time that it looked, without looking again.
func (c *Client) Updates(ctx context.Context) (Updates, error) {
	var u Updates
	err := c.call(ctx, http.MethodGet, "/v1/updates", nil, &u)
	return u, err
}

// CheckUpdates makes the service look for updates now, and returns what it found.
func (c *Client) CheckUpdates(ctx context.Context) (Updates, error) {
	var u Updates
	err := c.call(ctx, http.MethodPost, "/v1/updates/check", nil, &u)
	return u, err
}

// UpdatePlan is what applying the updates would do.
func (c *Client) UpdatePlan(ctx context.Context) (ChangePlan, error) {
	var p ChangePlan
	err := c.call(ctx, http.MethodGet, "/v1/updates/plan", nil, &p)
	return p, err
}

// ApplyUpdates goes on in the service if ctx ends. Without room, the *Error may have Free.
func (c *Client) ApplyUpdates(ctx context.Context, r ApplyRequest, on func(Progress)) error {
	return knownError(c.progress(ctx, "/v1/updates/apply", r, on))
}

// UpgradePlan is what changing the game to version would do.
func (c *Client) UpgradePlan(ctx context.Context, version string, unstable bool) (ChangePlan, error) {
	v := url.Values{"version": {version}}
	if unstable {
		v.Set("unstable", "1")
	}
	var p ChangePlan
	err := c.call(ctx, http.MethodGet, "/v1/upgrade/plan?"+v.Encode(), nil, &p)
	return p, err
}

// Upgrade goes on in the service if ctx ends. Without room, the *Error may have Free.
func (c *Client) Upgrade(ctx context.Context, r UpgradeRequest, on func(Progress)) error {
	return knownError(c.progress(ctx, "/v1/upgrade", r, on))
}

func (c *Client) RestorePlan(ctx context.Context, id string) (RestorePlan, error) {
	var p RestorePlan
	err := c.call(ctx, http.MethodGet, "/v1/backups/restore?"+url.Values{"id": {id}}.Encode(), nil, &p)
	return p, err
}

// Restore goes on in the service if ctx ends. Without room, the *Error may have Free.
func (c *Client) Restore(ctx context.Context, r RestoreRequest, on func(Progress)) error {
	return c.progress(ctx, "/v1/backups/restore", r, on)
}

func (c *Client) DeletePlan(ctx context.Context) (DeletePlan, error) {
	var p DeletePlan
	err := c.call(ctx, http.MethodGet, "/v1/server/delete", nil, &p)
	return p, err
}

// DeleteServer goes on in the service if ctx ends. Without room, the *Error may have Free.
func (c *Client) DeleteServer(ctx context.Context, r DeleteRequest, on func(Progress)) error {
	return c.progress(ctx, "/v1/server/delete", r, on)
}

func (c *Client) progress(ctx context.Context, path string, r any, on func(Progress)) error {
	resp, err := c.send(ctx, http.MethodPost, path, r)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	var failed []i18n.Message
	lines := wholeLines(resp.Body)
	for lines.Scan() {
		var p Progress
		if err := json.Unmarshal(lines.Bytes(), &p); err != nil {
			return Fail(0, "api.bad_response", err.Error())
		}
		if p.Error.Key != "" {
			failed = append(failed, p.Error)
		}
		if p.Step.Key != "" || p.Warning.Key != "" {
			on(p)
		}
		if p.Done {
			if failed != nil {
				return &Error{Code: resp.StatusCode, Msgs: failed, Free: p.Free}
			}
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrInterrupted
}

// wholeLines reads lines, without the last one if it has no end: the service went away
// while it was writing it.
func wholeLines(r io.Reader) *bufio.Scanner {
	lines := bufio.NewScanner(r)
	lines.Buffer(nil, maxProgress)
	lines.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if atEOF && bytes.IndexByte(data, '\n') < 0 {
			return len(data), nil, nil
		}
		return bufio.ScanLines(data, atEOF)
	})
	return lines
}

// Logs returns a page of the logs: see logs.Before. Whoever shows any line must
// pass it through logs.Sanitize. This and the next ones return logs.ErrStale when
// the service does.
func (c *Client) Logs(ctx context.Context, before *logs.Cursor, limit int) (logs.Page, error) {
	return c.LogsMatching(ctx, before, logs.Query{}, limit)
}

// LogsMatching returns a page of the lines that q chooses: see logs.Matching.
func (c *Client) LogsMatching(ctx context.Context, before *logs.Cursor, q logs.Query, limit int) (logs.Page, error) {
	if err := q.Check(); err != nil {
		return logs.Page{}, err
	}
	v := queryParams(q)
	if before != nil {
		maps.Copy(v, cursorParams(*before))
	}
	v.Set("limit", strconv.Itoa(limit))
	var p logs.Page
	err := c.call(ctx, http.MethodGet, "/v1/logs?"+v.Encode(), nil, &p)
	return p, knownError(err)
}

// Follow calls emit with the lines after from and then with each new one, until
// ctx ends or emit fails: see logs.Follow. Lines with By are the commands that
// someone sends meanwhile. If the service goes away it returns ErrInterrupted, and
// the last At serves to go on.
func (c *Client) Follow(ctx context.Context, from logs.Cursor, emit func(logs.Line) error) error {
	err := c.stream(ctx, "/v1/logs/follow?"+cursorParams(from).Encode(), emit)
	return cmp.Or(err, ErrInterrupted) // it only ends well when the service does
}

// SearchLogs calls emit with each line that q chooses: see logs.Search.
func (c *Client) SearchLogs(ctx context.Context, q logs.Query, emit func(logs.Line) error) error {
	if err := q.Check(); err != nil {
		return err
	}
	return c.stream(ctx, "/v1/logs/search?"+queryParams(q).Encode(), emit)
}

func (c *Client) stream(ctx context.Context, path string, emit func(logs.Line) error) error {
	resp, err := c.send(ctx, http.MethodGet, path, nil)
	if err != nil {
		return knownError(err)
	}
	defer resp.Body.Close()
	lines := wholeLines(resp.Body)
	for lines.Scan() {
		var s streamed
		if err := json.Unmarshal(lines.Bytes(), &s); err != nil {
			return Fail(0, "api.bad_response", err.Error())
		}
		if s.Line != nil {
			if err := emit(*s.Line); err != nil {
				return err
			}
		}
		if s.Done && s.Errors != nil {
			return knownError(&Error{Code: resp.StatusCode, Msgs: s.Errors})
		}
		if s.Done {
			return nil
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return ErrInterrupted
}

// knownErrors are the errors of the service that callers look for with errors.Is.
var knownErrors = []error{
	logs.ErrStale,
	ErrInterrupted,
	ErrOtherOperation,
	ErrTooLate,
	ErrAlreadyStopped,
	ErrSettingsChanged,
	ErrFreeChanged,
	ErrPlanChanged,
	ErrNeedsRestart,
	ErrMaintenanceAlready,
	ErrMaintenanceNone,
	ErrMaintenanceAsks,
}

// knownError makes knownErrors recognisable again. An error with several messages
// stays as it is: turning it into one would lose the others.
func knownError(err error) error {
	msgs := Messages(err)
	if len(msgs) != 1 {
		return err
	}
	for _, known := range knownErrors {
		if First(known).Key == msgs[0].Key {
			return known
		}
	}
	return err
}

// call sends a request and decodes the answer into out, unless it is nil.
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	resp, err := c.send(ctx, method, path, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	return readJSON(ctx, resp, out)
}

func readJSON(ctx context.Context, resp *http.Response, out any) error {
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponse))
	if err != nil {
		return transportError(ctx, err)
	}
	if err := json.Unmarshal(data, out); err != nil {
		return Fail(0, "api.bad_response", err.Error())
	}
	return nil
}

// send returns a successful response whose body the caller must close.
func (c *Client) send(ctx context.Context, method, path string, in any) (*http.Response, error) {
	var body io.Reader
	if in != nil {
		// Without the escapes for HTML, a <, > or & takes one byte, not six.
		var data bytes.Buffer
		enc := json.NewEncoder(&data)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(in); err != nil {
			return nil, err
		}
		body = &data
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://mcsctl"+path, body)
	if err != nil {
		return nil, err
	}
	return c.do(ctx, req)
}

// do is send for req.
func (c *Client) do(ctx context.Context, req *http.Request) (*http.Response, error) {
	req.Header.Set(protocolHeader, strconv.Itoa(Protocol))
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, transportError(ctx, err)
	}
	if resp.Header.Get(protocolHeader) != strconv.Itoa(Protocol) {
		resp.Body.Close()
		return nil, ErrProtocol
	}
	if resp.StatusCode/100 == 2 {
		return resp, nil
	}
	defer resp.Body.Close()
	var e errorResponse
	if err := readJSON(ctx, resp, &e); err != nil {
		return nil, err
	}
	if len(e.Errors) == 0 {
		return nil, Fail(resp.StatusCode, "api.bad_response", resp.Status)
	}
	return nil, &Error{Code: resp.StatusCode, Msgs: e.Errors, Keys: e.Keys, Free: e.Free}
}

func transportError(ctx context.Context, err error) error {
	var op *net.OpError
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, fs.ErrPermission):
		return ErrPermission
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ECONNREFUSED):
		return ErrNoDaemon
	case errors.As(err, &op) && op.Op == "dial":
		return Fail(0, "api.cannot_connect", i18n.Known(op.Err))
	}
	return ErrInterrupted // it was there and went away
}
