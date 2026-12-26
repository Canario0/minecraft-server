// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

func request() api.SetupRequest {
	return api.SetupRequest{Loader: "fabric", Memory: "768M", AcceptEULA: true}
}

func TestSetup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	req := request()
	req.Admin = "Ana_1"
	got, err := r.setup(req)
	must(t, err)
	if want := "latest version fabric.step.launcher loader.step.game loader.step.verify loader.step.install memory start admin reply reply"; steps(got) != want {
		t.Errorf("steps %s\nwant  %s", steps(got), want)
	}
	var text []string
	for _, p := range got {
		text = append(text, i18n.New("en").M(p.Step))
	}
	for _, want := range []string{"Minecraft 26.3", "768M", "Added Ana_1 to the whitelist", "Made Ana_1 a server operator"} {
		if !strings.Contains(strings.Join(text, "\n"), want) {
			t.Errorf("the progress does not mention %q: %q", want, text)
		}
	}
	st := r.status()
	if st.Phase != "running" || !st.Configured || st.GameVersion != "26.3" || st.MaxHeapBytes != 768<<20 || len(st.Warnings) != 0 {
		t.Errorf("%+v", st)
	}
	if v, err := instance.Property(m.p.ServerDir, "white-list"); err != nil || v != "true" {
		t.Errorf("white-list %q, %v", v, err)
	}
	saved := m.state().Get()
	if saved.PendingAdmin != "" || len(saved.History) != 1 || saved.History[0].Action != "setup" || saved.History[0].User != me(t) {
		t.Errorf("%+v", saved)
	}
}

func TestSetupWritesConfig(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, memory, want string }{
		{"chosen", "768M", "768M"},
		{"default", "", defaultMemory()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			r := m.boot()
			req := request()
			req.Memory, req.Version = tt.memory, "26.2"
			_, err := r.setup(req)
			must(t, err)
			c, _, err := config.Load(m.p.Config)
			if err != nil || c.Server.Memory != tt.want {
				t.Errorf("memory %q, %v; want %q", c.Server.Memory, err, tt.want)
			}
			if v := r.status().GameVersion; v != "26.2" {
				t.Errorf("version %s", v)
			}
			// The service follows the file that it has just created.
			m.writeConfig("[server]\nmemory = \"1G\"\n")
			eventually(t, "the new settings", func() bool { return r.d.settings.current().Server.Memory == "1G" })
		})
	}
}

// A setup over a config.toml that exists writes what it chose there, and only that.
func TestSetupKeepsConfig(t *testing.T) {
	t.Parallel()
	const text = "# mine\n[server]\nmemory = \"1G\"\n"
	for _, tt := range []struct{ memory, want string }{
		{"768M", "# mine\n[server]\nmemory = \"768M\"\n"},
		{"", text},
	} {
		t.Run(tt.memory, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.writeConfig(text)
			r := m.boot()
			req := request()
			req.Memory = tt.memory
			got, err := r.setup(req)
			must(t, err)
			if data, _ := os.ReadFile(m.p.Config); string(data) != tt.want {
				t.Errorf("config: %s", data)
			}
			heap, _ := config.MemoryBytes(cmp.Or(tt.memory, "1G"))
			if slices.ContainsFunc(got, func(p api.Progress) bool { return p.Warning.Key != "" }) || r.status().MaxHeapBytes != heap {
				t.Errorf("%+v, %+v", got, r.status())
			}
		})
	}
}

func TestSetupAfterADeleteUsesTheMemory(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	const text = "# mine\n[server]\n# the most it may take\nmemory = \"1G\"\n"
	m.writeConfig(text)
	m.install()
	r := m.settled()
	_, err := r.deleteServer(api.DeleteRequest{Confirm: "confirm"})
	must(t, err)
	req := request()
	req.Memory = "896M"
	got, err := r.setup(req)
	must(t, err)
	if data, _ := os.ReadFile(m.p.Config); string(data) != strings.Replace(text, "1G", "896M", 1) {
		t.Errorf("config: %s", data)
	}
	if slices.ContainsFunc(got, func(p api.Progress) bool { return p.Warning.Key != "" }) || r.status().MaxHeapBytes != 896<<20 {
		t.Errorf("%+v, %+v", got, r.status())
	}
}

// What a setup chooses replaces what config.toml has, in the same write and without
// touching the rest of the file; what it does not choose stays.
func TestSetupChoosesInExistingConfig(t *testing.T) {
	t.Parallel()
	const text = "# mine\n[server]\nmemory = \"1G\"\n\n[backups]\nevery = \"12h\" # twice a day\nkeep = 7\n"
	keep := 5
	for _, tt := range []struct {
		name string
		req  func(*api.SetupRequest)
		want string
		heap uint64
	}{
		{"everything", func(r *api.SetupRequest) { r.BackupsEvery, r.BackupsKeep = "6h", &keep },
			"# mine\n[server]\nmemory = \"768M\"\n\n[backups]\nevery = \"6h\" # twice a day\nkeep = 5\n", 768 << 20},
		{"nothing", func(r *api.SetupRequest) { r.Memory = "" }, text, 1 << 30},
		{"same", func(r *api.SetupRequest) { r.Memory, r.BackupsEvery = "1G", "12h" }, text, 1 << 30},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.writeConfig(text)
			r := m.boot()
			req := request()
			tt.req(&req)
			got, err := r.setup(req)
			must(t, err)
			if data, _ := os.ReadFile(m.p.Config); string(data) != tt.want {
				t.Errorf("config: %s", data)
			}
			if slices.ContainsFunc(got, func(p api.Progress) bool { return p.Warning.Key != "" }) {
				t.Errorf("%+v", got)
			}
			eventually(t, "the settings", func() bool { return r.status().MaxHeapBytes == tt.heap })
		})
	}
}

// A config.toml that cannot be read stops a setup that chose something before it
// downloads or writes anything; one that chose nothing goes on and leaves the file.
func TestSetupRefusesABrokenConfig(t *testing.T) {
	t.Parallel()
	const text = "[server\nmemory = 1G\n"
	for _, memory := range []string{"768M", ""} {
		t.Run(cmp.Or(memory, "nothing"), func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.writeConfig(text)
			r := m.boot()
			req := request()
			req.Memory = memory
			_, err := r.setup(req)
			if memory == "" {
				must(t, err)
			} else {
				if msgs := api.Messages(err); len(msgs) != 2 || msgs[0].Key != "setup.config_unreadable" || msgs[0].Args[0] != m.p.Config {
					t.Errorf("got %v", msgs)
				}
				if files, _ := os.ReadDir(m.p.ServerDir); m.down.requests() != 0 || len(files) != 0 {
					t.Errorf("downloads %v, files %v", m.down.hits, files)
				}
			}
			if data, _ := os.ReadFile(m.p.Config); string(data) != text {
				t.Errorf("config: %s", data)
			}
		})
	}
}

// A config.toml that breaks after the setup began fails it at the end, with the server in
// place and its choices kept in the state, for finishSetup to write at the next start.
func TestSetupConfigBreaksDuringSetup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.writeConfig("[server]\nmemory = \"1G\"\n")
	game := zipOf(t, "version.json", `{"id": "26.3", "java_version": 25}`)
	m.down.jar = func(w http.ResponseWriter, _ *http.Request) {
		must(t, os.WriteFile(m.p.Config, []byte("[server\n"), 0o664))
		w.Write(game)
	}
	r := m.boot()
	_, err := r.setup(request())
	if msgs := api.Messages(err); len(msgs) != 2 || msgs[0].Key != "setup.config_failed" {
		t.Errorf("got %v", msgs)
	}
	if p := r.d.state.Get().PendingSetup; p == nil || p.Memory != "768M" || instance.Check(m.p.ServerDir) != nil {
		t.Errorf("pending %+v", p)
	}
}

