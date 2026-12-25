// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"os/user"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// shortDir is a temporary directory whose path leaves room for a socket: macOS
// limits them to 104 bytes and t.TempDir includes the name of the test.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "api")
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(dir) })
	testutil.Guard(t, 0, dir)
	return dir
}

// fakeBackend records its calls and answers with its functions.
type fakeBackend struct {
	mu          sync.Mutex
	calls       []string
	status      Status
	act         func(name string) error
	lines       []string
	setup       func(ctx context.Context, r SetupRequest, on func(Progress)) error
	backup      func(ctx context.Context, r BackupRequest, on func(Progress)) error
	list        BackupList
	backupPlan  BackupPlan
	restorePlan RestorePlan
	deletePlan  DeletePlan
	updates     Updates
	changePlan  ChangePlan
	players     PlayerList
	playersPlan PlayersPlan
	maintenance MaintenancePlan
	mods        Mods
	modsPlan    ModsPlan
	modCheck    ModCheck
	modResults  ModResults
	modCard     ModCard
	// options and plan answer for SetupOptions and SetupPlan.
	options  func(loader string, unstable bool) (SetupOptions, error)
	versions func(loader string, unstable bool) (SetupVersions, error)
	plan     func(loader, version string, unstable bool) (SetupPlan, error)
	logs     func(ctx context.Context, before *logs.Cursor, q logs.Query, limit int) (logs.Page, error)
	follow   func(ctx context.Context, emit func(logs.Line) error) error // also for searches
	// completion is what it answers, and wanted counts the questions.
	completion atomic.Pointer[complete.Data]
	known      atomic.Pointer[[]string]
	wanted     atomic.Int32
}

func (b *fakeBackend) called(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.calls = append(b.calls, fmt.Sprintf(format, args...))
}

func (b *fakeBackend) seen() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.calls)
}

func (b *fakeBackend) do(name, user string) error {
	b.called("%s by %s", name, user)
	if b.act != nil {
		return b.act(name)
	}
	return nil
}

func (b *fakeBackend) Status(players bool) Status {
	st := b.status
	st.PlayersAsked = players
	return st
}

func (b *fakeBackend) Start(user string) error { return b.do("start", user) }
func (b *fakeBackend) Stop(user string, o StopOptions) error {
	return b.do("stop "+options(o), user)
}
func (b *fakeBackend) Restart(user string, o StopOptions) error {
	return b.do("restart "+options(o), user)
}
func options(o StopOptions) string                  { return fmt.Sprint(o.ID, " ", o.Now, " ", o.Started.UnixNano()) }
func (b *fakeBackend) Cancel(user, id string) error { return b.do("cancel "+id, user) }
func (b *fakeBackend) Kill(user string, o KillOptions) (Killed, error) {
	k := Killed{Outcome: Ended}
	if o.Restart == "b-2" {
		k.Outcome = Forced
	}
	return k, b.do("kill "+o.Started.UTC().Format(time.RFC3339Nano)+" "+o.Restart, user)
}
func (b *fakeBackend) Command(_ context.Context, user, line string) ([]string, error) {
	return b.lines, b.do("command "+line, user)
}
func (b *fakeBackend) Players() (PlayerList, error) {
	b.called("players")
	if b.act != nil {
		return PlayerList{}, b.act("players")
	}
	return b.players, nil
}

func (b *fakeBackend) PlayersPlan(_ context.Context, changes []PlayerChange) (PlayersPlan, error) {
	b.called("players plan %+v", changes)
	if b.act != nil {
		return PlayersPlan{}, b.act("players plan")
	}
	return b.playersPlan, nil
}

func (b *fakeBackend) ApplyPlayers(_ context.Context, user string, r ApplyPlayersRequest, on func(Progress)) error {
	b.called("apply players %+v by %s", r, user)
	if b.act != nil {
		return b.act("apply players")
	}
	on(Progress{Step: i18n.Message{Key: "players.did_op", Args: []string{"Ana", "2"}}})
	return nil
}

func (b *fakeBackend) MaintenancePlan(_ context.Context, on bool) (MaintenancePlan, error) {
	b.called("maintenance plan %v", on)
	if b.act != nil {
		return MaintenancePlan{}, b.act("maintenance plan")
	}
	return b.maintenance, nil
}

func (b *fakeBackend) SetMaintenance(_ context.Context, user string, r MaintenanceRequest, on func(Progress)) error {
	b.called("maintenance %v %q %v %v %v by %s", r.On, r.Reason, r.Warn, r.Now, r.Agreed, user)
	if b.act != nil {
		return b.act("maintenance")
	}
	on(Progress{Step: i18n.Message{Key: "maintenance.closed"}})
	return nil
}

func (b *fakeBackend) KnownPlayers() []string {
	if names := b.known.Load(); names != nil {
		return *names
	}
	return nil
}

func (b *fakeBackend) Completion() *complete.Data {
	b.wanted.Add(1)
	return b.completion.Load()
}

func (b *fakeBackend) Settings() (Settings, error) {
	return Settings{Items: []Setting{{Key: "max-players", Value: "10", Pending: true}}, Config: "c1", Properties: "p1"}, nil
}

func (b *fakeBackend) SetSetting(user string, ch SettingChange) error {
	return b.do(fmt.Sprintf("set %s=%s at %s", ch.Key, ch.Value, ch.Revision), user)
}

func (b *fakeBackend) SetSettings(user string, ch SettingsChanges) error {
	var all []string
	for _, k := range slices.Sorted(maps.Keys(ch.Values)) {
		all = append(all, k+"="+ch.Values[k])
	}
	return b.do(fmt.Sprintf("set %s at %s %s", strings.Join(all, " "), ch.Config, ch.Properties), user)
}

func (b *fakeBackend) SettingsFile(name string) (SettingsFile, error) {
	return SettingsFile{Name: name, Content: "motd=x\n", Revision: "p1"}, nil
}

func (b *fakeBackend) SaveSettingsFile(user string, f SettingsFile) error {
	return b.do(fmt.Sprintf("save %s %q at %s", f.Name, f.Content, f.Revision), user)
}

func (b *fakeBackend) Setup(ctx context.Context, user string, r SetupRequest, on func(Progress)) error {
	b.called("setup by %s", user)
	return b.setup(ctx, r, on)
}

func (b *fakeBackend) SetupOptions(_ context.Context, loader string, unstable bool) (SetupOptions, error) {
	return b.options(loader, unstable)
}

func (b *fakeBackend) SetupVersions(_ context.Context, loader string, unstable bool) (SetupVersions, error) {
	return b.versions(loader, unstable)
}

func (b *fakeBackend) SetupMods(context.Context, string, string, bool) (SetupMods, error) {
	return SetupMods{}, nil
}

func (b *fakeBackend) SetupPlan(_ context.Context, loader, version string, unstable bool) (SetupPlan, error) {
	return b.plan(loader, version, unstable)
}

// syncBuffer is a log that can be read while it is written.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type service struct {
	socket string
	srv    *http.Server
	log    *syncBuffer
}

func serve(t *testing.T, b Backend) *service {
	t.Helper()
	s := &service{socket: filepath.Join(shortDir(t), "s"), log: &syncBuffer{}}
	s.srv = NewServer(b, log.New(s.log, "", 0))
	s.listen(t)
	return s
}

func (s *service) listen(t *testing.T) {
	t.Helper()
	l, err := net.Listen("unix", s.socket)
	must(t, err)
	done := make(chan struct{})
	go func() {
		defer close(done)
		s.srv.Serve(l)
	}()
	t.Cleanup(func() {
		s.srv.Close()
		<-done
	})
}

// raw sends a request written by hand and returns the answer.
func (s *service) raw(t *testing.T, method, path, body string, header map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), method, "http://mcsctl"+path, strings.NewReader(body))
	must(t, err)
	req.Header.Set("Mcsctl-Protocol", "1")
	for k, v := range header {
		req.Header.Set(k, v)
	}
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", s.socket)
	}}
	resp, err := tr.RoundTrip(req)
	must(t, err)
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	must(t, err)
	return resp, string(data)
}

type typedError struct{ key string }

func (e typedError) Error() string         { return e.key }
func (e typedError) Message() i18n.Message { return i18n.Message{Key: e.key} }

func me(t *testing.T) string {
	t.Helper()
	if u, err := user.LookupId(strconv.Itoa(os.Getuid())); err == nil {
		return u.Username
	}
	return strconv.Itoa(os.Getuid())
}

func TestStatusRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	want := Status{
		Phase: "failed", Reason: i18n.Message{Key: "supervisor.crashed", Args: []string{"1"}},
		Loader: "fabric", GameVersion: "26.3", Since: at, Started: at.Add(-time.Second), Configured: true,
		Players: &Players{Online: 1, Max: 20, Names: []string{"Ana"}}, RSSBytes: 1, MaxHeapBytes: 2,
		Warnings: []i18n.Message{{Key: "config.unknown_setting", Args: []string{"x"}}},
		History:  []state.Event{{At: at, User: "ana", Action: "stop", Detail: "d"}},
		Version:  "1.2.3", StopStep: "world",
		Operation: &Operation{ID: "x", Name: "stop", User: "ana", Since: at, Step: StepWarning, Until: at.Add(time.Second), Cancellable: true},
	}
	b := &fakeBackend{status: want}
	s := serve(t, b)
	got, err := Dial(s.socket).Status(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
	want.PlayersAsked = true
	if got, err = Dial(s.socket).StatusWithPlayers(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
	b.status = Status{Phase: "stopped"}
	got, err = Dial(s.socket).Status(t.Context())
	if err != nil || !reflect.DeepEqual(got, b.status) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, b.status)
	}
}

