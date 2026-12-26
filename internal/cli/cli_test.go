// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

const patience = 30 * time.Second

var (
	javaHome string // a fake one
	mcsctl   string // the real program
)

// helperVar makes this test binary act as mcsctl, for an account that was added
// to the group after it logged in. What sg relaunches prints its arguments.
const helperVar = "CLI_TEST_HELPER"

func TestMain(m *testing.M) {
	if groups := os.Getenv(helperVar); groups != "" {
		if os.Getenv("MCSCTL_SG") != "" && groups == "print" {
			json.NewEncoder(os.Stdout).Encode(os.Args[1:])
			os.Exit(7)
		}
		if groups == "panic" {
			os.Exit(panicInTUI())
		}
		a := newApp("test", os.Stdout, os.Stderr)
		a.group = func() (bool, bool) { return groups != "outsider", groups == "member" }
		os.Exit(a.run(os.Args[1:]))
	}
	os.Exit(testMain(m))
}

func testMain(m *testing.M) int {
	dir, err := os.MkdirTemp("", "cli")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)
	stop, err := testutil.GuardMain(dir)
	if err != nil {
		panic(err)
	}
	defer stop()
	javaHome, mcsctl = dir, filepath.Join(dir, "mcsctl")
	for out, pkg := range map[string]string{filepath.Join(dir, "bin", "java"): "../testserver", mcsctl: "../../cmd/mcsctl"} {
		cmd := exec.Command("go", "build", "-buildvcs=false", "-ldflags", "-X main.version=9.9", "-o", out, pkg)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
		if out, err := cmd.CombinedOutput(); err != nil {
			fmt.Fprintf(os.Stderr, "build %s: %v\n%s", pkg, err, out)
			return 1
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), []byte("JAVA_VERSION=\"25.0.1\"\n"), 0o644); err != nil {
		panic(err)
	}
	return m.Run()
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// place sets the environment for an empty installation.
func place(t *testing.T) paths.Paths {
	t.Helper()
	root, err := os.MkdirTemp("", "c") // short, for the socket
	must(t, err)
	t.Cleanup(func() { os.RemoveAll(root) })
	testutil.Guard(t, 0, root)
	for k, v := range map[string]string{
		"MCSCTL_SERVER_DIR": filepath.Join(root, "server"), "MCSCTL_CONFIG": filepath.Join(root, "config.toml"),
		"MCSCTL_STATE_DIR": filepath.Join(root, "state"), "MCSCTL_SOCKET": filepath.Join(root, "s"),
		"LC_ALL": "C", "JAVA_HOME": javaHome, "NOTIFY_SOCKET": "", "FAKE_MODE": "", "FAKE_ORPHAN_LIFE": "", "MCSCTL_SG": "",
	} {
		t.Setenv(k, v)
	}
	return paths.FromEnv()
}

// call runs mcsctl in this process.
func call(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	a := newApp("9.9", &out, &errOut)
	a.group = func() (bool, bool) { return false, false }
	code = a.run(args)
	return code, out.String(), errOut.String()
}

type fakeBackend struct {
	err   error
	lines []string
	setup api.SetupRequest
	steps []api.Progress
	calls []string
	dir   string         // of the server whose logs it shows
	live  chan logs.Line // what followers get apart from them; may be nil
	// What to do instead of reading its logs, if it is not nil.
	page    func() (logs.Page, error)
	follow  func() error
	status  func() api.Status
	killed  time.Time                                  // when what the last kill was about started
	restart string                                     // what it said of going on with one
	kill    func(api.KillOptions) error                // instead of noting it; may be nil
	outcome string                                     // what a kill says; forced if it is empty
	hold    chan struct{}                              // what commands wait for; may be nil
	stops   func(name string, o api.StopOptions) error // what stop and restart do; may be nil
	cancel  func(id string) error
	// Whether somebody has asked for the players.
	players bool
	// What answers about the settings; may be nil.
	settings *fakeSettings
	// The backups: what they do instead of noting the call, if they are not nil.
	backup   func(api.BackupRequest, func(api.Progress)) error
	backups  func(backup.Query) (api.BackupList, error)
	requests []api.BackupRequest
	queries  []backup.Query
	kept     backup.Info // what keeping one answers
	// Restoring and deleting the server: the plans, and what they do instead of noting the call.
	backupPlan  api.BackupPlan
	restorePlan api.RestorePlan
	deletePlan  api.DeletePlan
	restore     func(api.RestoreRequest, func(api.Progress)) error
	deleteAll   func(api.DeleteRequest, func(api.Progress)) error
	restores    []api.RestoreRequest
	deletions   []api.DeleteRequest
	freed       [][]string
	protected   [][]string
	info        backup.Info // what the lookup of one backup answers
	// Updates: what they say, and what a look finds; the plan by the options it is asked with.
	updates    api.Updates
	found      api.Updates
	updatePlan func() api.ChangePlan
	applying   []api.ApplyRequest
	apply      func(api.ApplyRequest, func(api.Progress)) error
	// Upgrades: the plan by the version asked, and what a change does instead of noting the call.
	upgradePlan func(version string, unstable bool) api.ChangePlan
	upgrading   []api.UpgradeRequest
	upgrade     func(api.UpgradeRequest) error
	// Mods: the list, the changes that plans were asked for, the plans, and what applying does
	// instead of noting the request; a check and the versions by file.
	modList      api.Mods
	planned      [][]state.ModChange
	modsPlan     func() api.ModsPlan
	modsApplying []api.ApplyModsRequest
	applyMods    func(api.ApplyModsRequest, func(api.Progress)) error
	modChecks    map[string]api.ModCheck
	// Finding mods: the search and the card by what they are asked, those asked, and what
	// sending a jar answers, by the name it is sent with.
	finds    func(api.ModQuery) api.ModResults
	cards    func(api.ModQuery) api.ModCard
	asked    []api.ModQuery
	uploaded []string
	uploads  map[string]api.ModUpload
	// Players: the list, the changes that plans were asked for, the plans, and what applying
	// does besides noting the request.
	roster          api.PlayerList
	playersPlanned  [][]api.PlayerChange
	playersPlan     func([]api.PlayerChange) api.PlayersPlan
	playersApplying []api.ApplyPlayersRequest
	applyPlayers    func(api.ApplyPlayersRequest, func(api.Progress)) error
	// Maintenance: the plan, the requests, and what one does besides noting it.
	maintenancePlan func(on bool) (api.MaintenancePlan, error)
	maintaining     []api.MaintenanceRequest
	setMaintenance  func(api.MaintenanceRequest, func(api.Progress)) error
}