// When only the sync of the folder fails, config.toml has the choices: the setup goes on.
func TestSetupConfigNotDurable(t *testing.T) {
	t.Parallel()
	for _, existing := range []bool{false, true} {
		t.Run(fmt.Sprint("existing=", existing), func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			if existing {
				m.writeConfig("[server]\nmemory = \"1G\"\n")
			}
			dir := filepath.Dir(m.p.Config)
			must(t, os.MkdirAll(dir, 0o755))
			r := m.boot()
			must(t, os.Chmod(dir, 0o300)) // written to, and not read: its sync fails
			t.Cleanup(func() { os.Chmod(dir, 0o755) })
			_, err := r.setup(request())
			must(t, err)
			must(t, os.Chmod(dir, 0o755))
			if c, _, err := config.Load(m.p.Config); err != nil || c.Server.Memory != "768M" {
				t.Errorf("%+v, %v", c.Server, err)
			}
			if st := r.status(); st.MaxHeapBytes != 768<<20 || st.Phase != "running" {
				t.Errorf("%+v", st)
			}
		})
	}
}

func TestSetupWritesBackupChoices(t *testing.T) {
	t.Parallel()
	five := 5
	for _, tt := range []struct {
		name   string
		every  string
		keep   *int
		wantEv time.Duration
		wantKp int
	}{
		{"chosen", "12h", &five, 12 * time.Hour, 5},
		{"off", "0s", nil, 0, config.Default().Backups.Keep},
		{"default", "", nil, config.Default().Backups.Every, config.Default().Backups.Keep},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			r := m.boot()
			req := request()
			req.BackupsEvery, req.BackupsKeep = tt.every, tt.keep
			_, err := r.setup(req)
			must(t, err)
			c, _, err := config.Load(m.p.Config)
			if err != nil || c.Backups.Every != tt.wantEv || c.Backups.Keep != tt.wantKp {
				t.Errorf("%v %d, %v", c.Backups.Every, c.Backups.Keep, err)
			}
		})
	}
}

func TestSetupRejectsBadBackups(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	n := func(v int) *int { return &v }
	for _, tt := range []struct {
		change func(*api.SetupRequest)
		keys   []string
	}{
		{func(r *api.SetupRequest) { r.BackupsEvery = "1ms" }, []string{"setup.backups_every"}},
		{func(r *api.SetupRequest) { r.BackupsEvery = "x" }, []string{"setup.backups_every"}},
		{func(r *api.SetupRequest) { r.BackupsKeep = n(0) }, []string{"setup.backups_keep"}},
		{func(r *api.SetupRequest) { r.BackupsKeep = n(101) }, []string{"setup.backups_keep"}},
		{func(r *api.SetupRequest) {
			r.AcceptEULA, r.Memory, r.BackupsEvery, r.BackupsKeep = false, "x", "x", n(0)
		},
			[]string{"setup.eula", "setup.memory", "setup.backups_every", "setup.backups_keep"}},
		{func(r *api.SetupRequest) { *r = api.SetupRequest{Recover: true, BackupsKeep: n(3)} }, []string{"setup.recover_only_memory"}},
	} {
		req := request()
		tt.change(&req)
		_, err := r.setup(req)
		wantKey(t, err, tt.keys...)
		var e *api.Error
		if !errors.As(err, &e) || e.Code != 400 {
			t.Errorf("%+v: %#v", req, err)
		}
	}
	if m.down.requests() != 0 {
		t.Errorf("downloads %v", m.down.hits)
	}
}

// As TestSetupCutAfterTheFiles: the service ended before it wrote the settings.
func TestSetupCutKeepsBackupChoices(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.placed("this-setup")
	keep := 9
	m.saveState(func(s *state.State) {
		stoppedNow(t)(s)
		s.PendingSetup = &state.Setup{Install: "this-setup", Memory: "3G", BackupsEvery: "6h", BackupsKeep: &keep}
	})
	m.boot()
	c, _, err := config.Load(m.p.Config)
	if err != nil || c.Server.Memory != "3G" || c.Backups.Every != 6*time.Hour || c.Backups.Keep != 9 {
		t.Errorf("%+v, %v", c.Backups, err)
	}
}

func TestSetupNeedsEULA(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	req := request()
	req.AcceptEULA = false
	_, err := r.setup(req)
	wantKey(t, err, "setup.eula")
	if m.down.requests() != 0 {
		t.Errorf("it downloaded %v", m.down.hits)
	}
	empty(t, m.p.ServerDir)
}

func TestSetupValidatesFirst(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	for _, tt := range []struct {
		change func(*api.SetupRequest)
		keys   []string
	}{
		{func(r *api.SetupRequest) { r.Loader = "forge" }, []string{"setup.loader"}},
		{func(r *api.SetupRequest) { r.Loader = "" }, []string{"setup.loader"}},
		{func(r *api.SetupRequest) { r.Version = "../26.3" }, []string{"loader.bad_version"}},
		{func(r *api.SetupRequest) { r.Memory = "lots" }, []string{"setup.memory"}},
		{func(r *api.SetupRequest) { r.Memory = "0G" }, []string{"setup.memory"}},
		// More than any machine has, which config set refuses too, before any download.
		{func(r *api.SetupRequest) { r.Memory = "1048576G" }, []string{"settings.too_much_memory"}},
		{func(r *api.SetupRequest) { *r = api.SetupRequest{Recover: true, Memory: "1048576G"} }, []string{"settings.too_much_memory"}},
		{func(r *api.SetupRequest) { r.Admin = "ab" }, []string{"setup.admin"}},
		{func(r *api.SetupRequest) { r.Admin = "Ana\nop Bob" }, []string{"setup.admin"}},
		{func(r *api.SetupRequest) { r.Admin = "Ana\n" }, []string{"setup.admin"}},
		{func(r *api.SetupRequest) { *r = api.SetupRequest{Loader: "x", Memory: "x", Admin: "x"} },
			[]string{"setup.eula", "setup.loader", "setup.memory", "setup.admin"}},
	} {
		req := request()
		tt.change(&req)
		_, err := r.setup(req)
		wantKey(t, err, tt.keys...)
		var e *api.Error
		if !errors.As(err, &e) || e.Code != 400 {
			t.Errorf("%+v: %#v", req, err)
		}
	}
	if m.down.requests() != 0 || len(r.status().History) != 0 {
		t.Errorf("downloads %v, history %v", m.down.hits, r.status().History)
	}
}