func TestActions(t *testing.T) {
	b := &fakeBackend{lines: []string{"one", "two"}}
	s := serve(t, b)
	c := Dial(s.socket)
	must(t, c.Start(t.Context()))
	must(t, c.Stop(t.Context(), StopOptions{}))
	at := time.Date(2026, 1, 2, 3, 4, 5, 678901234, time.FixedZone("", 3600))
	must(t, c.Restart(t.Context(), StopOptions{ID: "a-1", Now: true, Started: at}))
	must(t, c.Cancel(t.Context(), "a-1"))
	for _, restart := range []string{"b-2", ""} {
		if k, err := c.Kill(t.Context(), KillOptions{at, restart}); err != nil || (k.Outcome == Forced) != (restart != "") {
			t.Errorf("%q: %+v %v", restart, k, err)
		}
	}
	lines, err := c.Command(t.Context(), "say <hi>")
	if err != nil || !slices.Equal(lines, b.lines) {
		t.Fatalf("lines %q, %v", lines, err)
	}
	by := " by " + me(t)
	if got, want := b.seen(), []string{"start" + by, none("stop") + by, "restart a-1 true " + fmt.Sprint(at.UnixNano()) + by, "cancel a-1" + by, "kill 2026-01-02T02:04:05.678901234Z b-2" + by, "kill 2026-01-02T02:04:05.678901234Z " + by, "command say <hi>" + by}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestSettings(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	c := Dial(s.socket)
	got, err := c.Settings(t.Context())
	if want, _ := b.Settings(); err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	if resp, body := s.raw(t, "GET", "/v1/settings", "", nil); !strings.Contains(body, `"config_revision":"c1","properties_revision":"p1"`) ||
		!strings.Contains(body, `{"key":"max-players","value":"10","pending":true}`) {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
	must(t, c.SetSetting(t.Context(), SettingChange{Key: "motd", Value: "hi", Revision: "p1"}))
	f, err := c.SettingsFile(t.Context(), SettingsProperties)
	if err != nil || f != (SettingsFile{Name: "properties", Content: "motd=x\n", Revision: "p1"}) {
		t.Errorf("%+v %v", f, err)
	}
	must(t, c.SaveSettingsFile(t.Context(), SettingsFile{Name: "config", Content: "[ui]\n", Revision: "c1"}))
	by := " by " + me(t)
	if got, want := b.seen(), []string{"set motd=hi at p1" + by, `save config "[ui]\n" at c1` + by}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}

	b.calls = nil
	must(t, c.SetSettings(t.Context(), SettingsChanges{Values: map[string]string{"motd": "hi", "ui.mouse": "true"}, Config: "c1", Properties: "p1"}))
	if got, want := b.seen(), []string{"set motd=hi ui.mouse=true at c1 p1" + by}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	// Which setting each problem is about goes with it.
	b.act = func(string) error {
		return &Error{Code: 400, Msgs: []i18n.Message{{Key: "settings.bad_number", Args: []string{"max-players"}}, {Key: "config.bad_memory"}}, Keys: []string{"max-players", "server.memory"}}
	}
	var bad *Error
	if err := c.SetSettings(t.Context(), SettingsChanges{}); !errors.As(err, &bad) || bad.Code != 400 || !slices.Equal(bad.Keys, []string{"max-players", "server.memory"}) || len(bad.Msgs) != 2 {
		t.Errorf("got %#v", err)
	}
	if _, body := s.raw(t, "POST", "/v1/settings/batch", "{}", nil); !strings.Contains(body, `"keys":["max-players","server.memory"]`) {
		t.Errorf("%s", body)
	}

	b.act = func(string) error { return ErrSettingsChanged }
	if err := c.SetSettings(t.Context(), SettingsChanges{}); err != ErrSettingsChanged {
		t.Errorf("got %v", err)
	}
	if err := c.SetSetting(t.Context(), SettingChange{Key: "motd"}); err != ErrSettingsChanged {
		t.Errorf("got %v", err)
	}
	if err := c.SaveSettingsFile(t.Context(), SettingsFile{}); err != ErrSettingsChanged {
		t.Errorf("got %v", err)
	}
	if resp, _ := s.raw(t, "DELETE", "/v1/settings", "", nil); resp.StatusCode != 405 || resp.Header.Get("Allow") != "GET, POST" {
		t.Errorf("DELETE: %d %q", resp.StatusCode, resp.Header.Get("Allow"))
	}
}

func TestCompletion(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	c := Dial(s.socket)
	if d, err := c.Completion(t.Context()); d != nil || err != nil {
		t.Errorf("none yet: %+v, %v", d, err)
	}
	if resp, body := s.raw(t, "GET", "/v1/completion", "", nil); resp.StatusCode != 404 || !strings.Contains(body, "api.no_completion") {
		t.Errorf("none yet: %d %s", resp.StatusCode, body)
	}
	want := &complete.Data{Game: "26.3", Root: &complete.Node{Children: []*complete.Node{
		{Name: "give", Literal: true, Children: []*complete.Node{{Name: "targets", Values: "players"}}},
		{Name: "run", Literal: true, Redirect: []string{}},
	}}, Registries: map[string][]string{"minecraft:item": {"minecraft:diamond"}}}
	b.completion.Store(want)
	got, err := c.Completion(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v", got, err)
	}
	if resp, _ := s.raw(t, "POST", "/v1/completion", "", nil); resp.StatusCode != 405 {
		t.Errorf("POST: %d", resp.StatusCode)
	}
	if n := b.wanted.Load(); n != 3 {
		t.Errorf("asked %d times", n)
	}
	// A service from before completion has none.
	old := &service{socket: filepath.Join(shortDir(t), "s"), srv: &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(protocolHeader, "1")
		writeError(w, Fail(http.StatusNotFound, "api.not_found", r.URL.Path))
	})}}
	old.listen(t)
	if d, err := Dial(old.socket).Completion(t.Context()); d != nil || err != nil {
		t.Errorf("older service: %+v, %v", d, err)
	}
	if names, err := Dial(old.socket).KnownPlayers(t.Context()); names != nil || err != nil {
		t.Errorf("older service: %q, %v", names, err)
	}
}

func TestPlayersRoundTrip(t *testing.T) {
	b := &fakeBackend{players: PlayerList{
		Whitelist: true, Enforced: true, OpLevel: 2, OnlineKnown: true, Notice: true,
		Players:  []Player{{Name: "Ana", Online: true, Listed: true, Level: 4}, {Name: "Pepe", Banned: true, BanReason: "grief"}},
		Problems: []i18n.Message{{Key: "players.unreadable", Args: []string{"ops.json", "x"}}},
	}}
	s := serve(t, b)
	c := Dial(s.socket)
	if got, err := c.Players(t.Context()); err != nil || !reflect.DeepEqual(got, b.players) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, b.players)
	}
	b.act = func(string) error { return Fail(http.StatusConflict, "daemon.not_configured") }
	if _, err := c.Players(t.Context()); First(err).Key != "daemon.not_configured" {
		t.Errorf("without a server: %v", err)
	}
	if got := b.seen(); !slices.Equal(got, []string{"players", "players"}) {
		t.Errorf("calls %q", got)
	}
	defer func(m map[string]route) { routes = m }(routes)
	routes = map[string]route{}
	if _, err := c.Players(t.Context()); First(err).Key != "api.old_service" {
		t.Errorf("an older service: %v", err)
	}
}

func TestPlayerChangesRoundTrip(t *testing.T) {
	changes := []PlayerChange{{Name: "Ana", Action: Op, Level: 2}, {Name: "Pepe", Action: Ban, Reason: "grief"}}
	b := &fakeBackend{playersPlan: PlayersPlan{
		Restart: true, Same: []string{"Luis"}, Warnings: []i18n.Message{{Key: "players.whitelist_off"}}, Changes: changes,
	}}
	s := serve(t, b)
	c := Dial(s.socket)
	if got, err := c.PlayersPlan(t.Context(), changes); err != nil || !reflect.DeepEqual(got, b.playersPlan) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, b.playersPlan)
	}
	var steps []string
	on := func(p Progress) { steps = append(steps, p.Step.Key) }
	r := ApplyPlayersRequest{ID: "p-1", Changes: changes, Now: true, Restart: true}
	if err := c.ApplyPlayers(t.Context(), r, on); err != nil || !slices.Equal(steps, []string{"players.did_op"}) {
		t.Errorf("steps %q, %v", steps, err)
	}
	want := []string{fmt.Sprintf("players plan %+v", changes), fmt.Sprintf("apply players %+v by %s", r, me(t))}
	if got := b.seen(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	if err := c.ApplyPlayers(t.Context(), ApplyPlayersRequest{ID: "no spaces"}, on); First(err).Key != "api.bad_request" {
		t.Errorf("a bad id: %v", err)
	}
	b.act = func(string) error { return ErrNeedsRestart }
	if err := c.ApplyPlayers(t.Context(), r, on); !errors.Is(err, ErrNeedsRestart) {
		t.Errorf("without agreeing: %v", err)
	}
	defer func(m map[string]route) { routes = m }(routes)
	routes = map[string]route{}
	_, plan := c.PlayersPlan(t.Context(), changes)
	for _, err := range []error{plan, c.ApplyPlayers(t.Context(), r, on)} {
		if First(err).Key != "api.old_service" {
			t.Errorf("an older service: %v", err)
		}
	}
}