func (b *fakeBackend) do(call string) error { b.calls = append(b.calls, call); return b.err }

func (b *fakeBackend) Status(players bool) api.Status {
	if players { // a stop looks at the status all the time
		b.players = true
	}
	if b.status != nil {
		return b.status()
	}
	return api.Status{}
}
func (b *fakeBackend) Start(string) error                        { return b.do("start") }
func (b *fakeBackend) Stop(_ string, o api.StopOptions) error    { return b.stopping("stop", o) }
func (b *fakeBackend) Restart(_ string, o api.StopOptions) error { return b.stopping("restart", o) }
func (b *fakeBackend) Cancel(_, id string) error                 { return b.cancel(id) }
func (b *fakeBackend) stopping(name string, o api.StopOptions) error {
	if b.stops != nil {
		return b.stops(name, o)
	}
	return b.do(name)
}
func (b *fakeBackend) Kill(_ string, o api.KillOptions) (api.Killed, error) {
	b.killed, b.restart = o.Started, o.Restart
	k := api.Killed{Outcome: api.Forced}
	if b.outcome != "" {
		k.Outcome = b.outcome
	}
	if b.kill != nil {
		return k, b.kill(o)
	}
	return k, b.do("kill")
}
func (b *fakeBackend) Command(_ context.Context, _, line string) ([]string, error) {
	if b.hold != nil {
		<-b.hold
	}
	return b.lines, b.do("command " + line)
}
func (b *fakeBackend) Completion() *complete.Data { return nil }
func (b *fakeBackend) KnownPlayers() []string     { return nil }
func (b *fakeBackend) Players() (api.PlayerList, error) {
	return b.roster, b.do("players")
}
func (b *fakeBackend) PlayersPlan(_ context.Context, changes []api.PlayerChange) (api.PlayersPlan, error) {
	b.playersPlanned = append(b.playersPlanned, changes)
	p := api.PlayersPlan{Changes: changes}
	if b.playersPlan != nil {
		p = b.playersPlan(changes)
	}
	return p, b.do("players plan")
}
func (b *fakeBackend) ApplyPlayers(_ context.Context, _ string, r api.ApplyPlayersRequest, on func(api.Progress)) error {
	b.playersApplying = append(b.playersApplying, r)
	if b.applyPlayers != nil {
		return b.applyPlayers(r, on)
	}
	return b.do("apply players")
}
func (b *fakeBackend) MaintenancePlan(_ context.Context, on bool) (api.MaintenancePlan, error) {
	if b.maintenancePlan != nil {
		return b.maintenancePlan(on)
	}
	return api.MaintenancePlan{}, b.do("maintenance plan")
}
func (b *fakeBackend) SetMaintenance(_ context.Context, _ string, r api.MaintenanceRequest, on func(api.Progress)) error {
	b.maintaining = append(b.maintaining, r)
	if b.setMaintenance != nil {
		return b.setMaintenance(r, on)
	}
	return b.do("maintenance")
}
func (b *fakeBackend) Setup(_ context.Context, _ string, r api.SetupRequest, on func(api.Progress)) error {
	b.setup = r
	for _, p := range b.steps {
		on(p)
	}
	return b.do("setup")
}