func TestSetupOverExistingServer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name   string
		change func(dir string) error
		key    string
	}{
		{"valid", func(string) error { return nil }, "setup.exists_unconfigured"},
		{"broken manifest", func(dir string) error { return os.WriteFile(filepath.Join(dir, "mcsctl.json"), []byte("{"), 0o644) }, "loader.not_empty"},
		{"another server", func(dir string) error { return os.Remove(filepath.Join(dir, "mcsctl.json")) }, "loader.not_empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.install()
			m.saveState(stoppedNow(t))
			must(t, tt.change(m.p.ServerDir))
			r := m.boot()
			before, hits := tree(t, m.p.ServerDir), m.down.requests()
			_, err := r.setup(request())
			wantKey(t, err, tt.key)
			if after := tree(t, m.p.ServerDir); !maps.Equal(before, after) {
				t.Error("something changed")
			}
			if m.down.requests() != hits {
				t.Errorf("it downloaded %v", m.down.hits[hits:])
			}
			if _, err := os.Stat(m.p.Config); err == nil {
				t.Error("it created the config")
			}
		})
	}
}

// block makes the download of the game wait. It returns channels to know that it
// has begun and to let it go on.
func (d *downloads) block(t *testing.T) (begun chan struct{}, resume func()) {
	begun, gate := make(chan struct{}), make(chan struct{})
	body := zipOf(t, "version.json", `{"id": "26.3", "java_version": 25}`)
	d.jar = func(w http.ResponseWriter, r *http.Request) {
		close(begun)
		select {
		case <-gate:
			w.Write(body)
		case <-r.Context().Done():
		}
	}
	return begun, func() { close(gate) }
}

func TestSetupGoesOnWithoutTheClient(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	begun, resume := m.down.block(t)
	r := m.boot()
	ctx, leave := context.WithCancel(t.Context())
	left := make(chan error, 1)
	go func() { left <- r.Setup(ctx, request(), func(api.Progress) {}) }()
	<-begun
	_, err := r.setup(request())
	wantKey(t, err, "daemon.busy_setup")
	wantKey(t, r.Stop(t.Context(), api.StopOptions{}), "daemon.busy_setup")
	wantKey(t, r.Start(t.Context()), "daemon.busy_setup")
	leave()
	if err := <-left; !errors.Is(err, context.Canceled) {
		t.Errorf("client: %v", err)
	}
	resume()
	r.until("running")
}

func TestShutdownCancelsSetup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	begun, _ := m.down.block(t)
	r := m.boot()
	ended := make(chan error, 1)
	go func() {
		req := request()
		req.Admin = "Ana"
		ended <- r.Setup(t.Context(), req, func(api.Progress) {})
	}()
	<-begun
	r.shutdown()
	wantKey(t, <-ended, "supervisor.shutting_down")
	empty(t, m.p.ServerDir)
	if p := m.state().Get().PendingAdmin; p != "" {
		t.Errorf("pending admin %q", p)
	}
}

func TestSetupCanBeRepeatedAfterAnError(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.down.jar = func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusBadGateway) }
	r := m.boot()
	req := request()
	req.Admin = "Ana"
	_, err := r.setup(req)
	wantKey(t, err, "fetch.http_status")
	if st := r.status(); st.Configured || st.Phase != "stopped" || m.state().Get().PendingAdmin != "" {
		t.Errorf("%+v", st)
	}
	if _, err := os.Stat(m.p.Config); err == nil {
		t.Error("it created the config")
	}
	m.down.jar = nil
	_, err = r.setup(req)
	must(t, err)
}

// installer wraps the real one to change what Install returns.
type installer struct {
	*downloads
	install func(loader.Release) error
}

func (i installer) Install(ctx context.Context, dir string, l loader.Loader, r loader.Release, on func(string)) (instance.Manifest, error) {
	m, err := i.downloads.Install(ctx, dir, l, r, on)
	if err == nil {
		err = i.install(r)
	}
	return m, err
}

func TestSetupContinuesIfTheServerIsComplete(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.loaders = installer{m.down, func(loader.Release) error {
		return errors.Join(i18n.NewError(nil, "loader.io", "x", "sync"), io.ErrShortWrite)
	}}
	got, err := m.boot().setup(request())
	must(t, err)
	var warnings []string
	for _, p := range got {
		if p.Warning.Key != "" {
			warnings = append(warnings, i18n.New("en").M(p.Warning))
		}
	}
	if !slices.Equal(warnings, []string{"cannot access x: sync", "short write"}) {
		t.Errorf("warnings %q", warnings)
	}
}

// slowPanic takes its time to be written.
type slowPanic string

func (p slowPanic) String() string { time.Sleep(100 * time.Millisecond); return string(p) }

// The answer says that the log has the details, so they are there before it.
func TestPanicInSetup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.loaders = installer{m.down, func(loader.Release) error { panic(slowPanic("boom")) }}
	r := m.boot()
	_, err := r.setup(request())
	wantKey(t, err, "api.internal")
	if !strings.Contains(m.logged(), "boom") {
		t.Error("the panic is not in the log")
	}
	must(t, r.Start(t.Context())) // the slot is free
}

// In series: the mode is in the environment, because the setup needs an empty folder.
func TestSetupWithAFailedStart(t *testing.T) {
	m := newMachine(t)
	t.Setenv("FAKE_MODE", "port-in-use")
	r := m.boot()
	req := request()
	req.Admin = "Ana"
	_, err := r.setup(req)
	wantKey(t, err, "supervisor.port_in_use")
	if p := m.state().Get().PendingAdmin; p != "Ana" {
		t.Errorf("pending admin %q", p)
	}
	t.Setenv("FAKE_MODE", "")
	must(t, r.Start(t.Context()))
	m.waitAdmin("Ana")
}

func (m *machine) waitAdmin(name string) {
	m.t.Helper()
	eventually(m.t, "the administrator", func() bool { return m.state().Get().PendingAdmin == "" })
	for _, want := range []string{"Added " + name + " to the whitelist", "Made " + name + " a server operator"} {
		if !strings.Contains(m.logged(), want) {
			m.t.Errorf("the log does not mention %q:\n%s", want, m.logged())
		}
	}
}

func TestPendingAdminAfterRestart(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(func(s *state.State) { s.PendingAdmin = "Ana" })
	m.boot()
	m.waitAdmin("Ana")
}

// The setup was cut before its server was there, and another one was put in its place.
func TestPendingAdminOfAnotherServerIsForgotten(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(func(s *state.State) {
		s.PendingAdmin, s.PendingSetup = "Ana", &state.Setup{Install: "another"}
	})
	m.boot()
	eventually(t, "both forgotten", func() bool {
		s := m.state().Get()
		return s.PendingAdmin == "" && s.PendingSetup == nil
	})
	if strings.Contains(m.logged(), "a server operator") {
		t.Errorf("it is an operator of this one:\n%s", m.logged())
	}
}

// In series: the mode is in the environment. The administrator waits for the first start of the
// server of its setup, also in another service, and is not one of a server placed after it.
func TestPendingAdminIsOfItsServer(t *testing.T) {
	for _, other := range []bool{false, true} {
		m := newMachine(t)
		t.Setenv("FAKE_MODE", "port-in-use")
		r := m.boot()
		req := request()
		req.Admin = "Ana"
		_, err := r.setup(req)
		wantKey(t, err, "supervisor.port_in_use")
		r.shutdown()
		if other {
			placed, err := instance.ReadManifest(m.p.ServerDir)
			must(t, err)
			placed.Install = "another"
			must(t, instance.WriteManifest(m.p.ServerDir, placed))
		}
		t.Setenv("FAKE_MODE", "")
		m.boot().until("running")
		if !other {
			m.waitAdmin("Ana")
			continue
		}
		eventually(t, "it is forgotten", func() bool { return m.state().Get().PendingAdmin == "" })
		if strings.Contains(m.logged(), "a server operator") {
			t.Errorf("it is an operator of this one:\n%s", m.logged())
		}
	}
}