func TestMaintenanceRoutes(t *testing.T) {
	b := &fakeBackend{maintenance: MaintenancePlan{
		Asks: []i18n.Message{{Key: "maintenance.no_admins"}}, Players: &Players{Online: 1, Max: 20, Names: []string{"Ana"}},
	}}
	s := serve(t, b)
	c := Dial(s.socket)
	for _, on := range []bool{true, false} {
		if got, err := c.MaintenancePlan(t.Context(), on); err != nil || !reflect.DeepEqual(got, b.maintenance) {
			t.Errorf("%v: %+v, %v", on, got, err)
		}
	}
	var steps []string
	on := func(p Progress) { steps = append(steps, p.Step.Key) }
	r := MaintenanceRequest{ID: "m-1", On: true, Reason: "disk", Now: true, Agreed: true}
	if err := c.SetMaintenance(t.Context(), r, on); err != nil || !slices.Equal(steps, []string{"maintenance.closed"}) {
		t.Errorf("steps %q, %v", steps, err)
	}
	want := []string{"maintenance plan true", "maintenance plan false", `maintenance true "disk" <nil> true true by ` + me(t)}
	if got := b.seen(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	for _, tt := range []struct {
		method, path, body string
		code               int
		key                string
	}{
		{"POST", "/v1/maintenance/plan?on=true", "", 405, "api.method"},
		{"GET", "/v1/maintenance", "", 405, "api.method"},
		{"GET", "/v1/maintenance/plan", "", 400, "api.bad_request"},
		{"GET", "/v1/maintenance/plan?on=yes", "", 400, "api.bad_request"},
		{"GET", "/v1/maintenance/plan?on=%zz", "", 400, "api.bad_request"},
		{"POST", "/v1/maintenance", "", 400, "api.bad_request"},
		{"POST", "/v1/maintenance", `{"on":"yes"}`, 400, "api.bad_request"},
		{"POST", "/v1/maintenance", `{"id":"a b","on":true}`, 400, "api.bad_request"},
		{"POST", "/v1/maintenance", strings.Repeat("x", maxBody+1), 413, "api.too_large"},
	} {
		if resp, body := s.raw(t, tt.method, tt.path, tt.body, nil); resp.StatusCode != tt.code || !strings.Contains(body, tt.key) {
			t.Errorf("%s %s: %d %.200s, want %d %s", tt.method, tt.path, resp.StatusCode, body, tt.code, tt.key)
		}
	}
	// Without on, it would open the server.
	for _, body := range []string{`{}`, `null`, `{"onn":true}`, `{"on":null,"agreed":true}`} {
		if resp, got := s.raw(t, "POST", "/v1/maintenance", body, nil); resp.StatusCode != 400 ||
			!strings.Contains(got, `{"key":"api.bad_request","args":["on"]}`) {
			t.Errorf("%s: %d %.200s", body, resp.StatusCode, got)
		}
	}
	if got := b.seen(); !slices.Equal(got, want) {
		t.Errorf("a rejected request got through: %q", got)
	}
	for _, known := range []error{ErrMaintenanceAlready, ErrMaintenanceNone, ErrMaintenanceAsks} {
		b.act = func(string) error { return known }
		_, plan := c.MaintenancePlan(t.Context(), true)
		for _, err := range []error{plan, c.SetMaintenance(t.Context(), r, on)} {
			if !errors.Is(err, known) {
				t.Errorf("%v: %v", known, err)
			}
		}
	}
	defer func(m map[string]route) { routes = m }(routes)
	routes = map[string]route{}
	_, plan := c.MaintenancePlan(t.Context(), true)
	for _, err := range []error{plan, c.SetMaintenance(t.Context(), r, on)} {
		if First(err).Key != "api.old_service" {
			t.Errorf("an older service: %v", err)
		}
	}
}

func TestKnownPlayers(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	c := Dial(s.socket)
	if names, err := c.KnownPlayers(t.Context()); len(names) != 0 || err != nil {
		t.Errorf("none: %q, %v", names, err)
	}
	if _, body := s.raw(t, "GET", "/v1/players/known", "", nil); !strings.Contains(body, `"names":[]`) {
		t.Errorf("none: %s", body)
	}
	b.known.Store(&[]string{"Ana", "Luis"})
	if names, err := c.KnownPlayers(t.Context()); !slices.Equal(names, []string{"Ana", "Luis"}) || err != nil {
		t.Errorf("got %q, %v", names, err)
	}
	if resp, _ := s.raw(t, "POST", "/v1/players/known", "", nil); resp.StatusCode != 405 {
		t.Errorf("POST: %d", resp.StatusCode)
	}
}

// none is that call without options.
func none(name string) string { return name + " " + options(StopOptions{}) }

// The options are always sent, even when they are the usual ones.
func TestStopWithoutABody(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	for _, path := range []string{"/v1/stop", "/v1/restart"} {
		if resp, body := s.raw(t, "POST", path, "", nil); resp.StatusCode != 400 || !strings.Contains(body, "api.bad_request") {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
	if got := b.seen(); len(got) != 0 {
		t.Errorf("calls %q", got)
	}
}

// A kill answers with what it has done, and nothing else.
func TestKillAnswer(t *testing.T) {
	s := serve(t, &fakeBackend{})
	resp, body := s.raw(t, "POST", "/v1/kill", `{"restart":"b-2"}`, nil)
	if resp.StatusCode != 200 || body != `{"outcome":"forced"}`+"\n" {
		t.Errorf("%d %q", resp.StatusCode, body)
	}
}

func TestCancelErrors(t *testing.T) {
	for _, want := range []error{ErrOtherOperation, ErrTooLate} {
		s := serve(t, &fakeBackend{act: func(string) error { return want }})
		if err := Dial(s.socket).Cancel(t.Context(), "x"); err != want {
			t.Errorf("got %v, want %v", err, want)
		}
	}
	if a, b := NewID(), NewID(); a == b || !validID(a) {
		t.Errorf("%q %q", a, b)
	}
}

func TestPeerUserComesFromTheKernel(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	resp, body := s.raw(t, "POST", "/v1/command", `{"line":"list","user":"mallory"}`, map[string]string{"User": "mallory", "X-User": "mallory"})
	if resp.StatusCode != 200 {
		t.Fatalf("%d %s", resp.StatusCode, body)
	}
	if got, want := b.seen(), []string{"command list by " + me(t)}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestUnknownAccountIsANumber(t *testing.T) {
	if got := accountName(3_999_999_999); got != "3999999999" {
		t.Errorf("got %q", got)
	}
}

func TestProtocolMismatch(t *testing.T) {
	for name, version := range map[string]string{"another": "999", "none": ""} {
		t.Run("server with "+name, func(t *testing.T) {
			s := &service{socket: filepath.Join(shortDir(t), "s")}
			s.srv = &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if version != "" {
					w.Header().Set("Mcsctl-Protocol", version)
				}
				io.WriteString(w, "{}")
			})}
			s.listen(t)
			if _, err := Dial(s.socket).Status(t.Context()); !errors.Is(err, ErrProtocol) {
				t.Errorf("status: %v", err)
			}
			if err := Dial(s.socket).Setup(t.Context(), SetupRequest{}, func(Progress) {}); !errors.Is(err, ErrProtocol) {
				t.Errorf("setup: %v", err)
			}
		})
		t.Run("client with "+name, func(t *testing.T) {
			b := &fakeBackend{}
			s := serve(t, b)
			resp, body := s.raw(t, "POST", "/v1/stop", "", map[string]string{"Mcsctl-Protocol": version})
			if resp.StatusCode != 400 || resp.Header.Get("Mcsctl-Protocol") != "1" || !strings.Contains(body, "api.protocol") {
				t.Errorf("%d %v %s", resp.StatusCode, resp.Header, body)
			}
			if b.seen() != nil {
				t.Errorf("the request went through: %q", b.seen())
			}
		})
	}
}

func TestClientErrors(t *testing.T) {
	dir := shortDir(t)
	socket := filepath.Join(dir, "s")
	if _, err := Dial(socket).Status(t.Context()); !errors.Is(err, ErrNoDaemon) {
		t.Errorf("no socket: %v", err)
	}
	l, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket})
	must(t, err)
	l.SetUnlinkOnClose(false)
	l.Close()
	if _, err := Dial(socket).Status(t.Context()); !errors.Is(err, ErrNoDaemon) {
		t.Errorf("nobody behind the socket: %v", err)
	}
	testutil.NotAsRoot(t)
	must(t, os.Chmod(dir, 0))
	defer os.Chmod(dir, 0o700)
	if _, err := Dial(socket).Status(t.Context()); !errors.Is(err, ErrPermission) {
		t.Errorf("no permission: %v", err)
	}
}

