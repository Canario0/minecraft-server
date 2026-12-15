package daemon

import (
	"context"
	"errors"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/state"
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

func TestSetupKeepsConfig(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	const text = "# mine\n[server]\nmemory = \"1G\"\n"
	m.writeConfig(text)
	r := m.boot()
	got, err := r.setup(request())
	must(t, err)
	if data, _ := os.ReadFile(m.p.Config); string(data) != text {
		t.Errorf("config: %s", data)
	}
	if !slices.ContainsFunc(got, func(p api.Progress) bool { return p.Warning.Key == "setup.config_kept" }) || r.status().MaxHeapBytes != 1<<30 {
		t.Errorf("%+v, %+v", got, r.status())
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
	if _, err := os.Stat(m.p.ServerDir); err == nil {
		t.Error("it created the folder")
	}
}

func TestSetupValidatesFirst(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	r := m.boot()
	for _, tt := range []struct {
		change func(*api.SetupRequest)
		keys   []string
	}{
		{func(r *api.SetupRequest) { r.Loader = "paper" }, []string{"setup.loader"}},
		{func(r *api.SetupRequest) { r.Loader = "" }, []string{"setup.loader"}},
		{func(r *api.SetupRequest) { r.Version = "../26.3" }, []string{"loader.bad_version"}},
		{func(r *api.SetupRequest) { r.Memory = "lots" }, []string{"setup.memory"}},
		{func(r *api.SetupRequest) { r.Memory = "0G" }, []string{"setup.memory"}},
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
		{"valid", func(string) error { return nil }, "setup.exists"},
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
	if _, err := os.Lstat(m.p.ServerDir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the folder is still there: %v", err)
	}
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
	wantKey(t, err, "loader.http_status")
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
		return errors.Join(&loader.Error{Msg: message("loader.io", "x", "sync")}, io.ErrShortWrite)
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

func TestPanicInSetup(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.o.loaders = installer{m.down, func(loader.Release) error { panic("boom") }}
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

func TestSetupWithUnwritableConfig(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	// A file where the folder should be fails for root too.
	must(t, os.WriteFile(filepath.Dir(m.p.Config), nil, 0o644))
	r := m.boot()
	_, err := r.setup(request())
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
			if strings.HasPrefix(path, m.p.ServerDir) && (!exists || after[path] != before[path]) || path == m.p.Config {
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