// The backup of a server has its own administrators.
func TestPendingAdminIsForgottenByARestore(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.stoppedServer()
	id := r.made(api.BackupRequest{})
	must(t, r.d.state.Update(func(s *state.State) { s.PendingAdmin, s.PendingAdminOf = "Ana", "another" }))
	r.d.watchAdmin()
	_, err := r.restore(api.RestoreRequest{Backup: id, NoBackup: true})
	must(t, err)
	eventually(t, "it is forgotten", func() bool { return r.d.state.Get().PendingAdmin == "" })
	if strings.Contains(m.logged(), "a server operator") {
		t.Errorf("it is an operator of this one:\n%s", m.logged())
	}
}

func TestSetupWithUnwritableConfig(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	// A file where the folder should be fails for root too.
	must(t, os.WriteFile(filepath.Dir(m.p.Config), nil, 0o644))
	r := m.boot()
	req := request()
	req.Memory = "" // with a choice it is refused before it begins, as with a broken file
	_, err := r.setup(req)
	if msgs := api.Messages(err); len(msgs) != 2 || msgs[0].Key != "setup.config_failed" {
		t.Errorf("got %v", msgs)
	}
	if st := r.status(); !st.Configured || st.Phase != "stopped" {
		t.Errorf("%+v", st)
	}
	must(t, r.Start(t.Context()))
}

// In series: the mode is in the environment, because the setup needs an empty folder.
func TestStopDuringSetupStart(t *testing.T) {
	m := newMachine(t)
	t.Setenv("FAKE_MODE", "crash-early")
	r := m.boot()
	ended := make(chan error, 1)
	go func() { ended <- r.Setup(t.Context(), request(), func(api.Progress) {}) }()
	eventually(t, "the crash", func() bool { return r.status().Reason.Key == "supervisor.crashed_starting" })
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	wantKey(t, <-ended, "daemon.replaced")
}

func TestSetupNeedsJava(t *testing.T) {
	t.Parallel()
	for _, exists := range []bool{false, true} {
		m := newMachine(t)
		m.down.java = 999 // no machine has it
		if exists {
			must(t, os.Mkdir(m.p.ServerDir, 0o755))
		}
		r := m.boot()
		before := tree(t, filepath.Dir(m.p.ServerDir))
		req := request()
		req.Admin = "Ana"
		_, err := r.setup(req)
		wantKey(t, err, "supervisor.java_missing")
		if err == nil || !strings.Contains(err.Error(), "999") {
			t.Errorf("got %v", err)
		}
		for _, path := range m.down.hits {
			if strings.HasPrefix(path, "/jar/") || strings.HasSuffix(path, "/server/jar") {
				t.Errorf("it downloaded %s", path)
			}
		}
		after := tree(t, filepath.Dir(m.p.ServerDir))
		for path := range after {
			if strings.HasPrefix(path, m.p.ServerDir) && after[path] != before[path] || path == m.p.Config {
				t.Errorf("it touched %s", path)
			}
		}
		if p := m.state().Get().PendingAdmin; p != "" {
			t.Errorf("pending admin %q", p)
		}
		m.down.java = 25
		_, err = r.setup(req)
		must(t, err)
	}
}

func TestSetupAfterAKilledBaseline(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	must(t, os.Mkdir(m.p.ServerDir, 0o755))
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, ".server.properties.mcsctl-1"), []byte("white-li"), 0o600))
	_, err := m.boot().setup(request())
	must(t, err)
	if v, err := instance.Property(m.p.ServerDir, "enforce-whitelist"); err != nil || v != "true" {
		t.Errorf("enforce-whitelist %q, %v", v, err)
	}
	if _, err := os.Stat(filepath.Join(m.p.ServerDir, ".server.properties.mcsctl-1")); err == nil {
		t.Error("the leftover is still there")
	}
}

func TestSetupKeepsTheMemoryIfTheBaselineFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	path := filepath.Join(m.p.ServerDir, "server.properties")
	m.o.loaders = installer{m.down, func(loader.Release) error { return os.Symlink("nowhere/at/all", path) }}
	r := m.boot()
	_, err := r.setup(request())
	wantKey(t, err, "instance.cannot_write")
	must(t, os.Remove(path))
	must(t, r.Start(t.Context()))
	if got := r.status().MaxHeapBytes; got != 768<<20 {
		t.Errorf("heap %d", got)
	}
}

// What a setup would find, in the status and in the options.
func TestSetupState(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		prepare func(m *machine)
		want    string
		found   *api.Found
	}{
		{"no folder", func(*machine) {}, api.SetupNew, nil},
		{"empty folder", func(m *machine) { must(t, os.Mkdir(m.p.ServerDir, 0o755)) }, api.SetupNew, nil},
		{"what a killed setup leaves", func(m *machine) { must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, ".mcsctl"), 0o755)) }, api.SetupNew, nil},
		{"a server without its settings", func(m *machine) {
			m.install()
			m.addProperty("level-name=mundo")
			m.saveState(stoppedNow(t))
		}, api.SetupRecover, &api.Found{Loader: "fabric", GameVersion: "26.3", World: "mundo"}},
		{"any file", func(m *machine) {
			must(t, os.Mkdir(m.p.ServerDir, 0o755))
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "notes.txt"), nil, 0o644))
		}, api.SetupForeign, nil},
		{"a broken manifest", func(m *machine) {
			must(t, os.Mkdir(m.p.ServerDir, 0o755))
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mcsctl.json"), []byte("{"), 0o644))
		}, api.SetupForeign, nil},
		// Our server with a problem, which the status explains: never somebody else's.
		{"a server with its settings and a broken manifest", func(m *machine) {
			m.install()
			m.writeConfig("[server]\nmemory = \"1G\"\n")
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mcsctl.json"), []byte("{"), 0o644))
		}, "", nil},
		{"an empty lost+found", func(m *machine) { must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "lost+found"), 0o700)) }, api.SetupNew, nil},
		{"an interrupted setup", func(m *machine) { m.interrupted() }, api.SetupInterrupted, nil},
		{"an interrupted setup with half a manifest", func(m *machine) {
			m.interrupted()
			staged, err := os.ReadFile(filepath.Join(m.p.ServerDir, ".mcsctl", "stage", "mcsctl.json"))
			must(t, err)
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mcsctl.json"), staged[:10], 0o644))
		}, api.SetupInterrupted, nil},
		{"an interrupted setup and something else", func(m *machine) {
			m.interrupted()
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "notes.txt"), nil, 0o644))
		}, api.SetupForeign, nil},
		{"many files", func(m *machine) {
			for i := range 9 {
				must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, fmt.Sprintf("f%d", 9-i)), 0o755))
			}
			must(t, os.Mkdir(filepath.Join(m.p.ServerDir, ".mcsctl"), 0o755))
		}, api.SetupForeign, nil},
		{"a server with its settings", func(m *machine) {
			m.install()
			m.writeConfig("[server]\nmemory = \"1G\"\n")
			m.saveState(stoppedNow(t))
		}, "", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			tt.prepare(m)
			r := m.boot()
			st := r.status()
			if st.Setup != tt.want {
				t.Errorf("status %q, want %q", st.Setup, tt.want)
			}
			if strings.Contains(tt.name, "broken") && st.Reason.Key != "instance.unreadable" {
				t.Errorf("reason %+v", st.Reason)
			}
			if strings.Contains(tt.name, "interrupted") && (st.Reason.Key != "" || st.Configured) {
				t.Errorf("reason %+v, configured %v", st.Reason, st.Configured)
			}
			o, err := r.SetupOptions(t.Context(), "fabric", false)
			must(t, err)
			if want := []string{"f1", "f2", "f3", "f4", "f5", "f6"}; tt.name == "many files" && (!slices.Equal(o.Entries, want) || o.EntryCount != 9) {
				t.Errorf("entries %q, %d", o.Entries, o.EntryCount)
			}
			if tt.name == "any file" && (!slices.Equal(o.Entries, []string{"notes.txt"}) || o.EntryCount != 1) {
				t.Errorf("entries %q, %d", o.Entries, o.EntryCount)
			}
			if tt.want != api.SetupForeign && (o.Entries != nil || o.EntryCount != 0) {
				t.Errorf("entries %q, %d", o.Entries, o.EntryCount)
			}
			if o.State != tt.want || o.Dir != m.p.ServerDir || (o.Found == nil) != (tt.found == nil) || o.Found != nil && *o.Found != *tt.found {
				t.Errorf("options %+v, found %+v", o, o.Found)
			}
		})
	}
}