func (b *fakeBackend) Backup(_ context.Context, _ string, r api.BackupRequest, on func(api.Progress)) error {
	b.requests = append(b.requests, r)
	if b.backup != nil {
		return b.backup(r, on)
	}
	return b.do("backup")
}
func (b *fakeBackend) Backups(q backup.Query) (api.BackupList, error) {
	b.queries = append(b.queries, q)
	if b.backups != nil {
		return b.backups(q)
	}
	return api.BackupList{}, b.do("backups")
}
func (b *fakeBackend) BackupInfo(id string) (backup.Info, error) {
	return b.info, b.do("info " + id)
}
func (b *fakeBackend) KeepBackup(_, id string) (backup.Info, error) {
	return b.kept, b.do("keep " + id)
}
func (b *fakeBackend) RenameBackup(_, id, name string) (backup.Info, error) {
	info := b.kept
	info.Name = name
	return info, b.do("rename " + id + " " + name)
}
func (b *fakeBackend) DeleteBackup(_, id string) error { return b.do("delete " + id) }
func (b *fakeBackend) FreeBackups(_ context.Context, _ string, ids []string, protect ...string) error {
	b.freed, b.protected = append(b.freed, ids), append(b.protected, protect)
	return b.do("free " + strings.Join(ids, ","))
}
func (b *fakeBackend) BackupPlan(context.Context) (api.BackupPlan, error) {
	return b.backupPlan, b.do("backup plan")
}
func (b *fakeBackend) RestorePlan(_ context.Context, id string) (api.RestorePlan, error) {
	return b.restorePlan, b.do("restore plan " + id)
}
func (b *fakeBackend) Restore(_ context.Context, _ string, r api.RestoreRequest, on func(api.Progress)) error {
	b.restores = append(b.restores, r)
	if b.restore != nil {
		return b.restore(r, on)
	}
	return b.do("restore " + r.Backup)
}
func (b *fakeBackend) DeletePlan(context.Context) (api.DeletePlan, error) {
	return b.deletePlan, b.do("delete plan")
}
func (b *fakeBackend) Mods() (api.Mods, error) { return b.modList, b.do("mods") }
func (b *fakeBackend) ModsPlan(_ context.Context, changes []state.ModChange) (api.ModsPlan, error) {
	b.planned = append(b.planned, changes)
	if b.modsPlan != nil {
		return b.modsPlan(), b.do("mods plan")
	}
	return api.ModsPlan{}, b.do("mods plan")
}
func (b *fakeBackend) ApplyMods(_ context.Context, _ string, r api.ApplyModsRequest, on func(api.Progress)) error {
	b.modsApplying = append(b.modsApplying, r)
	if b.applyMods != nil {
		return b.applyMods(r, on)
	}
	return b.do("apply mods")
}
func (b *fakeBackend) CheckMod(_ context.Context, _, file string) (api.ModCheck, error) {
	return b.modChecks[file], b.do("check mod " + file)
}
func (b *fakeBackend) SearchMods(_ context.Context, q api.ModQuery) (api.ModResults, error) {
	b.asked = append(b.asked, q)
	if b.finds != nil {
		return b.finds(q), b.do("search mods")
	}
	return api.ModResults{}, b.do("search mods")
}
func (b *fakeBackend) ModCard(_ context.Context, q api.ModQuery) (api.ModCard, error) {
	b.asked = append(b.asked, q)
	if b.cards != nil {
		return b.cards(q), b.do("mod card")
	}
	return api.ModCard{}, b.do("mod card")
}
func (b *fakeBackend) UploadMod(_ context.Context, _, name string, _ io.Reader, _ int64) (api.ModUpload, error) {
	b.uploaded = append(b.uploaded, name)
	return b.uploads[name], b.do("upload mod")
}
func (b *fakeBackend) Updates() (api.Updates, error) { return b.updates, b.do("updates") }
func (b *fakeBackend) CheckUpdates(context.Context, string) (api.Updates, error) {
	b.updates = b.found
	return b.found, b.do("check updates")
}
func (b *fakeBackend) UpdatePlan(context.Context) (api.ChangePlan, error) {
	if b.updatePlan != nil {
		return b.updatePlan(), b.do("update plan")
	}
	return api.ChangePlan{}, b.do("update plan")
}
func (b *fakeBackend) UpgradePlan(_ context.Context, version string, unstable bool) (api.ChangePlan, error) {
	if b.upgradePlan != nil {
		return b.upgradePlan(version, unstable), b.do("upgrade plan")
	}
	return api.ChangePlan{}, b.do("upgrade plan")
}
func (b *fakeBackend) ApplyUpdates(_ context.Context, _ string, r api.ApplyRequest, on func(api.Progress)) error {
	b.applying = append(b.applying, r)
	if b.apply != nil {
		return b.apply(r, on)
	}
	return b.do("apply updates")
}
func (b *fakeBackend) Upgrade(_ context.Context, _ string, r api.UpgradeRequest, _ func(api.Progress)) error {
	b.upgrading = append(b.upgrading, r)
	if b.upgrade != nil {
		return b.upgrade(r)
	}
	return b.do("upgrade")
}
func (b *fakeBackend) DeleteServer(_ context.Context, _ string, r api.DeleteRequest, on func(api.Progress)) error {
	b.deletions = append(b.deletions, r)
	if b.deleteAll != nil {
		return b.deleteAll(r, on)
	}
	return b.do("delete server")
}