func TestErrorsKeepEveryPart(t *testing.T) {
	b := &fakeBackend{act: func(string) error {
		return fmt.Errorf("context: %w", errors.Join(typedError{"supervisor.not_running"}, typedError{"supervisor.stopping"}, errors.New("plain 100%")))
	}}
	s := serve(t, b)
	err := Dial(s.socket).Start(t.Context())
	want := []i18n.Message{{Key: "supervisor.not_running"}, {Key: "supervisor.stopping"}, {Key: "error.other", Args: []string{"plain 100%"}}}
	if got := Messages(err); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if want := "the server is not running; the server is stopping; plain 100%"; err == nil || err.Error() != want {
		t.Errorf("got %q, want %q", err, want)
	}
}

func TestErrorCodes(t *testing.T) {
	for _, tt := range []struct {
		err  error
		code int
	}{
		{&Error{Code: 409, Msgs: []i18n.Message{{Key: "x"}}}, 409},
		{fmt.Errorf("w: %w", &Error{Code: 400, Msgs: []i18n.Message{{Key: "x"}}}), 400},
		{typedError{"supervisor.not_running"}, 409},
		{errors.New("disk on fire"), 500},
	} {
		s := serve(t, &fakeBackend{act: func(string) error { return tt.err }})
		if resp, body := s.raw(t, "POST", "/v1/start", "", nil); resp.StatusCode != tt.code {
			t.Errorf("%v: %d %s, want %d", tt.err, resp.StatusCode, body, tt.code)
		}
	}
}

func TestRejectedRequests(t *testing.T) {
	b := &fakeBackend{setup: func(context.Context, SetupRequest, func(Progress)) error { return nil }}
	s := serve(t, b)
	for _, tt := range []struct {
		method, path, body string
		code               int
		key                string
	}{
		{"GET", "/", "", 404, "api.not_found"},
		{"GET", "/v1/status/", "", 404, "api.not_found"},
		{"POST", "/v2/stop", "", 404, "api.not_found"},
		{"POST", "/v1/../v1//stop", "", 404, "api.not_found"},
		{"POST", "/v1/status", "", 405, "api.method"},
		{"POST", "/v1/players", "", 405, "api.method"},
		{"GET", "/v1/stop", "", 405, "api.method"},
		{"DELETE", "/v1/setup", "", 405, "api.method"},
		{"BREW", "/v1/command", "", 405, "api.method"},
		{"POST", "/v1/command", "", 400, "api.bad_request"},
		{"POST", "/v1/command", `{"line":`, 400, "api.bad_request"},
		{"POST", "/v1/command", `{"line":5}`, 400, "api.bad_request"},
		{"POST", "/v1/command", `{"line":"list"}{"line":"stop"}`, 400, "api.bad_request"},
		{"POST", "/v1/setup", `[]`, 400, "api.bad_request"},
		{"POST", "/v1/stop", `{"now":"yes"}`, 400, "api.bad_request"},
		{"POST", "/v1/stop", `{"id":"a b"}`, 400, "api.bad_request"},
		{"POST", "/v1/restart", `{"id":"` + strings.Repeat("x", 65) + `"}`, 400, "api.bad_request"},
		{"POST", "/v1/cancel", "", 400, "api.bad_request"},
		{"GET", "/v1/cancel", "", 405, "api.method"},
		{"POST", "/v1/command", `{"line":"` + strings.Repeat("x", maxBody) + `"}`, 413, "api.too_large"},
		{"POST", "/v1/stop", strings.Repeat("x", maxBody+1), 413, "api.too_large"},
	} {
		resp, body := s.raw(t, tt.method, tt.path, tt.body, nil)
		if resp.StatusCode != tt.code || !strings.Contains(body, tt.key) || resp.Header.Get("Mcsctl-Protocol") != "1" {
			t.Errorf("%s %s: %d %v %.200s, want %d %s", tt.method, tt.path, resp.StatusCode, resp.Header, body, tt.code, tt.key)
		}
		if tt.code == 405 && resp.Header.Get("Allow") == "" {
			t.Errorf("%s %s: no Allow header", tt.method, tt.path)
		}
	}
	if b.seen() != nil {
		t.Errorf("some request went through: %q", b.seen())
	}
}

// Changes to mods are not undone: there is no route for it.
func TestNoModsUndoRoute(t *testing.T) {
	s := serve(t, &fakeBackend{})
	for _, method := range []string{"GET", "POST"} {
		resp, body := s.raw(t, method, "/v1/mods/undo", `{"id":"a","plan":"p"}`, nil)
		if resp.StatusCode != 404 || !strings.Contains(body, "api.not_found") {
			t.Errorf("%s: %d %.200s", method, resp.StatusCode, body)
		}
	}
}

func TestSlowRequestsAreCut(t *testing.T) {
	s := &service{socket: filepath.Join(shortDir(t), "s"), log: &syncBuffer{}}
	s.srv = NewServer(&fakeBackend{}, log.New(s.log, "", 0))
	if s.srv.ReadHeaderTimeout <= 0 || s.srv.MaxHeaderBytes <= 0 {
		t.Error("headers have no limits")
	}
	if s.srv.WriteTimeout != 0 || s.srv.ReadTimeout != 0 {
		t.Error("a limit on the whole exchange would cut the long answers")
	}
	s.srv.ReadHeaderTimeout = 20 * time.Millisecond
	s.listen(t)
	conn, err := net.Dial("unix", s.socket)
	must(t, err)
	defer conn.Close()
	io.WriteString(conn, "GET /v1/status HTTP/1.1\r\nHost: x\r\n")
	conn.SetReadDeadline(time.Now().Add(30 * time.Second))
	if _, err := io.ReadAll(conn); err != nil {
		t.Errorf("the server did not hang up: %v", err)
	}
}

func TestPanicGives500(t *testing.T) {
	b := &fakeBackend{act: func(name string) error {
		if name == "start" {
			panic("boom")
		}
		return nil
	}}
	s := serve(t, b)
	resp, body := s.raw(t, "POST", "/v1/start", "", nil)
	if resp.StatusCode != 500 || !strings.Contains(body, "api.internal") || resp.Header.Get("Mcsctl-Protocol") != "1" {
		t.Errorf("%d %v %s", resp.StatusCode, resp.Header, body)
	}
	if log := s.log.String(); !strings.Contains(log, "boom") || !strings.Contains(log, "/v1/start") {
		t.Errorf("not logged: %q", log)
	}
	must(t, Dial(s.socket).Stop(t.Context(), StopOptions{}))
}

