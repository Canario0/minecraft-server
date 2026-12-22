// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
)

// upload sends jar as name through the client.
func (r *running) upload(name string, jar []byte) api.ModUpload {
	r.t.Helper()
	up, err := r.sendJar(name, jar)
	must(r.t, err)
	return up
}

func (r *running) sendJar(name string, jar []byte) (api.ModUpload, error) {
	r.t.Helper()
	path := filepath.Join(r.t.TempDir(), name)
	must(r.t, os.WriteFile(path, jar, 0o644))
	return r.UploadMod(r.t.Context(), path)
}

// uploaded are the names in the zone of uploads.
func (m *machine) uploaded() []string {
	m.t.Helper()
	entries, err := os.ReadDir(filepath.Join(m.p.ServerDir, ".mcsctl", "uploads"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	must(m.t, err)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	return names
}

// ownAdd is the change that adds the jar sent up.
func ownAdd(up api.ModUpload) state.ModChange {
	return state.ModChange{Action: string(mods.ActionAdd), File: up.File, SHA512: up.SHA512}
}

func downloadedAny(hits []string) bool {
	return slices.ContainsFunc(hits, func(h string) bool { return strings.Contains(h, "/files/") })
}

func TestUploadOwnJar(t *testing.T) {
	t.Parallel()
	m, r, s := withUpdates(t, lithium1, easyauth1)
	jar := modrinthtest.FabricJar("mine", "1")
	up := r.upload("mine-1.jar", jar)
	want := api.ModUpload{File: "mine-1.jar", SHA512: shaOf(jar), Name: "mine", Own: true}
	if up != want {
		t.Errorf("got  %+v\nwant %+v", up, want)
	}
	if got := m.uploaded(); !slices.Equal(got, []string{shaOf(jar) + ".jar"}) {
		t.Fatalf("zone %q", got)
	}
	info, err := os.Lstat(filepath.Join(m.p.ServerDir, ".mcsctl", "uploads", shaOf(jar)+".jar"))
	if must(t, err); info.Mode().Perm() != 0o600 {
		t.Errorf("mode %v", info.Mode())
	}
	hits := len(s.Hits())
	r.asked = []state.ModChange{ownAdd(up)}
	if p := r.modsPlan(); len(p.Updates) != 1 || !p.Updates[0].Added || p.Updates[0].Name != "mine" || len(p.Problems) != 0 {
		t.Fatalf("plan %s", jsonText(p))
	}
	_, err = r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if got := m.modsView()["mine-1.jar"]; got != string(jar) {
		t.Errorf("mods %q", m.mods())
	}
	if got := m.uploaded(); len(got) != 0 {
		t.Errorf("zone %q", got)
	}
	if downloadedAny(s.Hits()[hits:]) {
		t.Errorf("downloaded %q", s.Hits()[hits:])
	}
}

func TestUploadKnownToModrinth(t *testing.T) {
	t.Parallel()
	mine := modVersion("MiNe0001", "MiNeProj", "Mine", "1.0.0", 0, "26.3")
	m, r, s := withUpdates(t, lithium1, easyauth1, mine)
	up := r.upload("whatever.jar", mine.Jar)
	if up.Own || up.Project != mine.Project || up.Version != mine.ID || up.SHA512 != shaOf(mine.Jar) {
		t.Fatalf("%+v", up)
	}
	hits := len(s.Hits())
	r.asked = []state.ModChange{addOf(mine)}
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	if downloadedAny(s.Hits()[hits:]) {
		t.Errorf("downloaded %q", s.Hits()[hits:])
	}
	if got := m.modsView()[mine.ID+".jar"]; got != string(mine.Jar) {
		t.Errorf("mods %q", m.mods())
	}
	if got := m.uploaded(); len(got) != 0 {
		t.Errorf("zone %q", got)
	}
}

func TestUploadReplacesSameID(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	m.addMods(map[string][]byte{"foo-1.jar": modrinthtest.FabricJar("foo", "1")})
	jar := modrinthtest.FabricJar("foo", "2")
	up := r.upload("foo-2.jar", jar)
	if up.Replaces != "foo-1.jar" || !up.Own {
		t.Fatalf("%+v", up)
	}
	r.asked = []state.ModChange{ownAdd(up)}
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	view := m.modsView()
	if _, old := view["foo-1.jar"]; old || view["foo-2.jar"] != string(jar) {
		t.Errorf("mods %q", m.mods())
	}
}

func TestUploadOtherGame(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	jar := fabricJarFor(">=99")
	up := r.upload("future.jar", jar)
	if up.OtherGame != ">=99" || !up.Own {
		t.Errorf("%+v", up)
	}
	if got := m.uploaded(); len(got) != 1 {
		t.Errorf("zone %q", got)
	}
}

// fabricJarFor is a Fabric mod for the games of rng.
func fabricJarFor(rng string) []byte {
	data, err := json.Marshal(map[string]any{"schemaVersion": 1, "id": "future", "version": "1", "depends": map[string]string{"minecraft": rng}})
	if err != nil {
		panic(err)
	}
	return modrinthtest.Zip(map[string][]byte{"fabric.mod.json": data})
}

func TestUploadRefuses(t *testing.T) {
	t.Parallel()
	fabric := modrinthtest.FabricJar("mine", "1")
	for _, tt := range []struct {
		name, file string
		jar        []byte
		paper      bool
		key        string
	}{
		{"not a zip", "x.jar", []byte("not a zip at all"), false, "mods.upload_not_jar"},
		{"a zip without a descriptor", "x.jar", modrinthtest.Zip(map[string][]byte{"a.txt": []byte("a")}), false, "mods.upload_not_jar"},
		{"plugin on Fabric", "x.jar", modrinthtest.PluginJar("p", "1"), false, "mods.upload_other_loader"},
		{"fabric on Paper", "x.jar", fabric, true, "mods.upload_other_loader"},
		{"400 inner jars", "x.jar", partialJar(), false, "mods.unreadable_new"},
		{"parent", "../x.jar", fabric, false, "mods.upload_bad_name"},
		{"option", "-x.jar", fabric, false, "mods.upload_bad_name"},
		{"zip", "x.zip", fabric, false, "mods.upload_bad_name"},
		{"hidden", ".x.jar", fabric, false, "mods.upload_bad_name"},
		{"folder", "a/x.jar", fabric, false, "mods.upload_bad_name"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			m := newMachine(t)
			m.modrinth()
			var r *running
			if tt.paper {
				m.installPaper()
				m.saveState(stoppedNow(t))
				r = m.boot()
				r.until("stopped")
			} else {
				r = m.stoppedServer()
			}
			before := view(t, m.p.ServerDir)
			_, err := r.d.UploadMod(t.Context(), me(t), tt.file, bytes.NewReader(tt.jar), int64(len(tt.jar)))
			wantKey(t, err, tt.key)
			if e, ok := errors.AsType[*api.Error](err); !ok || e.Code/100 != 4 {
				t.Errorf("%v", err)
			}
			if got := m.uploaded(); len(got) != 0 {
				t.Errorf("zone %q", got)
			}
			sameView(t, view(t, m.p.ServerDir), before)
		})
	}
}

// A name of the jar sent is cleaned before it is shown.
func TestUploadNameIsClean(t *testing.T) {
	t.Parallel()
	_, r, _ := withUpdates(t, lithium1, easyauth1)
	data, err := json.Marshal(map[string]any{"schemaVersion": 1, "id": "odd", "version": "1", "name": "Odd\x1b[31m\n" + strings.Repeat("x", 300)})
	must(t, err)
	up := r.upload("odd.jar", modrinthtest.Zip(map[string][]byte{"fabric.mod.json": data}))
	if up.Name != mods.Clean("Odd\x1b[31m\n"+strings.Repeat("x", 300), mods.MaxTitle) || strings.ContainsAny(up.Name, "\x1b\n") {
		t.Errorf("%q", up.Name)
	}
}

// zeros gives n zero bytes.
func zeros(n int64) io.Reader { return io.LimitReader(zeroReader{}, n) }

type zeroReader struct{}

func (zeroReader) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}