// interrupted leaves what a setup leaves when the power goes while it moves the files
// in: the launcher and the EULA are in place, and the rest still in the stage.
func (m *machine) interrupted() {
	m.t.Helper()
	l, err := m.down.Get("fabric")
	must(m.t, err)
	r, err := l.Resolve(m.t.Context(), "26.3", loader.Stable)
	must(m.t, err)
	_, err = m.down.Install(m.t.Context(), m.p.ServerDir, l, r, nil)
	must(m.t, err)
	stage := filepath.Join(m.p.ServerDir, ".mcsctl", "stage")
	must(m.t, os.MkdirAll(filepath.Join(stage, ".fabric", "server"), 0o755))
	for _, name := range []string{"mcsctl.json", filepath.Join(".fabric", "server", "26.3-server.jar")} {
		must(m.t, os.Rename(filepath.Join(m.p.ServerDir, name), filepath.Join(stage, name)))
	}
}

// An interrupted setup is said as such, and a new one removes what it left, and
// only that, before it begins. It is never a server to keep.
func TestSetupAfterAnInterruptedOne(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.interrupted()
	lost := filepath.Join(m.p.ServerDir, "lost+found")
	must(t, os.Mkdir(lost, 0o700))
	r := m.boot()
	_, err := r.setup(api.SetupRequest{Recover: true})
	wantKey(t, err, "setup.recover_interrupted")
	if _, err := os.Stat(m.p.Config); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the config: %v", err)
	}
	got, err := r.setup(request())
	must(t, err)
	if !strings.Contains(steps(got), "loader.step.cleared") {
		t.Errorf("steps %s", steps(got))
	}
	if st := r.status(); st.Setup != "" || !st.Configured || st.Phase != "running" {
		t.Errorf("%+v", st)
	}
	if info, err := os.Stat(lost); err != nil || !info.IsDir() {
		t.Errorf("lost+found: %v", err)
	}
}

// A setup on a disk of its own leaves its lost+found where it is.
func TestSetupBesideLostAndFound(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	lost := filepath.Join(m.p.ServerDir, "lost+found")
	must(t, os.MkdirAll(lost, 0o700))
	_, err := m.boot().setup(request())
	must(t, err)
	if info, err := os.Stat(lost); err != nil || !info.IsDir() {
		t.Errorf("lost+found: %v, %v", info, err)
	}
}

// While a setup places its files, the status says what it found when it began, with
// the setup in progress: never "foreign" or "recover" for the files of that setup.
func TestSetupStateDuringSetup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	var r *running
	var seen []string
	m.o.loaders = installer{m.down, func(loader.Release) error {
		look := func(when string) {
			st := r.status()
			if st.Operation == nil || st.Operation.Name != "setup" {
				t.Errorf("%s: operation %+v", when, st.Operation)
			}
			seen = append(seen, when+" "+st.Setup)
		}
		look("placed") // the manifest is there, and there are no settings yet
		manifest := filepath.Join(m.p.ServerDir, "mcsctl.json")
		hidden := filepath.Join(filepath.Dir(m.p.ServerDir), "manifest")
		must(t, os.Rename(manifest, hidden)) // as while the files are moved in, before the manifest
		look("placing")
		must(t, os.Rename(hidden, manifest))
		return nil
	}}
	r = m.boot()
	_, err := r.setup(request())
	must(t, err)
	if want := []string{"placed new", "placing new"}; !slices.Equal(seen, want) {
		t.Errorf("seen %q, want %q", seen, want)
	}
	if st := r.status(); st.Setup != "" || st.Operation != nil {
		t.Errorf("after: %+v", st)
	}
}

// The owner wants a server whose settings are lost to go on working.
func TestServerWithoutSettingsStarts(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	r := m.boot()
	if st := r.until("running"); st.Setup != api.SetupRecover || !st.Configured {
		t.Errorf("%+v", st)
	}
}

func (m *machine) addProperty(line string) {
	m.t.Helper()
	f, err := os.OpenFile(filepath.Join(m.p.ServerDir, "server.properties"), os.O_APPEND|os.O_WRONLY, 0)
	must(m.t, err)
	defer f.Close()
	_, err = fmt.Fprintln(f, line)
	must(m.t, err)
}

func TestSetupOptions(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	o, err := r.SetupOptions(t.Context(), "fabric", false)
	must(t, err)
	total, _ := totalMemory()
	if !slices.Equal(o.Loaders, []string{"fabric", "paper", "vanilla"}) || o.Loader != "fabric" || !slices.Equal(o.Versions, []string{"26.3", "26.2"}) ||
		o.VersionsError != nil || o.MemoryDefault != defaultMemory() || o.MemoryTotal != total || o.MemoryTotal == 0 || o.State != api.SetupNew {
		t.Errorf("%+v", o)
	}
	if empty, err := r.SetupOptions(t.Context(), "", false); err != nil || empty.Loader != "fabric" || !slices.Equal(empty.Versions, o.Versions) {
		t.Errorf("without a loader: %+v, %v", empty, err)
	}
	for _, name := range []string{"forge", "Fabric", "../fabric"} {
		_, err = r.SetupOptions(t.Context(), name, false)
		var e *api.Error
		if !errors.As(err, &e) || e.Code != http.StatusBadRequest || e.Msgs[0].Key != "setup.loader" ||
			!strings.Contains(api.Text(i18n.New("en"), err), "fabric, paper, vanilla") {
			t.Errorf("%s: %#v", name, err)
		}
	}

	// At most ten, the newest.
	m = newMachine(t)
	var list []string
	for i := 30; i > 18; i-- {
		list = append(list, fmt.Sprintf(`{"version": "26.%d", "stable": true}`, i))
	}
	m.down.games = "[" + strings.Join(list, ", ") + "]"
	running := m.boot()
	o, err = running.SetupOptions(t.Context(), "fabric", false)
	if err != nil || len(o.Versions) != api.MaxVersions || o.Versions[0] != "26.30" || o.Versions[9] != "26.21" {
		t.Errorf("%v, %v", o.Versions, err)
	}
	if !o.MoreVersions {
		t.Error("the older ones are not said to be there")
	}
	// All of them, from the same list: the loader is not asked again.
	hits := m.down.requests()
	all, err := running.SetupVersions(t.Context(), "fabric", false)
	if err != nil || all.Loader != "fabric" || len(all.Versions) != 12 || all.Versions[11] != "26.19" {
		t.Errorf("%+v, %v", all, err)
	}
	if m.down.requests() != hits {
		t.Errorf("%d more requests", m.down.requests()-hits)
	}
	if _, err := running.SetupVersions(t.Context(), "forge", false); err == nil {
		t.Error("forge has versions")
	}
	empty(t, m.p.ServerDir)
}