func (b *fakeBackend) SetupOptions(_ context.Context, loader string, _ bool) (api.SetupOptions, error) {
	if loader == "" {
		loader = "fabric"
	}
	return api.SetupOptions{
		State: b.Status(false).Setup, Dir: "/var/lib/mcsctl/minecraft", Loaders: []string{"fabric", "paper", "vanilla"}, Loader: loader,
		Versions: []string{"26.3", "26.2"}, MemoryTotal: 8 << 30, MemoryDefault: "6G",
	}, b.do("options")
}
func (b *fakeBackend) SetupPlan(context.Context, string, string, bool) (api.SetupPlan, error) {
	return api.SetupPlan{}, b.do("plan")
}
func (b *fakeBackend) SetupMods(context.Context, string, string, bool) (api.SetupMods, error) {
	return api.SetupMods{}, b.do("setup_mods")
}
func (b *fakeBackend) SetupVersions(_ context.Context, loader string, unstable bool) (api.SetupVersions, error) {
	v := []string{"26.3", "26.2"}
	if unstable {
		v = append([]string{"26.4-rc-1"}, v...)
	}
	return api.SetupVersions{Loader: loader, Versions: v}, b.do("versions")
}
func (b *fakeBackend) Settings() (api.Settings, error) { return b.settings.Settings() }
func (b *fakeBackend) SetSetting(user string, ch api.SettingChange) error {
	return b.settings.SetSetting(user, ch)
}
func (b *fakeBackend) SetSettings(string, api.SettingsChanges) error {
	return errors.New("the command line saves one at a time")
}
func (b *fakeBackend) SettingsFile(name string) (api.SettingsFile, error) {
	return b.settings.SettingsFile(name)
}
func (b *fakeBackend) SaveSettingsFile(user string, f api.SettingsFile) error {
	return b.settings.SaveSettingsFile(user, f)
}

func (b *fakeBackend) Logs(ctx context.Context, before *logs.Cursor, q logs.Query, limit int) (logs.Page, error) {
	if b.page != nil {
		return b.page()
	}
	if q != (logs.Query{}) {
		return logs.Matching(ctx, b.dir, before, q, limit)
	}
	return logs.Before(ctx, b.dir, before, limit)
}
func (b *fakeBackend) Follow(ctx context.Context, from logs.Cursor, emit func(logs.Line) error) error {
	if b.follow != nil {
		return b.follow()
	}
	select {
	case l := <-b.live:
		emit(l)
	default:
	}
	return logs.FollowUntil(ctx, nil, b.dir, from, emit)
}
func (b *fakeBackend) SearchLogs(ctx context.Context, q logs.Query, emit func(logs.Line) error) error {
	return logs.Search(ctx, b.dir, q, emit)
}

// serve returns what stops it, which also happens when the test ends.
func serve(t *testing.T, p paths.Paths, b *fakeBackend) (stop func()) {
	t.Helper()
	b.dir = p.ServerDir
	l, err := net.Listen("unix", p.Socket)
	must(t, err)
	srv := api.NewServer(b, log.New(io.Discard, "", 0))
	done := make(chan struct{})
	go func() { defer close(done); srv.Serve(l) }()
	stop = func() { srv.Close(); <-done }
	t.Cleanup(stop)
	return stop
}

func msg(key string, args ...string) i18n.Message { return i18n.Message{Key: key, Args: args} }

func TestControl(t *testing.T) {
	b := &fakeBackend{lines: []string{"one\x1b[2J", "two"}}
	serve(t, place(t), b)
	for _, tt := range []struct {
		args   []string
		call   string
		output string
	}{
		{[]string{"start"}, "start", "Minecraft is running"},
		{[]string{"stop"}, "stop", "Minecraft has stopped"},
		{[]string{"restart"}, "restart", "Minecraft is running"},
		{[]string{"cmd", "say hi"}, "command say hi", "one\ntwo\n"},
	} {
		b.calls, b.err = nil, nil
		code, out, errOut := call(tt.args...)
		if code != 0 || !strings.Contains(out, tt.output) || errOut != "" || !slices.Equal(b.calls, []string{tt.call}) {
			t.Errorf("%v: %d %q %q %v", tt.args, code, out, errOut, b.calls)
		}
		b.err = errors.Join(&api.Error{Code: 409, Msgs: []i18n.Message{msg("supervisor.not_running")}}, errors.New("disk"))
		code, out, errOut = call(tt.args...)
		if code != 1 || strings.Contains(out, tt.output) || errOut != "Error: the server is not running\nError: disk\n" {
			t.Errorf("%v failing: %d %q %q", tt.args, code, out, errOut)
		}
	}
}

// A stop of a Minecraft that was not running is not a failure.
func TestStopWhenStopped(t *testing.T) {
	b := &fakeBackend{err: api.Fail(409, "daemon.already_stopped")}
	serve(t, place(t), b)
	for lang, want := range map[string]string{"en": "Minecraft was already stopped\n", "es": "Minecraft ya estaba parado\n"} {
		t.Setenv("LC_ALL", lang)
		if code, out, errOut := call("stop"); code != 0 || out != want || errOut != "" {
			t.Errorf("%s: %d %q %q", lang, code, out, errOut)
		}
	}
}

func TestOnlyStatusAsksForThePlayers(t *testing.T) {
	p := place(t)
	must(t, os.MkdirAll(filepath.Join(p.ServerDir, "logs"), 0o755))
	b := &fakeBackend{}
	serve(t, p, b)
	for _, args := range [][]string{{"start"}, {"stop"}, {"restart"}, {"cmd", "say hi"}, {"setup", "--accept-eula"}, {"logs"}} {
		if code, _, errOut := call(args...); code != 0 || b.players {
			t.Errorf("%v: %d %s, players %v", args, code, errOut, b.players)
		}
	}
	for _, args := range [][]string{{"status"}, {"status", "--json"}} {
		b.players = false
		if call(args...); !b.players {
			t.Errorf("%v does not ask for the players", args)
		}
	}
}