func TestSetupStreams(t *testing.T) {
	received := make(chan struct{})
	b := &fakeBackend{setup: func(_ context.Context, r SetupRequest, on func(Progress)) error {
		if r.Admin != "Ana" || !r.AcceptEULA || r.Memory != "2G" || r.Version != "26.3" || r.Loader != "fabric" {
			return fmt.Errorf("request %+v", r)
		}
		on(Progress{Step: i18n.Message{Key: "loader.step.game"}})
		<-received // the client must get the line before the end
		on(Progress{Warning: i18n.Message{Key: "error.other", Args: []string{"careful"}}})
		return nil
	}}
	s := serve(t, b)
	var got []Progress
	err := Dial(s.socket).Setup(t.Context(), SetupRequest{Loader: "fabric", Version: "26.3", Memory: "2G", AcceptEULA: true, Admin: "Ana"}, func(p Progress) {
		if got = append(got, p); len(got) == 1 {
			close(received)
		}
	})
	must(t, err)
	want := []Progress{
		{Step: i18n.Message{Key: "loader.step.game"}},
		{Warning: i18n.Message{Key: "error.other", Args: []string{"careful"}}},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
}

func TestSetupOptions(t *testing.T) {
	want := SetupOptions{
		State: SetupRecover, Dir: "/var/lib/mcsctl/minecraft", Loaders: []string{"fabric", "paper"}, Loader: "paper",
		VersionsError: []i18n.Message{{Key: "setup.versions_failed", Args: []string{"Paper"}}},
		MemoryTotal:   8 << 30, MemoryDefault: "6G", Found: &Found{Loader: "fabric", GameVersion: "26.3", World: "mundo"},
		MoreVersions: true,
		Entries:      []string{"world"}, EntryCount: 2,
	}
	var asked []string
	b := &fakeBackend{options: func(loader string, unstable bool) (SetupOptions, error) {
		asked = append(asked, fmt.Sprint(loader, " ", unstable))
		if loader == "x&y" {
			return SetupOptions{}, Fail(http.StatusBadRequest, "loader.unknown", loader)
		}
		return want, nil
	}}
	c := Dial(serve(t, b).socket)
	got, err := c.SetupOptions(t.Context(), "paper", true)
	must(t, err)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v\nwant %+v", got, want)
	}
	if _, err := c.SetupOptions(t.Context(), "", false); err != nil {
		t.Error(err)
	}
	_, err = c.SetupOptions(t.Context(), "x&y", false)
	var e *Error
	if !errors.As(err, &e) || e.Code != http.StatusBadRequest || e.Msgs[0].Key != "loader.unknown" {
		t.Errorf("got %#v", err)
	}
	if want := []string{"paper true", " false", "x&y false"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
}

// All the versions of a loader, for the list of the onboarding, once its first ones
// are not enough.
func TestSetupVersions(t *testing.T) {
	want := SetupVersions{Loader: "paper", Versions: []string{"26.4-rc-1", "26.3", "26.2"}}
	var asked []string
	b := &fakeBackend{versions: func(loader string, unstable bool) (SetupVersions, error) {
		asked = append(asked, fmt.Sprint(loader, " ", unstable))
		if loader == "x&y" {
			return SetupVersions{}, Fail(http.StatusBadRequest, "loader.unknown", loader)
		}
		return want, nil
	}}
	s := serve(t, b)
	c := Dial(s.socket)
	got, err := c.SetupVersions(t.Context(), "paper", true)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	_, err = c.SetupVersions(t.Context(), "x&y", false)
	var e *Error
	if !errors.As(err, &e) || e.Code != http.StatusBadRequest || e.Msgs[0].Key != "loader.unknown" {
		t.Errorf("got %#v", err)
	}
	if want := []string{"paper true", "x&y false"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	if resp, _ := s.raw(t, "POST", "/v1/setup/versions", "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", resp.StatusCode)
	}
}

func TestSetupPlan(t *testing.T) {
	want := SetupPlan{Loader: "paper", Version: "26.4-snapshot-2", Build: "11", Unstable: true, JavaMajor: 29, JavaHint: "sudo apt install openjdk-29-jre-headless"}
	var asked []string
	b := &fakeBackend{plan: func(loader, version string, unstable bool) (SetupPlan, error) {
		asked = append(asked, fmt.Sprint(loader, " ", version, " ", unstable))
		return want, nil
	}}
	c := Dial(serve(t, b).socket)
	got, err := c.SetupPlan(t.Context(), "paper", "26.4-snapshot-2", true)
	if err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
	if _, err := c.SetupPlan(t.Context(), "fabric", "", false); err != nil {
		t.Error(err)
	}
	if want := []string{"paper 26.4-snapshot-2 true", "fabric  false"}; !slices.Equal(asked, want) {
		t.Errorf("asked %q, want %q", asked, want)
	}
	s := serve(t, b)
	if resp, _ := s.raw(t, "POST", "/v1/setup/plan", "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("POST: %d", resp.StatusCode)
	}
}

func TestSetupErrors(t *testing.T) {
	failure := errors.Join(typedError{"supervisor.not_running"}, errors.New("disk"))
	want := []i18n.Message{{Key: "supervisor.not_running"}, {Key: "error.other", Args: []string{"disk"}}}
	for name, steps := range map[string]int{"before any step": 0, "after a step": 1} {
		t.Run(name, func(t *testing.T) {
			s := serve(t, &fakeBackend{setup: func(_ context.Context, _ SetupRequest, on func(Progress)) error {
				for range steps {
					on(Progress{Step: i18n.Message{Key: "loader.step.game"}})
				}
				return failure
			}})
			n := 0
			err := Dial(s.socket).Setup(t.Context(), SetupRequest{}, func(Progress) { n++ })
			if got := Messages(err); !reflect.DeepEqual(got, want) || n != steps {
				t.Errorf("%d steps and %v, want %d and %v", n, got, steps, want)
			}
		})
	}
}

func TestSetupInterrupted(t *testing.T) {
	s := serve(t, &fakeBackend{setup: func(_ context.Context, _ SetupRequest, on func(Progress)) error {
		on(Progress{Step: i18n.Message{Key: "loader.step.game"}})
		panic("boom")
	}})
	if err := Dial(s.socket).Setup(t.Context(), SetupRequest{}, func(Progress) {}); !errors.Is(err, ErrInterrupted) {
		t.Errorf("got %v", err)
	}
}

func TestCancelledRequest(t *testing.T) {
	entered, leave := make(chan struct{}), make(chan struct{})
	s := serve(t, &fakeBackend{act: func(string) error { close(entered); <-leave; return nil }})
	defer close(leave)
	ctx, cancel := context.WithCancel(t.Context())
	go func() { <-entered; cancel() }()
	if err := Dial(s.socket).Stop(ctx, StopOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}

// TestStalledBodies sends headers that promise a body, and then nothing.
func TestStalledBodies(t *testing.T) {
	for _, length := range []string{"Content-Length: 1000", "Transfer-Encoding: chunked"} {
		for _, tt := range []struct{ name, request, protocol, code string }{
			{"accepted", "POST /v1/command", "1", "400"},
			{"wrong protocol", "POST /v1/command", "9", "400"},
			{"unknown path", "POST /nothing", "1", "404"},
			{"wrong method", "DELETE /v1/stop", "1", "405"},
		} {
			t.Run(length+" "+tt.name, func(t *testing.T) {
				b := &fakeBackend{}
				s := &service{socket: filepath.Join(shortDir(t), "s"), log: &syncBuffer{}}
				s.srv = NewServer(b, log.New(s.log, "", 0))
				s.srv.Handler.(*handler).bodyTimeout = 50 * time.Millisecond
				closed := make(chan struct{})
				s.srv.ConnState = func(_ net.Conn, st http.ConnState) {
					if st == http.StateClosed { // the last thing its goroutine does
						close(closed)
					}
				}
				s.listen(t)
				conn, err := net.Dial("unix", s.socket)
				must(t, err)
				defer conn.Close()
				fmt.Fprintf(conn, "%s HTTP/1.1\r\nHost: x\r\nMcsctl-Protocol: %s\r\n%s\r\n\r\n", tt.request, tt.protocol, length)
				conn.SetReadDeadline(time.Now().Add(10 * time.Second))
				answer, err := io.ReadAll(conn) // until the server hangs up
				if err != nil || !strings.HasPrefix(string(answer), "HTTP/1.1 "+tt.code) {
					t.Errorf("got %q, %v", answer, err)
				}
				select {
				case <-closed:
				case <-time.After(10 * time.Second):
					t.Error("the connection is still open in the server")
				}
				if b.seen() != nil {
					t.Errorf("calls %q", b.seen())
				}
			})
		}
	}
}

func TestLongAnswerOutlivesTheBodyLimit(t *testing.T) {
	const limit = 30 * time.Millisecond
	b := &fakeBackend{setup: func(ctx context.Context, _ SetupRequest, on func(Progress)) error {
		for range 5 {
			select {
			case <-ctx.Done():
				return errors.New("cancelled")
			case <-time.After(limit):
			}
			on(Progress{Step: i18n.Message{Key: "loader.step.game"}})
		}
		return ctx.Err()
	}}
	s := &service{socket: filepath.Join(shortDir(t), "s"), log: &syncBuffer{}}
	s.srv = NewServer(b, log.New(s.log, "", 0))
	s.srv.Handler.(*handler).bodyTimeout = limit
	s.listen(t)
	must(t, Dial(s.socket).Setup(t.Context(), SetupRequest{}, func(Progress) {}))
}

// Without a body net/http is already waiting for the client to leave when the
// limit is set, and would take it for that.
func TestLongRequestWithoutBodyIsNotCancelled(t *testing.T) {
	const limit = 30 * time.Millisecond
	s := &service{socket: filepath.Join(shortDir(t), "s"), log: &syncBuffer{}}
	s.srv = NewServer(&fakeBackend{act: func(string) error { time.Sleep(4 * limit); return nil }}, log.New(s.log, "", 0))
	inner := s.srv.Handler.(*handler)
	inner.bodyTimeout = limit
	ended := make(chan error, 1)
	s.srv.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		inner.ServeHTTP(w, r)
		ended <- r.Context().Err()
	})
	s.listen(t)
	must(t, Dial(s.socket).Stop(t.Context(), StopOptions{}))
	if err := <-ended; err != nil {
		t.Errorf("the request was cancelled: %v", err)
	}
}

func TestFirstOfAnEmptyError(t *testing.T) {
	if got := First(&Error{Code: 500}); got.Key != "" {
		t.Errorf("got %v", got)
	}
}

func TestKnownErrorKeepsSeveralMessages(t *testing.T) {
	err := &Error{Code: 409, Msgs: []i18n.Message{First(ErrTooLate), {Key: "other.key"}}}
	var got *Error
	if !errors.As(knownError(err), &got) || len(got.Msgs) != 2 || got.Msgs[1].Key != "other.key" {
		t.Errorf("got %v", knownError(err))
	}
	if errors.Is(knownError(err), ErrTooLate) {
		t.Error("two messages were taken for one")
	}
}