// A body that says it has fewer bytes than it has is refused after it says so.
func TestUploadLongerThanSaid(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	before := m.modsView()
	jar := modrinthtest.FabricJar("mine", "1")
	for _, tt := range []struct {
		name string
		body io.Reader
		size int64
	}{
		{"says 10", io.MultiReader(bytes.NewReader(jar), zeros(mods.MaxJarSize+1)), 10},
		{"says too much", failing{t}, mods.MaxJarSize + 1},
	} {
		_, err := r.d.UploadMod(t.Context(), me(t), "x.jar", tt.body, tt.size)
		wantKey(t, err, "api.too_large")
		if e, ok := errors.AsType[*api.Error](err); !ok || e.Code != http.StatusRequestEntityTooLarge {
			t.Errorf("%s: %v", tt.name, err)
		}
		if got := m.uploaded(); len(got) != 0 {
			t.Errorf("%s: zone %q", tt.name, got)
		}
	}
	sameView(t, m.modsView(), before)
}

// failing fails the test if it is read.
type failing struct{ t *testing.T }

func (f failing) Read([]byte) (int, error) {
	f.t.Error("the body was read")
	return 0, io.ErrUnexpectedEOF
}

// cut gives part of data and then fails, as a client that leaves.
type cut struct {
	data []byte
}