// The lists are kept for a while: the onboarding asks for them on every screen,
// and Paper's take one request for each game version.
func TestSetupOptionsAreKept(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	now := time.Now()
	var clock sync.Mutex
	m.o.now = func() time.Time { clock.Lock(); defer clock.Unlock(); return now }
	r := m.boot()
	ask := func(unstable bool) []string {
		o, err := r.SetupOptions(t.Context(), "fabric", unstable)
		must(t, err)
		return o.Versions
	}
	first := ask(false)
	hits := m.down.requests()
	if again := ask(false); !slices.Equal(again, first) || m.down.requests() != hits {
		t.Errorf("asked again: %v, %d requests", again, m.down.requests()-hits)
	}
	ask(true) // another list
	if m.down.requests() == hits {
		t.Error("the test versions were not asked for")
	}
	hits = m.down.requests()
	clock.Lock()
	now = now.Add(versionsKept + time.Second)
	clock.Unlock()
	ask(false)
	if m.down.requests() == hits {
		t.Error("a list that is old was kept")
	}
}

// Review Focus 1: without the service of versions, the options say what failed
// and can be asked again; nothing is written.
func TestSetupOptionsOffline(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.down.broken.Store(true)
	r := m.boot()
	o, err := r.SetupOptions(t.Context(), "fabric", false)
	must(t, err)
	var keys []string
	for _, msg := range o.VersionsError {
		keys = append(keys, msg.Key)
	}
	if len(o.Versions) != 0 || !slices.Equal(keys, []string{"setup.versions_failed", "fetch.http_status"}) || o.MemoryDefault == "" {
		t.Fatalf("%+v", o)
	}
	text := i18n.New("en").M(o.VersionsError[0])
	if !strings.Contains(text, "Fabric") || !strings.Contains(text, "again") {
		t.Errorf("%q", text)
	}
	if text := i18n.New("en").M(o.VersionsError[1]); !strings.Contains(text, "503") {
		t.Errorf("%q", text)
	}
	empty(t, m.p.ServerDir)
	if _, err := os.Stat(m.p.Config); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the config: %v", err)
	}
	// A failure is not kept.
	m.down.broken.Store(false)
	if o, err := r.SetupOptions(t.Context(), "fabric", false); err != nil || !slices.Equal(o.Versions, []string{"26.3", "26.2"}) || o.VersionsError != nil {
		t.Errorf("again: %+v, %v", o, err)
	}
}

// Test versions only with the opt-in, for each loader.
func TestSetupOptionsUnstable(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	for _, tt := range []struct {
		loader           string
		stable, unstable []string
	}{
		{"fabric", []string{"26.3", "26.2"}, []string{"26.4-rc-1", "26.3", "26.2"}},
		{"vanilla", []string{"26.3", "26.2"}, []string{"26.4-snapshot-1", "26.3", "26.2"}},
	} {
		o, err := r.SetupOptions(t.Context(), tt.loader, false)
		if err != nil || !slices.Equal(o.Versions, tt.stable) {
			t.Errorf("%s: %v, %v", tt.loader, o.Versions, err)
		}
		o, err = r.SetupOptions(t.Context(), tt.loader, true)
		if err != nil || !slices.Equal(o.Versions, tt.unstable) {
			t.Errorf("%s with test versions: %v, %v", tt.loader, o.Versions, err)
		}
	}
	// And a setup of one needs it too.
	req := request()
	req.Version = "26.4-rc-1"
	_, err := r.setup(req)
	wantKey(t, err, "loader.unstable")
	empty(t, m.p.ServerDir)
	_, err = r.SetupPlan(t.Context(), "fabric", "26.4-rc-1", false)
	wantKey(t, err, "loader.unstable")
}

// onlyJava25 is a machine with Java 25 and no other.
func onlyJava25(major int) (string, error) {
	if major > 25 {
		return "", &supervisor.MissingJavaError{Major: major}
	}
	return "/usr/lib/jvm/java-25/bin/java", nil
}

func TestSetupPlanJava(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.findJava = onlyJava25
	m.down.java = 29
	r := m.boot()
	p, err := r.SetupPlan(t.Context(), "fabric", "26.3", false)
	must(t, err)
	want := api.SetupPlan{Loader: "fabric", Version: "26.3", Build: "0.20.1", JavaMajor: 29, JavaHint: "sudo apt install openjdk-29-jre-headless"}
	if p != want {
		t.Errorf("got %+v\nwant %+v", p, want)
	}
	// The newest, without a version.
	if p, err := r.SetupPlan(t.Context(), "fabric", "", false); err != nil || p.Version != "26.3" {
		t.Errorf("%+v, %v", p, err)
	}
	req := request()
	req.Version = "26.3"
	_, err = r.setup(req)
	wantKey(t, err, "supervisor.java_missing")
	for _, path := range m.down.hits {
		if strings.HasPrefix(path, "/jar/") || strings.HasSuffix(path, "/server/jar") {
			t.Errorf("it downloaded %s", path)
		}
	}
	empty(t, m.p.ServerDir)

	m.down.java = 25
	if p, err := r.SetupPlan(t.Context(), "fabric", "26.3", false); err != nil || !p.JavaFound || p.JavaHint != "" || p.JavaMajor != 25 {
		t.Errorf("%+v, %v", p, err)
	}
	for _, tt := range []struct{ loader, version, key string }{
		{"forge", "26.3", "setup.loader"},
		{"fabric", "../26.3", "loader.bad_version"},
	} {
		_, err := r.SetupPlan(t.Context(), tt.loader, tt.version, false)
		var e *api.Error
		if !errors.As(err, &e) || e.Code != http.StatusBadRequest || e.Msgs[0].Key != tt.key {
			t.Errorf("%s %s: %#v", tt.loader, tt.version, err)
		}
	}
}

func TestSetupOpen(t *testing.T) {
	t.Parallel()
	for _, open := range []bool{true, false} {
		t.Run(fmt.Sprint(open), func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			req := request()
			req.Open = open
			_, err := m.boot().setup(req)
			must(t, err)
			for _, key := range []string{"white-list", "enforce-whitelist"} {
				if v, err := instance.Property(m.p.ServerDir, key); err != nil || v != fmt.Sprint(!open) {
					t.Errorf("%s=%q, %v", key, v, err)
				}
			}
		})
	}
}