func TestSetup(t *testing.T) {
	b := &fakeBackend{steps: []api.Progress{{Step: msg("loader.step.game")}, {Warning: msg("error.other", "careful")}}}
	serve(t, place(t), b)
	code, out, errOut := call("setup", "--accept-eula", "--version", "26.3", "--memory", "4G", "--admin", "Ana")
	if code != 0 || !strings.Contains(out, "Downloading the Minecraft server\n") || !strings.Contains(errOut, "careful") || strings.Contains(out, "careful") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if want := (api.SetupRequest{Loader: "fabric", Version: "26.3", Memory: "4G", AcceptEULA: true, Admin: "Ana"}); !reflect.DeepEqual(b.setup, want) {
		t.Errorf("got %+v", b.setup)
	}
	b.err = errors.New("no luck")
	if code, _, errOut := call("setup", "--accept-eula"); code != 1 || !strings.Contains(errOut, "no luck") {
		t.Errorf("%d %q", code, errOut)
	}
}

func TestSetupFlags(t *testing.T) {
	b := &fakeBackend{}
	serve(t, place(t), b)
	for _, tt := range []struct {
		args []string
		want api.SetupRequest
	}{
		{[]string{"--accept-eula", "--loader", "paper"}, api.SetupRequest{Loader: "paper", AcceptEULA: true}},
		{[]string{"--accept-eula", "--no-whitelist"}, api.SetupRequest{Loader: "fabric", AcceptEULA: true, Open: true}},
		{[]string{"--accept-eula", "--loader", "vanilla", "--unstable", "--version", "26.4-snapshot-1"},
			api.SetupRequest{Loader: "vanilla", Version: "26.4-snapshot-1", AcceptEULA: true, Unstable: true}},
		{[]string{"--accept-eula", "--hardcore"}, api.SetupRequest{Loader: "fabric", AcceptEULA: true, Hardcore: true}},
		// It keeps the server that is there, so there is no EULA to accept.
		{[]string{"--recover"}, api.SetupRequest{Recover: true}},
		{[]string{"--recover", "--memory", "3G"}, api.SetupRequest{Recover: true, Memory: "3G"}},
		// What does not go with it, the service refuses.
		{[]string{"--recover", "--loader", "paper"}, api.SetupRequest{Recover: true, Loader: "paper"}},
	} {
		b.setup = api.SetupRequest{}
		code, out, errOut := call(append([]string{"setup"}, tt.args...)...)
		if code != 0 || !reflect.DeepEqual(b.setup, tt.want) {
			t.Errorf("%v: %d %q %q, %+v", tt.args, code, out, errOut, b.setup)
		}
		private, open := strings.Contains(out, "Only the players in the whitelist"), strings.Contains(out, "anybody")
		if private != (!tt.want.Recover && !tt.want.Open) || open != tt.want.Open {
			t.Errorf("%v: %q", tt.args, out)
		}
	}
}

func TestSetupModsFlag(t *testing.T) {
	b := &fakeBackend{}
	serve(t, place(t), b)
	code, out, errOut := call("setup", "--accept-eula", "--mods", "lithium,ferrite-core")
	if want := []api.ModPick{{Project: "lithium"}, {Project: "ferrite-core"}}; code != 0 || !reflect.DeepEqual(b.setup.Mods, want) {
		t.Errorf("%d %q %q, %+v", code, out, errOut, b.setup)
	}
	b.setup = api.SetupRequest{}
	if call("setup", "--accept-eula"); b.setup.Mods != nil {
		t.Errorf("without --mods: %+v", b.setup.Mods)
	}
}

func TestSetupBackupFlags(t *testing.T) {
	b := &fakeBackend{}
	serve(t, place(t), b)
	for _, tt := range []struct {
		args  []string
		every string
		keep  *int
	}{
		{[]string{"--accept-eula"}, "", nil},
		{[]string{"--accept-eula", "--backups-every", "12h", "--backups-keep", "5"}, "12h", new(5)},
		{[]string{"--accept-eula", "--backups-every", "0s"}, "0s", nil},
		// What is out of range, the service refuses.
		{[]string{"--accept-eula", "--backups-keep", "0"}, "", new(0)},
	} {
		b.setup = api.SetupRequest{}
		if code, out, errOut := call(append([]string{"setup"}, tt.args...)...); code != 0 {
			t.Errorf("%v: %d %q %q", tt.args, code, out, errOut)
		}
		if b.setup.BackupsEvery != tt.every || !reflect.DeepEqual(b.setup.BackupsKeep, tt.keep) {
			t.Errorf("%v: %+v", tt.args, b.setup)
		}
	}
}

func TestSetupNeedsFlag(t *testing.T) {
	b := &fakeBackend{}
	serve(t, place(t), b)
	code, _, errOut := call("setup", "--admin", "Ana")
	if code != 1 || !strings.Contains(errOut, "https://aka.ms/MinecraftEULA") || !strings.Contains(errOut, "--accept-eula") || b.calls != nil {
		t.Errorf("%d %q %v", code, errOut, b.calls)
	}
}

func TestConnectionErrors(t *testing.T) {
	p := place(t)
	code, out, errOut := call("start")
	if code != 1 || out != "" || !strings.Contains(errOut, "sudo systemctl start mcsctl") {
		t.Errorf("no service: %d %q %q", code, out, errOut)
	}
	closed(t, p)
	code, out, errOut = call("stop")
	if code != 1 || out != "" || !strings.Contains(errOut, "sudo usermod -aG minecraft $USER") || !strings.Contains(errOut, "log in again") {
		t.Errorf("no permission: %d %q %q", code, out, errOut)
	}
}