func TestOperationsKnowTheirErrors(t *testing.T) {
	s := serve(t, &fakeBackend{act: func(string) error { return ErrOtherOperation }})
	c := Dial(s.socket)
	_, kill := c.Kill(t.Context(), KillOptions{})
	for name, err := range map[string]error{
		"start":   c.Start(t.Context()),
		"restart": c.Restart(t.Context(), StopOptions{}),
		"kill":    kill,
	} {
		if !errors.Is(err, ErrOtherOperation) {
			t.Errorf("%s: got %v", name, err)
		}
	}
}

func TestEveryLanguageDeleteWordIsAccepted(t *testing.T) {
	for _, lang := range []string{"en", "es"} {
		if word := i18n.New(lang).T("delete.word"); !DeleteWord(word) {
			t.Errorf("%s: %q is not accepted", lang, word)
		}
	}
	if DeleteWord("Confirm") {
		t.Error("Confirm is accepted")
	}
}

func (b *fakeBackend) Mods() (Mods, error) {
	b.called("mods")
	return b.mods, nil
}

func (b *fakeBackend) ModsPlan(_ context.Context, changes []state.ModChange) (ModsPlan, error) {
	b.called("mods plan %+v", changes)
	if b.act != nil {
		return ModsPlan{}, b.act("mods plan")
	}
	return b.modsPlan, nil
}

func (b *fakeBackend) ApplyMods(_ context.Context, user string, r ApplyModsRequest, on func(Progress)) error {
	backup := "nil"
	if r.Backup != nil {
		backup = strconv.FormatBool(*r.Backup)
	}
	b.called("apply %s %s %v %s %+v by %s", r.ID, r.Plan, r.Now, backup, r.Changes, user)
	on(Progress{Step: i18n.Message{Key: "mods.done"}})
	return b.do("apply", user)
}

func (b *fakeBackend) CheckMod(_ context.Context, user, file string) (ModCheck, error) {
	b.called("check %q by %s", file, user)
	return b.modCheck, b.do("check", user)
}

func (b *fakeBackend) SearchMods(_ context.Context, q ModQuery) (ModResults, error) {
	b.called("search %+v", q)
	return b.modResults, nil
}

func (b *fakeBackend) ModCard(_ context.Context, q ModQuery) (ModCard, error) {
	b.called("card %+v", q)
	return b.modCard, nil
}

func TestOneModRoutes(t *testing.T) {
	step := state.ModUpdate{File: "a b.jar", Project: "p", Name: "A", From: "1", To: "2"}
	b := &fakeBackend{
		modCheck: ModCheck{File: "a b.jar", Name: "A", Update: &step, With: []state.ModUpdate{{File: "c.jar", Name: "C", From: "1", To: "3"}}, Why: "older_version", Needs: "C",
			Broken: []ModConflict{{Name: "A", With: "B", Certain: true}}, Missing: []ModConflict{{Name: "A", With: "x"}}, Off: []state.Jar{{File: "d.jar", Name: "D", Why: "asked"}}},
	}
	s := serve(t, b)
	c := Dial(s.socket)
	if got, err := c.CheckMod(t.Context(), "a b.jar"); err != nil || !reflect.DeepEqual(got, b.modCheck) {
		t.Errorf("check: %+v, %v", got, err)
	}
	for path, method := range map[string]string{"/v1/mods/check": "POST"} {
		if resp, body := s.raw(t, method, path, "{}", nil); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s without a file: %d %s", path, resp.StatusCode, body)
		}
	}
	want := []string{`check "a b.jar" by ` + me(t), "check by " + me(t)}
	if got := b.seen(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	for path, method := range map[string]string{"/v1/mods/check": "GET", "/v1/mods/search": "POST", "/v1/mods/card": "POST"} {
		if resp, body := s.raw(t, method, path+"?file=a.jar", "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: %d %s", method, path, resp.StatusCode, body)
		}
	}
	defer func(m map[string]route) { routes = m }(routes)
	routes = map[string]route{}
	if _, err := c.CheckMod(t.Context(), "a.jar"); First(err).Key != "api.old_service" {
		t.Errorf("an older service: %v", err)
	}
	if _, err := c.SearchMods(t.Context(), ModQuery{Text: "a"}); First(err).Key != "api.old_service" {
		t.Errorf("an older service: %v", err)
	}
	if _, err := c.ModCard(t.Context(), ModQuery{Name: "a"}); First(err).Key != "api.old_service" {
		t.Errorf("an older service: %v", err)
	}
}

func TestSearchRoute(t *testing.T) {
	hit := ModHit{Project: "p", Slug: "s", Title: "T", Description: "d", Author: "a", Downloads: 3}
	b := &fakeBackend{modResults: ModResults{Hits: []ModHit{hit}, Total: 41, Offset: 20}}
	s := serve(t, b)
	c := Dial(s.socket)
	q := ModQuery{Text: "a b&c", Loader: "paper", Game: "1.21.4", Offset: 20}
	if got, err := c.SearchMods(t.Context(), q); err != nil || !reflect.DeepEqual(got, b.modResults) {
		t.Errorf("search: %+v, %v", got, err)
	}
	for _, offset := range []string{"-1", "abc", "1e3"} {
		if resp, body := s.raw(t, "GET", "/v1/mods/search?q=a&offset="+offset, "", nil); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("offset %q: %d %s", offset, resp.StatusCode, body)
		}
	}
	if resp, body := s.raw(t, "GET", "/v1/mods/search?q=a", "", nil); resp.StatusCode != http.StatusOK {
		t.Errorf("no offset: %d %s", resp.StatusCode, body)
	}
	if want := "search " + fmt.Sprintf("%+v", q); b.seen()[0] != want {
		t.Errorf("calls %q, want %q", b.seen(), want)
	}
}

func TestCardRoute(t *testing.T) {
	b := &fakeBackend{modCard: ModCard{ModHit: ModHit{Project: "p", Title: "T"}, File: "a.jar", Own: true, Declared: ">=1",
		Versions: []ModVersion{{ID: "v", Number: "1", Beta: true, Published: time.Unix(5, 0).UTC(), Needs: []string{"B"}, Installed: true}},
		Similar:  []ModHit{{Project: "q", Title: "U"}}}}
	s := serve(t, b)
	c := Dial(s.socket)
	q := ModQuery{Name: "a b.jar", Loader: "fabric", Game: "1.21.4"}
	if got, err := c.ModCard(t.Context(), q); err != nil || !reflect.DeepEqual(got, b.modCard) {
		t.Errorf("card: %+v, %v", got, err)
	}
	if resp, body := s.raw(t, "GET", "/v1/mods/card?name=", "", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("without a name: %d %s", resp.StatusCode, body)
	}
}

func TestApplyModsRoute(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	c := Dial(s.socket)
	var steps []string
	on := func(p Progress) { steps = append(steps, p.Step.Key) }
	no := false
	changes := []state.ModChange{{Action: "disable", File: "a.jar", SHA512: "f0"}}
	for _, r := range []ApplyModsRequest{{ID: "m-1", Plan: "p", Now: true, Changes: changes}, {Plan: "p", Backup: &no}} {
		if err := c.ApplyMods(t.Context(), r, on); err != nil {
			t.Fatal(err)
		}
	}
	want := []string{"apply m-1 p true nil [{Action:disable Project: File:a.jar SHA512:f0 Name: Version:}] by " + me(t), "apply by " + me(t),
		"apply  p false false [] by " + me(t), "apply by " + me(t)}
	if got := b.seen(); !slices.Equal(got, want) || len(steps) != 2 {
		t.Errorf("calls %q, want %q, steps %q", got, want, steps)
	}
	b.act = func(string) error { return ErrPlanChanged }
	if err := c.ApplyMods(t.Context(), ApplyModsRequest{Plan: "p"}, on); !errors.Is(err, ErrPlanChanged) {
		t.Errorf("another plan: %v", err)
	}
	for _, r := range []ApplyModsRequest{{}, {Plan: "p", ID: "no spaces"}} {
		if err := c.ApplyMods(t.Context(), r, on); First(err).Key != "api.bad_request" {
			t.Errorf("%+v: %v", r, err)
		}
	}
	defer func(m map[string]route) { routes = m }(routes)
	routes = map[string]route{}
	if err := c.ApplyMods(t.Context(), ApplyModsRequest{Plan: "p"}, on); First(err).Key != "api.old_service" {
		t.Errorf("an older service: %v", err)
	}
}