// Hardcore is in server.properties before Minecraft creates the world, and nothing is
// written for it before the setup is accepted.
func TestSetupHardcore(t *testing.T) {
	t.Parallel()
	for _, hardcore := range []bool{true, false} {
		t.Run(fmt.Sprint(hardcore), func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			r := m.boot()
			req := request()
			req.Hardcore, req.AcceptEULA = hardcore, false
			_, err := r.setup(req)
			wantKey(t, err, "setup.eula")
			empty(t, m.p.ServerDir)
			if m.down.requests() != 0 {
				t.Errorf("before accepting: %d requests", m.down.requests())
			}
			req.AcceptEULA = true
			_, err = r.setup(req)
			must(t, err)
			want := ""
			if hardcore {
				want = "true"
			}
			if v, err := instance.Property(m.p.ServerDir, "hardcore"); err != nil || v != want {
				t.Errorf("hardcore=%q, %v", v, err)
			}
			if v, err := instance.Property(m.p.ServerDir, "white-list"); err != nil || v != "true" {
				t.Errorf("white-list=%q, %v", v, err)
			}
		})
	}
}

func TestSetupRecover(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	before, hits := tree(t, m.p.ServerDir), m.down.requests()
	var got []api.Progress
	err := r.Setup(t.Context(), api.SetupRequest{Recover: true, Memory: "768M"}, func(p api.Progress) { got = append(got, p) })
	must(t, err)
	if want := "recovered memory"; steps(got) != want {
		t.Errorf("steps %s, want %s", steps(got), want)
	}
	c, _, err := config.Load(m.p.Config)
	if err != nil || c.Server.Memory != "768M" {
		t.Errorf("memory %q, %v", c.Server.Memory, err)
	}
	if after := tree(t, m.p.ServerDir); !maps.Equal(before, after) {
		t.Error("the server changed")
	}
	if n := m.down.requests() - hits; n != 0 {
		t.Errorf("%d requests", n)
	}
	if v, err := instance.ReadManifest(m.p.ServerDir); err != nil || v.GameVersion != "26.3" {
		t.Errorf("%+v, %v", v, err)
	}
	st := r.status()
	if st.Setup != "" || st.MaxHeapBytes != 768<<20 || len(st.History) != 1 || st.History[0].Action != "setup" || st.History[0].Detail != "recover" {
		t.Errorf("%+v", st)
	}
	// Now there is nothing to keep.
	_, err = r.setup(api.SetupRequest{Recover: true})
	wantKey(t, err, "setup.recover_configured")
	must(t, r.Start(t.Context()))
}

func TestSetupRecoverOnlyWhereThereIsAServer(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		prepare func(m *machine)
		key     string
	}{
		{"new", func(*machine) {}, "setup.recover_new"},
		{"foreign", func(m *machine) {
			must(t, os.Mkdir(m.p.ServerDir, 0o755))
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "notes.txt"), nil, 0o644))
		}, "setup.recover_foreign"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			tt.prepare(m)
			r := m.boot()
			_, err := r.setup(api.SetupRequest{Recover: true})
			wantKey(t, err, tt.key)
			var e *api.Error
			if !errors.As(err, &e) || e.Code != http.StatusConflict {
				t.Errorf("%#v", err)
			}
			if _, err := os.Stat(m.p.Config); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the config: %v", err)
			}
			if m.down.requests() != 0 || len(r.status().History) != 0 {
				t.Errorf("%v %v", m.down.hits, r.status().History)
			}
		})
	}
	// It takes nothing but the memory.
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	for _, req := range []api.SetupRequest{
		{Recover: true, Loader: "fabric"}, {Recover: true, Version: "26.2"}, {Recover: true, Admin: "Ana"},
		{Recover: true, Open: true}, {Recover: true, Unstable: true}, {Recover: true, Hardcore: true},
	} {
		_, err := r.setup(req)
		wantKey(t, err, "setup.recover_only_memory")
	}
	_, err := r.setup(api.SetupRequest{Recover: true, Memory: "lots"})
	wantKey(t, err, "setup.memory")
	if _, err := os.Stat(m.p.Config); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the config: %v", err)
	}
}

// "setup" over a folder with a server changes nothing.
func TestSetupNeverOverAnother(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name    string
		prepare func(m *machine)
		key     string
	}{
		{"foreign", func(m *machine) {
			must(t, os.Mkdir(m.p.ServerDir, 0o755))
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "server.jar"), []byte("someone's"), 0o644))
		}, "loader.not_empty"},
		{"recover", func(m *machine) { m.install(); m.saveState(stoppedNow(t)) }, "setup.exists_unconfigured"},
		{"configured", func(m *machine) {
			m.install()
			m.writeConfig("[server]\nmemory = \"1G\"\n")
			m.saveState(stoppedNow(t))
		}, "setup.exists"},
		{"configured, with a broken manifest", func(m *machine) {
			m.install()
			m.writeConfig("[server]\nmemory = \"1G\"\n")
			must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mcsctl.json"), []byte("{"), 0o644))
		}, "setup.exists_broken"},
		{"a lost+found with something", func(m *machine) {
			must(t, os.MkdirAll(filepath.Join(m.p.ServerDir, "lost+found", "#12"), 0o755))
		}, "loader.not_empty"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			tt.prepare(m)
			r := m.boot()
			before, hits := tree(t, m.p.ServerDir), m.down.requests()
			config, _ := os.ReadFile(m.p.Config)
			for _, version := range []string{"", "26.2"} {
				req := request()
				req.Version = version
				_, err := r.setup(req)
				wantKey(t, err, tt.key)
				if code := statusOf(err); code != http.StatusConflict {
					t.Errorf("status %d, %v", code, err)
				}
				if tt.name == "recover" && !strings.Contains(err.Error(), "mcsctl setup --recover") {
					t.Errorf("%v", err)
				}
			}
			if after := tree(t, m.p.ServerDir); !maps.Equal(before, after) {
				t.Error("something changed")
			}
			if now, _ := os.ReadFile(m.p.Config); string(now) != string(config) {
				t.Error("the config changed")
			}
			if n := m.down.requests() - hits; n != 0 {
				t.Errorf("%d requests: %v", n, m.down.hits[hits:])
			}
		})
	}
}