// closed makes the socket unreachable for this account.
func closed(t *testing.T, p paths.Paths) {
	t.Helper()
	testutil.NotAsRoot(t)
	dir := filepath.Join(filepath.Dir(p.Socket), "x")
	must(t, os.Mkdir(dir, 0))
	t.Setenv("MCSCTL_SOCKET", filepath.Join(dir, "s"))
}

func TestLanguage(t *testing.T) {
	p := place(t)
	want := func(text string) {
		t.Helper()
		if _, _, errOut := call("start"); !strings.Contains(errOut, text) {
			t.Errorf("got %q, want %q", errOut, text)
		}
	}
	want("is not running")
	t.Setenv("LC_ALL", "es_ES.UTF-8")
	want("no está en marcha")
	must(t, os.WriteFile(p.Config, []byte("[ui]\nlanguage = \"en\"\n"), 0o644))
	want("is not running")
	must(t, os.WriteFile(p.Config, []byte("broken"), 0o644))
	want("no está en marcha")
}

func TestHelp(t *testing.T) {
	place(t)
	for lang, words := range map[string][]string{
		"en": {"Usage:", "Commands:", "Options:", "show this help"},
		"es": {"Uso:", "Comandos:", "Opciones:", "muestra esta ayuda"},
	} {
		t.Setenv("LC_ALL", lang)
		for _, args := range [][]string{{}, {"--help"}, {"help"}} {
			code, out, errOut := call(args...)
			if code != 0 || errOut != "" {
				t.Errorf("%s %v: %d %q", lang, args, code, errOut)
			}
			for _, w := range append(words, "serve", "setup", "start", "stop", "restart", "cmd", "backup", "delete-server") {
				if !strings.Contains(out, w) {
					t.Errorf("%s %v: no %q in\n%s", lang, args, w, out)
				}
			}
			for _, w := range []string{"Ctrl+T", "Shift", "Option", "Fn", "iTerm2"} { // to copy text
				if !strings.Contains(out, w) {
					t.Errorf("%s %v: no %q in\n%s", lang, args, w, out)
				}
			}
			if strings.Contains(out, "cli.") || strings.Contains(out, "completion") {
				t.Errorf("%s: %s", lang, out)
			}
		}
		for _, args := range [][]string{{"setup", "-h"}, {"help", "setup"}} {
			code, out, _ := call(args...)
			if code != 0 || !strings.Contains(out, words[0]) || !strings.Contains(out, "--accept-eula") || !strings.Contains(out, "--memory") || strings.Contains(out, "cli.") {
				t.Errorf("%s %v: %d %s", lang, args, code, out)
			}
		}
	}
	if code, out, _ := call("--version"); code != 0 || out != "mcsctl 9.9\n" {
		t.Errorf("version: %d %q", code, out)
	}
}

func TestUsageErrors(t *testing.T) {
	b := &fakeBackend{}
	serve(t, place(t), b)
	for _, tt := range []struct {
		args string
		want string
	}{
		{"nonsense", "nonsense no es un comando"},
		{"help nonsense", "nonsense no es un comando"},
		{"start now", "now"},
		{"start --fast", "--fast no es una opción"},
		{"start -x", "-x no es una opción"},
		{"setup --memory", "--memory necesita un valor"},
		{"setup --accept-eula=perhaps", "--accept-eula"},
		{"cmd", "entre comillas"},
		{"cmd say hi", "entre comillas"},
	} {
		t.Setenv("LC_ALL", "es")
		code, out, errOut := call(strings.Fields(tt.args)...)
		if code != 1 || out != "" || !strings.Contains(errOut, tt.want) || b.calls != nil {
			t.Errorf("%s: %d %q %q %v", tt.args, code, out, errOut, b.calls)
		}
	}
}

func TestQuote(t *testing.T) {
	args := []string{"", "plain", "two words", "it's", `"double"`, "$HOME `id` $(id)", `back\slash`, "*", "a;b|c&d>e", "line\nbreak", "ñ", "-x", "!"}
	out, err := exec.Command("/bin/sh", "-c", "printf '%s\\0' "+quote(args)).Output()
	must(t, err)
	if got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00"); !slices.Equal(got, args) {
		t.Errorf("got %q", got)
	}
}