func (c *cut) Read(p []byte) (int, error) {
	if len(c.data) == 0 {
		return 0, io.ErrUnexpectedEOF
	}
	n := copy(p, c.data)
	c.data = c.data[n:]
	return n, nil
}

func TestUploadCutLeavesNothing(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	jar := modrinthtest.FabricJar("mine", "1")
	for _, size := range []int64{int64(len(jar)), -1} {
		_, err := r.d.UploadMod(t.Context(), me(t), "x.jar", &cut{jar[:len(jar)/2]}, size)
		wantKey(t, err, "mods.upload_cut")
		if got := m.uploaded(); len(got) != 0 {
			t.Errorf("zone %q", got)
		}
	}
	// One shorter than it said, which ends well.
	_, err := r.d.UploadMod(t.Context(), me(t), "x.jar", bytes.NewReader(jar[:len(jar)/2]), int64(len(jar)))
	wantKey(t, err, "mods.upload_cut")
	if got := m.uploaded(); len(got) != 0 {
		t.Errorf("zone %q", got)
	}
}

func TestUploadNoRoom(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	m.modrinth()
	disk := m.onDisk(1 << 40)
	r := m.stoppedServer()
	disk.fill(1)
	_, err := r.sendJar("mine.jar", modrinthtest.FabricJar("mine", "1"))
	wantKey(t, err, "mods.no_space")
	if got := m.uploaded(); len(got) != 0 {
		t.Errorf("zone %q", got)
	}
}

func TestUploadsSwept(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	var shas []string
	for i := range mods.MaxUploads + 1 {
		jar := modrinthtest.FabricJar(fmt.Sprintf("mine%d", i), "1")
		shas = append(shas, shaOf(jar)+".jar")
		r.upload(fmt.Sprintf("mine%d.jar", i), jar)
		time.Sleep(10 * time.Millisecond) // a later one is newer
	}
	if got := m.uploaded(); !sameSet(got, shas[1:]) {
		t.Fatalf("zone %q, want %q", got, shas[1:])
	}
	_, err := r.ModsPlan(t.Context(), []state.ModChange{{Action: string(mods.ActionAdd), File: "mine0.jar", SHA512: strings.TrimSuffix(shas[0], ".jar")}})
	wantKey(t, err, "mods.upload_gone")

	old := time.Now().Add(-2 * time.Hour)
	must(t, os.Chtimes(filepath.Join(m.p.ServerDir, ".mcsctl", "uploads", shas[1]), old, old))
	r.shutdown()
	r = m.boot()
	r.until("stopped")
	if got := m.uploaded(); !sameSet(got, shas[2:]) {
		t.Errorf("zone %q, want %q", got, shas[2:])
	}
}

func sameSet(a, b []string) bool {
	return slices.Equal(slices.Sorted(slices.Values(a)), slices.Sorted(slices.Values(b)))
}

// Uploading needs a server with mods or plugins and no change of its files.
func TestUploadNeedsModsAndNoChange(t *testing.T) {
	t.Parallel()
	jar := modrinthtest.FabricJar("mine", "1")
	m := newMachine(t)
	m.installWith("vanilla")
	m.saveState(stoppedNow(t))
	_, err := m.boot().sendJar("mine.jar", jar)
	wantKey(t, err, "mods.vanilla")

	m, r, _ := withUpdates(t, lithium1, easyauth1)
	op, err := r.d.ops.begin(opMods, asker{})
	must(t, err)
	_, err = r.sendJar("mine.jar", jar)
	r.d.ops.end(op)
	wantKey(t, err, "daemon.busy_mods", "daemon.busy_until")
	if got := m.uploaded(); len(got) != 0 {
		t.Errorf("zone %q", got)
	}
}