// statusOf is the HTTP status of an error of the client.
func statusOf(err error) int {
	var e *api.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

func TestControlWithoutServer(t *testing.T) {
	t.Parallel()
	r := newMachine(t).boot()
	for name, do := range map[string]func(context.Context) error{
		"start": r.Start, "restart": usual(r.Restart),
		"cmd": func(ctx context.Context) error { _, err := r.Command(ctx, "list"); return err },
	} {
		err := do(t.Context())
		wantKey(t, err, "daemon.not_configured")
		if !strings.Contains(api.Text(i18n.New("en"), err), "mcsctl setup") || !strings.Contains(api.Text(i18n.New("es"), err), "mcsctl setup") {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A manifest that breaks after Minecraft crashed is seen too: the crash keeps the
// reason, and the manifest is a warning.
func TestBrokenManifestBesideACrash(t *testing.T) {
	t.Parallel()
	m, r, started := waiting(t)
	m.writeConfig("[server]\nmemory = \"1G\"\n")
	must(t, os.WriteFile(filepath.Join(m.p.ServerDir, "mcsctl.json"), []byte("{"), 0o644))
	st := r.status()
	if st.Reason.Key != "supervisor.crashed_starting" || !slices.ContainsFunc(st.Warnings, func(w i18n.Message) bool { return w.Key == "instance.unreadable" }) {
		t.Errorf("reason %+v, warnings %+v", st.Reason, st.Warnings)
	}
	must(t, r.Stop(t.Context(), api.StopOptions{}))
	<-started
}

// A setup keeps what was chosen until it is written. If the service ends at any moment
// after the files of the server are in place, it writes the rest when it begins again:
// never a server with the settings that nobody chose.
func TestSetupCutAfterTheFiles(t *testing.T) {
	t.Parallel()
	chosen := &state.Setup{Install: "this-setup", Open: true, Hardcore: true, Memory: "3G"}
	// The setup writes the settings, then server.properties.
	for _, cut := range []string{"files placed", "settings written", "both written"} {
		t.Run(cut, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.placed("this-setup")
			if cut != "files placed" {
				c := config.Default()
				c.Server.Memory = "3G"
				must(t, os.MkdirAll(filepath.Dir(m.p.Config), 0o755))
				must(t, config.Create(m.p.Config, c))
			}
			if cut == "both written" {
				must(t, instance.ApplyBaseline(m.p.ServerDir, true, true))
			}
			m.saveState(func(s *state.State) {
				stoppedNow(t)(s) // so that it does not start: what is looked at is the folder
				s.PendingSetup = chosen
			})
			r := m.boot()
			for key, want := range map[string]string{"hardcore": "true", "white-list": "false"} {
				if v, err := instance.Property(m.p.ServerDir, key); err != nil || v != want {
					t.Errorf("%s=%q, %v", key, v, err)
				}
			}
			if st := r.status(); st.Setup != "" || !st.Configured {
				t.Errorf("%+v", st)
			}
			if c, _, err := config.Load(m.p.Config); err != nil || c.Server.Memory != "3G" {
				t.Errorf("memory: %+v, %v", c.Server, err)
			}
			if p := r.d.state.Get().PendingSetup; p != nil {
				t.Errorf("still pending: %+v", p)
			}
		})
	}
}

// placed puts the files of a server in place as the setup named install does, and
// nothing else: no settings and no server.properties.
func (m *machine) placed(install string) {
	m.t.Helper()
	l, err := m.down.Get("fabric")
	must(m.t, err)
	release, err := l.Resolve(m.t.Context(), "26.3", loader.Stable)
	must(m.t, err)
	release.Install = install
	_, err = m.down.Install(m.t.Context(), m.p.ServerDir, l, release, nil)
	must(m.t, err)
	m.writeFake()
}

// What a setup that was cut short chose is never written to a server that it did not
// place, such as a backup put back in the folder: that one is recovered as any other.
func TestSetupChoicesOfAnotherServer(t *testing.T) {
	t.Parallel()
	stale := &state.Setup{Install: "a-setup-that-was-cut", Open: true, Hardcore: true, Memory: "3G"}
	for _, install := range []string{"", "another-setup"} {
		t.Run(install, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.placed(install)
			m.saveState(func(s *state.State) {
				stoppedNow(t)(s)
				s.PendingSetup = stale
			})
			r := m.boot()
			if st := r.status(); st.Setup != api.SetupRecover {
				t.Errorf("%+v", st)
			}
			if _, err := os.Stat(m.p.Config); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the settings: %v", err)
			}
			if p := r.d.state.Get().PendingSetup; p != nil {
				t.Errorf("still pending: %+v", p)
			}
			// Nor at the first start, if they are still there when it comes.
			must(t, r.d.state.Update(func(s *state.State) { s.PendingSetup = stale }))
			must(t, r.Start(t.Context()))
			for key, want := range map[string]string{"hardcore": "", "white-list": "true"} {
				if v, err := instance.Property(m.p.ServerDir, key); err != nil || v != want {
					t.Errorf("%s=%q, %v", key, v, err)
				}
			}
		})
	}
}

// A recover forgets what a setup that did not place the server had chosen.
func TestRecoverForgetsTheChoices(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.install()
	m.saveState(stoppedNow(t))
	r := m.boot()
	must(t, r.d.state.Update(func(s *state.State) {
		s.PendingSetup = &state.Setup{Install: "a-setup-that-was-cut", Hardcore: true, Memory: "3G"}
	}))
	_, err := r.setup(api.SetupRequest{Recover: true, Memory: "2G"})
	must(t, err)
	if p := r.d.state.Get().PendingSetup; p != nil {
		t.Errorf("still pending: %+v", p)
	}
	if c, _, err := config.Load(m.p.Config); err != nil || c.Server.Memory != "2G" {
		t.Errorf("memory: %+v, %v", c.Server, err)
	}
}

// Before the files are in place, the choices wait for the next setup, which replaces
// them; and a setup forgets them once they are written.
func TestSetupCutBeforeTheFiles(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.interrupted()
	m.saveState(func(s *state.State) { s.PendingSetup = &state.Setup{Open: true, Hardcore: true, Memory: "3G"} })
	var r *running
	m.o.loaders = installer{m.down, func(loader.Release) error {
		if p := r.d.state.Get().PendingSetup; p == nil || p.Hardcore || p.Open || p.Memory != "2G" {
			t.Errorf("while placing: %+v", p)
		}
		return nil
	}}
	r = m.boot()
	if st := r.status(); st.Setup != api.SetupInterrupted {
		t.Errorf("%+v", st)
	}
	if _, err := os.Stat(m.p.Config); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the settings: %v", err)
	}
	req := request()
	req.Memory = "2G"
	_, err := r.setup(req)
	must(t, err)
	if p := r.d.state.Get().PendingSetup; p != nil {
		t.Errorf("after: %+v", p)
	}
	if v, _ := instance.Property(m.p.ServerDir, "hardcore"); v != "" {
		t.Errorf("hardcore=%q", v)
	}
}

// If server.properties could not be written in the setup, the first start writes what the
// setup chose, not the defaults.
func TestSetupChoicesIfTheBaselineFails(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	path := filepath.Join(m.p.ServerDir, "server.properties")
	m.o.loaders = installer{m.down, func(loader.Release) error { return os.Symlink("nowhere/at/all", path) }}
	r := m.boot()
	req := request()
	req.Hardcore, req.Open = true, true
	_, err := r.setup(req)
	wantKey(t, err, "instance.cannot_write")
	must(t, os.Remove(path))
	must(t, r.Start(t.Context()))
	for key, want := range map[string]string{"hardcore": "true", "white-list": "false"} {
		if v, err := instance.Property(m.p.ServerDir, key); err != nil || v != want {
			t.Errorf("%s=%q, %v", key, v, err)
		}
	}
}

// A recover of the server that a setup placed writes what that setup chose and could
// not write, with the memory of the recover.
func TestRecoverWritesTheChoicesOfItsSetup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.placed("this-setup")
	m.saveState(stoppedNow(t))
	r := m.boot()
	// As if writing them had failed when the service began.
	must(t, r.d.state.Update(func(s *state.State) {
		s.PendingSetup = &state.Setup{Install: "this-setup", Open: true, Hardcore: true, Memory: "3G"}
	}))
	_, err := r.setup(api.SetupRequest{Recover: true, Memory: "2G"})
	must(t, err)
	for key, want := range map[string]string{"hardcore": "true", "white-list": "false"} {
		if v, err := instance.Property(m.p.ServerDir, key); err != nil || v != want {
			t.Errorf("%s=%q, %v", key, v, err)
		}
	}
	if c, _, err := config.Load(m.p.Config); err != nil || c.Server.Memory != "2G" {
		t.Errorf("memory: %+v, %v", c.Server, err)
	}
	if p := r.d.state.Get().PendingSetup; p != nil {
		t.Errorf("still pending: %+v", p)
	}
}