func TestModsRoutes(t *testing.T) {
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	change := state.ModChange{Action: "update", Project: "p", File: "a.jar", SHA512: "f0", Name: "A"}
	step := state.ModUpdate{File: "a.jar", Project: "p", Name: "A", From: "1", To: "2"}
	b := &fakeBackend{
		mods: Mods{
			Loader: "fabric", Game: "26.3", Cut: true, Checked: at,
			LastFailure: &state.Failure{At: at, Reason: []i18n.Message{{Key: "mods.lost", Args: []string{"a.jar"}}}},
			Installed: []Mod{
				{File: "a.jar", SHA512: "f0", Name: "A", ID: "a", Version: "1", Project: "p", Copy: true, Update: &step, NeededBy: []ModRef{{Name: "B", File: "b.jar.disabled"}}},
				{File: "b.jar.disabled", Name: "B", Own: true, Disabled: true, ByChange: true, Unreadable: true, Needs: []ModRef{{Name: "A", File: "a.jar"}, {Name: "x"}}},
			},
		},
		modsPlan: ModsPlan{
			ID: "id", Loader: "fabric", Game: "26.3", Changes: []state.ModChange{change}, Updates: []state.ModUpdate{step},
			Off: []state.Jar{{File: "c.jar", Name: "C", Why: "asked"}}, Enabled: []ModOn{{File: "d.jar.disabled", Name: "D", NeededBy: "A"}},
			Removed: []state.Jar{{File: "e.jar"}}, Waiting: []state.Jar{{File: "f.jar"}}, Unchecked: []state.Jar{{File: "g.jar"}},
			Lost: []string{"C"}, Copies: []string{"A"}, Broken: []ModConflict{{Name: "A", With: "B", Certain: true}}, Missing: []ModConflict{{Name: "A", With: "x"}},
			MayHave: []string{"h.jar"}, Stale: []StaleChange{{ModChange: change, Why: "gone", Needs: "Z"}}, Done: []state.ModChange{change},
			Cut: true, Restart: true, Players: &Players{Online: 1, Max: 20, Names: []string{"Ana"}},
			Problems: []i18n.Message{{Key: "mods.stale", Args: []string{"A"}}}, Free: &FreeOffer{IDs: []string{"x"}, Bytes: 7},
			NoBackup: BackupPlan{Problems: []i18n.Message{{Key: "mods.stale", Args: []string{"A"}}}}, Unsaved: []SetAside{{Dir: "/srv/a-old"}},
			Notes: []i18n.Message{{Key: "mods.kept_off", Args: []string{"A"}}},
		},
	}
	s := serve(t, b)
	c := Dial(s.socket)
	if got, err := c.Mods(t.Context()); err != nil || !reflect.DeepEqual(got, b.mods) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, b.mods)
	}
	if got, err := c.ModsPlan(t.Context(), []state.ModChange{change}); err != nil || !reflect.DeepEqual(got, b.modsPlan) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, b.modsPlan)
	}
	want := []string{"mods", fmt.Sprintf("mods plan %+v", []state.ModChange{change})}
	if got := b.seen(); !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	b.act = func(string) error { return Fail(http.StatusConflict, "mods.two_changes", "A", "a.jar") }
	if _, err := c.ModsPlan(t.Context(), nil); First(err).Key != "mods.two_changes" {
		t.Errorf("a refused plan: %v", err)
	}
	for method, path := range map[string]string{"POST": "/v1/mods", "GET": "/v1/mods/plan", "DELETE": "/v1/mods/apply"} {
		if resp, body := s.raw(t, method, path, "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: %d %s", method, path, resp.StatusCode, body)
		}
	}
	for _, path := range []string{"/v1/mods/mark", "/v1/mods/discard"} {
		if resp, _ := s.raw(t, "POST", path, "{}", nil); resp.StatusCode != http.StatusNotFound {
			t.Errorf("%s is still there: %d", path, resp.StatusCode)
		}
	}
	if resp, body := s.raw(t, "POST", "/v1/mods/plan", "x", nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("a plan that is not JSON: %d %s", resp.StatusCode, body)
	}
	defer func(m map[string]route) { routes = m }(routes)
	routes = map[string]route{}
	if _, err := c.Mods(t.Context()); First(err).Key != "api.old_service" {
		t.Errorf("an older service: %v", err)
	}
}

func (b *fakeBackend) Updates() (Updates, error) {
	b.called("updates")
	return b.updates, nil
}

func (b *fakeBackend) CheckUpdates(_ context.Context, user string) (Updates, error) {
	b.called("check updates by %s", user)
	return b.updates, b.do("check", user)
}

func (b *fakeBackend) UpdatePlan(context.Context) (ChangePlan, error) {
	b.called("update plan")
	return b.changePlan, nil
}

func (b *fakeBackend) UpgradePlan(_ context.Context, version string, unstable bool) (ChangePlan, error) {
	b.called("upgrade plan %q %v", version, unstable)
	if b.act != nil {
		return ChangePlan{}, b.act("upgrade plan")
	}
	return b.changePlan, nil
}

func (b *fakeBackend) ApplyUpdates(_ context.Context, user string, r ApplyRequest, on func(Progress)) error {
	b.called("apply %s %q %v %v by %s", r.ID, r.Game, r.DisableMissing, r.Now, user)
	on(Progress{Step: i18n.Message{Key: "update.downloading"}})
	return nil
}

func (b *fakeBackend) Upgrade(_ context.Context, user string, r UpgradeRequest, on func(Progress)) error {
	b.called("upgrade %s %q %q %v %v by %s", r.ID, r.Version, r.Confirm, r.Unstable, r.Now, user)
	on(Progress{Step: i18n.Message{Key: "update.downloading"}})
	return nil
}