func TestSgRelaunch(t *testing.T) {
	p := place(t)
	closed(t, p)
	bin := t.TempDir()
	count := filepath.Join(bin, "count")
	script := "#!/bin/sh\necho \"$1 $2\" >> '" + count + "'\nexec /bin/sh -c \"$3\"\n"
	must(t, os.WriteFile(filepath.Join(bin, "sg"), []byte(script), 0o755))
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	args := []string{"cmd", `say it's "$HOME" and  $(id) \ ñ`}

	for _, tt := range []struct {
		name, helper, sg string
		relaunches       int
		code             int
	}{
		{"added after logging in", "print", "", 1, 7},
		{"it did not help", "useless", "", 1, 1},
		{"already relaunched", "print-not", "1", 0, 1},
		{"not in the group", "outsider", "", 0, 1},
		{"the group is active", "member", "", 0, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			os.Remove(count)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = append(os.Environ(), helperVar+"="+tt.helper, "MCSCTL_SG="+tt.sg)
			var stdout, stderr bytes.Buffer
			cmd.Stdout, cmd.Stderr = &stdout, &stderr
			cmd.Run()
			if code := cmd.ProcessState.ExitCode(); code != tt.code {
				t.Errorf("exit code %d, want %d: %s", code, tt.code, &stderr)
			}
			data, _ := os.ReadFile(count)
			if got, want := string(data), strings.Repeat("minecraft -c\n", tt.relaunches); got != want {
				t.Errorf("sg was called with %q, want %q", got, want)
			}
			if tt.code == 7 {
				var got []string
				if err := json.Unmarshal(stdout.Bytes(), &got); err != nil || !reflect.DeepEqual(got, args) {
					t.Errorf("arguments %q, want %q (%v)", got, args, err)
				}
			} else if !strings.Contains(stderr.String(), "usermod -aG minecraft $USER") {
				t.Errorf("stderr %q", &stderr)
			}
		})
	}
}

// installServer puts a server in place that instance.Check accepts.
func installServer(t *testing.T, dir string) {
	t.Helper()
	jar := func(name, body string) []byte {
		var b bytes.Buffer
		z := zip.NewWriter(&b)
		w, err := z.Create(name)
		must(t, err)
		io.WriteString(w, body)
		must(t, z.Close())
		return b.Bytes()
	}
	launcher := jar("install.properties", "fabric-loader-version=0.20.1\ngame-version=26.3\n")
	game := jar("version.json", `{"id": "26.3", "java_version": 25}`)
	s256, s1 := sha256.Sum256(launcher), sha1.Sum(game)
	m := instance.Manifest{
		Loader: "fabric", GameVersion: "26.3", LoaderVersion: "0.20.1", JavaMajor: 25,
		LauncherSHA256: hex.EncodeToString(s256[:]), GameJarSHA1: hex.EncodeToString(s1[:]),
	}
	must(t, os.MkdirAll(filepath.Dir(instance.GameJar(dir, m)), 0o755))
	must(t, os.WriteFile(filepath.Join(dir, "fabric-server-launch.jar"), launcher, 0o644))
	must(t, os.WriteFile(instance.GameJar(dir, m), game, 0o644))
	must(t, instance.WriteManifest(dir, m))
}

// TestSigterm does what systemd does: it signals the service and Minecraft at the
// same time.
func TestSigterm(t *testing.T) {
	testutil.NotAsRoot(t)
	for name, whole := range map[string]bool{"to both": true, "only to the service": false} {
		for _, sig := range []syscall.Signal{syscall.SIGTERM, syscall.SIGINT} {
			if whole && sig == syscall.SIGINT {
				continue // the fake server does not save with it
			}
			t.Run(sig.String()+" "+name, func(t *testing.T) {
				p := place(t)
				installServer(t, p.ServerDir)
				cmd := exec.Command(mcsctl, "serve")
				var stderr syncBuffer
				cmd.Stderr = &stderr
				cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
				must(t, cmd.Start())
				defer syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
				testutil.Guard(t, -cmd.Process.Pid, filepath.Dir(p.StateDir))
				exited := make(chan error, 1)
				go func() { exited <- cmd.Wait() }()

				c := api.Dial(p.Socket)
				var st api.Status
				for end := time.Now().Add(patience); st.Phase != "running"; time.Sleep(5 * time.Millisecond) {
					if st, _ = c.Status(t.Context()); time.Now().After(end) {
						t.Fatalf("never running: %+v\n%s", st, &stderr)
					}
				}
				if st.Version != "9.9" {
					t.Errorf("version %q", st.Version)
				}
				if code, out, errOut := call("cmd", "list"); code != 0 || !strings.Contains(out, "players online") {
					t.Errorf("%d %q %q", code, out, errOut)
				}
				target := cmd.Process.Pid
				if whole {
					target = -target
				}
				must(t, syscall.Kill(target, sig))
				select {
				case err := <-exited:
					if err != nil {
						t.Errorf("exit: %v\n%s", err, &stderr)
					}
				case <-time.After(patience):
					t.Cleanup(func() { t.Logf("serve stderr:\n%s", &stderr) })
					testutil.Stuck(t, "serve", cmd.Process.Pid)
				}
				if _, err := os.Stat(filepath.Join(p.ServerDir, "saved.txt")); err != nil {
					t.Error("Minecraft did not save")
				}
				if _, err := os.Stat(filepath.Join(p.ServerDir, "two-servers.txt")); err == nil {
					t.Error("there were two servers at once")
				}
				if err := syscall.Kill(-cmd.Process.Pid, 0); err == nil {
					t.Error("something is still running")
				}
				store, _, err := state.OpenWith(filepath.Join(p.StateDir, "state.json"), fsutil.WriteAtomic)
				must(t, err)
				if s := store.Get(); len(s.Crashes) != 0 || s.StoppedOnPurpose {
					t.Errorf("state %+v", s)
				}
			})
		}
	}
}

// make test-linux runs the tests with this ending as root.
func TestServeRefusesRoot_AsRoot(t *testing.T) {
	if os.Getuid() != 0 {
		t.Skip("only for root")
	}
	p := place(t)
	for _, args := range [][]string{{"serve"}, {"serve", "--check"}} {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		out, err := exec.CommandContext(ctx, mcsctl, args...).CombinedOutput()
		if err == nil || !strings.Contains(string(out), "does not run as root") {
			t.Errorf("%v: %v %s", args, err, out)
		}
	}
	if _, err := os.Stat(p.StateDir); err == nil {
		t.Error("it created the state folder")
	}
}

func TestServeCheck(t *testing.T) {
	p := place(t)
	testutil.NotAsRoot(t)
	if code, out, errOut := call("serve", "--check"); code != 0 || errOut != "" {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if _, err := os.Stat(p.StateDir); err == nil {
		t.Error("it created the state folder")
	}
	must(t, os.WriteFile(p.Config, []byte("[server]\nmemory = \"x\"\n"), 0o644))
	if code, _, errOut := call("serve", "--check"); code != 1 || !strings.Contains(errOut, "server.memory") {
		t.Errorf("%d %q", code, errOut)
	}
}

// startService runs the real program and waits until Minecraft runs.
func startService(t *testing.T, p paths.Paths) *exec.Cmd {
	t.Helper()
	cmd := exec.Command(mcsctl, "serve")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	must(t, cmd.Start())
	testutil.Guard(t, -cmd.Process.Pid, filepath.Dir(p.StateDir))
	t.Cleanup(func() { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) })
	waitPhase(t, p, "running")
	return cmd
}

func waitPhase(t *testing.T, p paths.Paths, phase string) {
	t.Helper()
	var st api.Status
	for end := time.Now().Add(patience); st.Phase != phase; time.Sleep(5 * time.Millisecond) {
		if st, _ = api.Dial(p.Socket).Status(t.Context()); time.Now().After(end) {
			t.Fatalf("never %s: %+v", phase, st)
		}
	}
}

func TestServiceKilledDuringRestart(t *testing.T) {
	testutil.NotAsRoot(t)
	p := place(t)
	installServer(t, p.ServerDir)
	t.Setenv("FAKE_MODE", "ignore-stop")
	t.Setenv("FAKE_ORPHAN_LIFE", "1s") // without its service, so that the next one does not wait 15 s
	first := startService(t, p)
	ended := make(chan error, 1)
	go func() { ended <- api.Dial(p.Socket).Restart(t.Context(), api.StopOptions{Now: true}) }()
	waitPhase(t, p, "stopping")
	must(t, first.Process.Kill())
	first.Wait()
	if err := <-ended; !errors.Is(err, api.ErrInterrupted) {
		t.Errorf("restart: %v", err)
	}
	// It holds a lock while it lives. Its PID is no use: where nobody collects
	// orphans, as in a container, it stays as a zombie.
	lock, err := os.Open(filepath.Join(p.ServerDir, "testserver.lock"))
	must(t, err)
	defer lock.Close()
	for end := time.Now().Add(patience); syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("Minecraft is still there")
		}
	}
	lock.Close()
	t.Setenv("FAKE_MODE", "")
	second := startService(t, p) // and it starts Minecraft
	must(t, second.Process.Signal(syscall.SIGTERM))
	must(t, second.Wait())
}

// The package installs the scripts of the shells, which ask mcsctl what comes next.
func TestShellCompletion(t *testing.T) {
	place(t)
	for shell, want := range map[string]string{"bash": "__start_mcsctl", "zsh": "#compdef mcsctl", "fish": "complete -c mcsctl"} {
		if code, out, _ := call("completion", shell); code != 0 || !strings.Contains(out, want) {
			t.Errorf("%s: %d\n%s", shell, code, out)
		}
	}
	code, out, _ := call("__complete", "")
	var names []string
	for line := range strings.Lines(out) {
		name, _, _ := strings.Cut(strings.TrimSpace(line), "\t")
		if name != "" && !strings.HasPrefix(name, ":") {
			names = append(names, name)
		}
	}
	for _, w := range []string{"setup", "start", "stop", "restart", "status", "logs", "config"} {
		if !slices.Contains(names, w) {
			t.Errorf("%d: no %s in %q", code, w, names)
		}
	}
	for _, w := range []string{"package-note", "completion"} {
		if slices.Contains(names, w) {
			t.Errorf("%s is offered: %q", w, names)
		}
	}
}

// What comes back is what Minecraft said right after the command, which may not all be
// its answer, and it says so.
func TestCmdSaysWhatTheLinesAre(t *testing.T) {
	b := &fakeBackend{lines: []string{"Added Ana to the whitelist"}}
	serve(t, place(t), b)
	for lang, want := range map[string][2]string{
		"en": {"Minecraft said right after the command:\nAdded Ana to the whitelist\n", "Minecraft said nothing right after the command.\n"},
		"es": {"Minecraft dijo justo después del comando:\nAdded Ana to the whitelist\n", "Minecraft no dijo nada justo después del comando.\n"},
	} {
		t.Setenv("LC_ALL", lang)
		b.lines = []string{"Added Ana to the whitelist"}
		if code, out, _ := call("cmd", "whitelist add Ana"); code != 0 || out != want[0] {
			t.Errorf("%s: %d %q", lang, code, out)
		}
		b.lines = nil
		if code, out, _ := call("cmd", "whitelist add Ana"); code != 0 || out != want[1] {
			t.Errorf("%s, nothing: %d %q", lang, code, out)
		}
	}
}