func TestUpgradeRoute(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	c := Dial(s.socket)
	var steps []Progress
	must(t, c.Upgrade(t.Context(), UpgradeRequest{ID: "op-1", Version: "26.4-rc-1", Confirm: "26.4-rc-1", Unstable: true, Now: true}, func(p Progress) { steps = append(steps, p) }))
	if len(steps) != 1 || steps[0].Step.Key != "update.downloading" {
		t.Errorf("%+v", steps)
	}
	if got, want := b.seen(), []string{`upgrade op-1 "26.4-rc-1" "26.4-rc-1" true true by ` + me(t)}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	if resp, body := s.raw(t, "POST", "/v1/upgrade", `{"id":"no spaces"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an operation ID with a space: %d %s", resp.StatusCode, body)
	}
	if resp, body := s.raw(t, "GET", "/v1/upgrade", "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("upgrade with GET: %d %s", resp.StatusCode, body)
	}
}

func TestApplyUpdatesRoute(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	c := Dial(s.socket)
	var steps []Progress
	must(t, c.ApplyUpdates(t.Context(), ApplyRequest{ID: "op-1", Game: "26.3.1", DisableMissing: true, Now: true}, func(p Progress) { steps = append(steps, p) }))
	if len(steps) != 1 || steps[0].Step.Key != "update.downloading" {
		t.Errorf("%+v", steps)
	}
	if got, want := b.seen(), []string{`apply op-1 "26.3.1" true true by ` + me(t)}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	if resp, body := s.raw(t, "POST", "/v1/updates/apply", `{"id":"no spaces"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an operation ID with a space: %d %s", resp.StatusCode, body)
	}
	if resp, body := s.raw(t, "GET", "/v1/updates/apply", "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("apply with GET: %d %s", resp.StatusCode, body)
	}
}

func TestChangePlanRoutes(t *testing.T) {
	want := ChangePlan{
		Kind: "upgrade", From: "26.3", To: "26.2", Loader: "fabric", LoaderFrom: "0.20.1", LoaderTo: "0.20.1",
		Mods:      []state.ModUpdate{{File: "a.jar", Project: "p", Name: "A", From: "2", To: "1"}},
		Off:       []state.Jar{{File: "b.jar", Name: "B", Why: "no_version"}, {File: "c.jar", Name: "C", Why: "missing_dependency", Needs: "B"}},
		Unchecked: []state.Jar{{File: "own.jar", Name: "own", Why: "not_on_modrinth"}},
		Conflicts: []string{"D"}, Cut: true, Down: true, Unstable: true, FailedBefore: true,
		JavaMajor: 29, JavaHint: "sudo apt install openjdk-29-jre-headless", Confirm: "26.2",
		Players:  &Players{Online: 1, Max: 20, Names: []string{"Ana"}},
		Problems: []i18n.Message{{Key: "backup.no_space", Args: []string{"/b", "1 GB", "1 MB", "5 GB"}}},
		Free:     &FreeOffer{IDs: []string{"x"}, Bytes: 7},
		Unsaved:  []SetAside{{Dir: "/srv/a-old"}},
	}
	b := &fakeBackend{changePlan: want}
	s := serve(t, b)
	c := Dial(s.socket)
	for _, call := range []func() (ChangePlan, error){
		func() (ChangePlan, error) { return c.UpdatePlan(t.Context()) },
		func() (ChangePlan, error) { return c.UpgradePlan(t.Context(), "26.2", false) },
		func() (ChangePlan, error) { return c.UpgradePlan(t.Context(), "26.4-rc-1", true) },
	} {
		if got, err := call(); err != nil || !reflect.DeepEqual(got, want) {
			t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
		}
	}
	if got, want := b.seen(), []string{"update plan", `upgrade plan "26.2" false`, `upgrade plan "26.4-rc-1" true`}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	b.act = func(string) error { return Fail(http.StatusBadRequest, "loader.bad_version", "x") }
	if _, err := c.UpgradePlan(t.Context(), "x", false); len(Messages(err)) == 0 || Messages(err)[0].Key != "loader.bad_version" {
		t.Errorf("a failed plan: %v", err)
	}
	if resp, body := s.raw(t, "POST", "/v1/upgrade/plan", "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("a plan with POST: %d %s", resp.StatusCode, body)
	}
	if _, body := s.raw(t, "GET", "/v1/updates/plan", "", nil); !strings.Contains(body, `"kind":"upgrade","from":"26.3","to":"26.2","loader":"fabric","loader_from":"0.20.1"`) ||
		!strings.Contains(body, `"failed_before":true,"java_major":29,"java_found":false,"java_hint":`) {
		t.Errorf("plan in JSON: %s", body)
	}
}

func TestUpdatesRoutes(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	want := Updates{
		Found: &state.Found{
			Game:      "26.3",
			Mods:      []state.ModUpdate{{File: "a.jar", Project: "p", Name: "A", From: "1", To: "2"}},
			Loader:    &state.Step{From: "0.20.1", To: "0.20.2"},
			Hotfix:    &state.Hotfix{Version: "26.3.1", Missing: []state.Jar{{File: "b.jar", Name: "B", Why: "no_version"}}},
			Unchecked: []state.Jar{{File: "c.jar", Name: "C", Why: "missing_dependency", Needs: "D"}},
			Cut:       true,
		},
		Checked: at, Next: at.Add(time.Hour), AutoMods: true, Window: "04:00-06:00",
		Problem: []i18n.Message{{Key: "fetch.http_status", Args: []string{"x", "503"}}},
		Held:    []i18n.Message{{Key: "k"}},
	}
	b := &fakeBackend{updates: want}
	s := serve(t, b)
	c := Dial(s.socket)
	got, err := c.Updates(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
	if got, err = c.CheckUpdates(t.Context()); err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("check: got %+v, %v", got, err)
	}
	b.act = func(string) error { return Fail(http.StatusBadGateway, "fetch.http_status", "x", "503") }
	if _, err := c.CheckUpdates(t.Context()); len(Messages(err)) == 0 || Messages(err)[0].Key != "fetch.http_status" {
		t.Errorf("a failed check: %v", err)
	}
	if got, want := b.seen(), []string{"updates", "check updates by " + me(t), "check by " + me(t), "check updates by " + me(t), "check by " + me(t)}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	if resp, body := s.raw(t, "GET", "/v1/updates/check", "", nil); resp.StatusCode != http.StatusMethodNotAllowed {
		t.Errorf("a check with GET: %d %s", resp.StatusCode, body)
	}

	b.status = Status{Updates: &UpdatesBrief{Mods: 3, Loader: "0.20.2", Hotfix: "26.3.1", Checked: at}}
	if st, err := c.Status(t.Context()); err != nil || !reflect.DeepEqual(st.Updates, b.status.Updates) {
		t.Errorf("status %+v, %v", st.Updates, err)
	}
	if _, body := s.raw(t, "GET", "/v1/status", "", nil); !strings.Contains(body, `"updates":{"mods":3,"loader":"0.20.2","hotfix":"26.3.1","checked":`) {
		t.Errorf("status in JSON: %s", body)
	}
}

func (b *fakeBackend) UploadMod(_ context.Context, user, name string, body io.Reader, size int64) (ModUpload, error) {
	b.called("upload %s %d by %s", name, size, user)
	if b.act != nil {
		return ModUpload{}, b.act("upload")
	}
	n, err := io.Copy(io.Discard, body)
	if err != nil {
		b.called("read %d", n)
		return ModUpload{}, Fail(http.StatusBadRequest, "mods.upload_cut")
	}
	return ModUpload{File: name, Name: strconv.FormatInt(n, 10), Own: true}, nil
}

func TestUploadRoute(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	path := filepath.Join(t.TempDir(), "a b.jar")
	must(t, os.WriteFile(path, []byte("12345"), 0o644))
	got, err := Dial(s.socket).UploadMod(t.Context(), path)
	if want := (ModUpload{File: "a b.jar", Name: "5", Own: true}); err != nil || got != want {
		t.Errorf("got %+v, %v", got, err)
	}
	if want := []string{"upload a b.jar 5 by " + me(t)}; !slices.Equal(b.seen(), want) {
		t.Errorf("calls %q", b.seen())
	}
}

// A refusal before the jar is read reaches the client, whatever the size of the jar.
func TestUploadRefusedBeforeItIsSent(t *testing.T) {
	s := serve(t, &fakeBackend{act: func(string) error { return Fail(http.StatusConflict, "daemon.busy_mods") }})
	path := filepath.Join(t.TempDir(), "big.jar")
	must(t, os.WriteFile(path, make([]byte, 64<<20), 0o644))
	if _, err := Dial(s.socket).UploadMod(t.Context(), path); First(err).Key != "daemon.busy_mods" {
		t.Errorf("got %v", err)
	}
}

// reads is a body of left zero bytes.
type reads struct{ left int64 }

func (r *reads) Read(p []byte) (int, error) {
	if r.left == 0 {
		return 0, io.EOF
	}
	n := int(min(int64(len(p)), r.left))
	clear(p[:n])
	r.left -= int64(n)
	return n, nil
}

// send sends body to the upload route, with length as its Content-Length (-1: chunked).
func (s *service) upload(t *testing.T, body io.Reader, length int64) *http.Response {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), "POST", "http://mcsctl/v1/mods/upload?name=x.jar", body)
	must(t, err)
	req.ContentLength = length
	req.Header.Set("Mcsctl-Protocol", "1")
	tr := &http.Transport{DisableKeepAlives: true, DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		return new(net.Dialer).DialContext(ctx, "unix", s.socket)
	}}
	resp, err := tr.RoundTrip(req)
	must(t, err)
	resp.Body.Close()
	return resp
}

func TestUploadTooBig(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	conn, err := net.Dial("unix", s.socket)
	must(t, err)
	defer conn.Close()
	fmt.Fprintf(conn, "POST /v1/mods/upload?name=x.jar HTTP/1.1\r\nHost: x\r\nMcsctl-Protocol: 1\r\nContent-Length: %d\r\n\r\n", mods.MaxJarSize+1)
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if answer, err := io.ReadAll(conn); err != nil || !strings.HasPrefix(string(answer), "HTTP/1.1 413") {
		t.Errorf("said too big: %q, %v", answer, err)
	}
	if b.seen() != nil {
		t.Errorf("calls %q", b.seen())
	}
	// Chunked, it says no size and sends too much.
	if resp := s.upload(t, &reads{left: mods.MaxJarSize + 1}, -1); resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Errorf("sent too much: %d", resp.StatusCode)
	}
	if want := []string{"upload x.jar -1 by " + me(t), fmt.Sprintf("read %d", mods.MaxJarSize)}; !slices.Equal(b.seen(), want) {
		t.Errorf("calls %q", b.seen())
	}
}

// A body of an upload has longer than the others, and still a limit.
func TestUploadDeadline(t *testing.T) {
	b := &fakeBackend{}
	s := &service{socket: filepath.Join(shortDir(t), "s"), log: &syncBuffer{}}
	s.srv = NewServer(b, log.New(s.log, "", 0))
	h := s.srv.Handler.(*handler)
	if h.uploadTimeout != 10*time.Minute {
		t.Errorf("upload timeout %v", h.uploadTimeout)
	}
	h.bodyTimeout, h.uploadTimeout = 50*time.Millisecond, 300*time.Millisecond
	s.listen(t)
	conn, err := net.Dial("unix", s.socket)
	must(t, err)
	defer conn.Close()
	fmt.Fprintf(conn, "POST /v1/mods/upload?name=x.jar HTTP/1.1\r\nHost: x\r\nMcsctl-Protocol: 1\r\nContent-Length: 1000\r\n\r\n")
	time.Sleep(100 * time.Millisecond) // past the limit of the others
	fmt.Fprint(conn, "12345")
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	answer, err := io.ReadAll(conn) // until the server hangs up
	if err != nil || !strings.HasPrefix(string(answer), "HTTP/1.1 400") {
		t.Errorf("got %q, %v", answer, err)
	}
	if want := []string{"upload x.jar 1000 by " + me(t), "read 5"}; !slices.Equal(b.seen(), want) {
		t.Errorf("calls %q", b.seen())
	}
}

func TestUploadClientRefuses(t *testing.T) {
	dir := t.TempDir()
	c := Dial(filepath.Join(dir, "no-socket"))
	big := filepath.Join(dir, "big.jar")
	f, err := os.Create(big)
	must(t, err)
	must(t, f.Truncate(mods.MaxJarSize+1))
	must(t, f.Close())
	zip := filepath.Join(dir, "x.zip")
	must(t, os.WriteFile(zip, []byte("x"), 0o644))
	folder := filepath.Join(dir, "folder.jar")
	must(t, os.Mkdir(folder, 0o755))
	for path, key := range map[string]string{
		zip: "mods.upload_bad_name", folder: "mods.upload_not_file", big: "mods.upload_too_big",
		filepath.Join(dir, "missing.jar"): "mods.upload_cannot_read",
	} {
		_, err := c.UploadMod(t.Context(), path)
		if got := First(err).Key; got != key {
			t.Errorf("%s: %v, want %s", filepath.Base(path), err, key)
		}
	}
}
