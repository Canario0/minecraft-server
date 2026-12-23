// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"context"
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
	"github.com/Canario0/minecraft-server/internal/instance"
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
	if info, err := os.Stat(filepath.Join(m.p.ServerDir, "mods", "mine-1.jar")); err != nil || info.Mode().Perm() != 0o644 {
		t.Errorf("as downloaded jars: %v, %v", info.Mode(), err)
	}
	if got := m.uploaded(); len(got) != 0 {
		t.Errorf("zone %q", got)
	}
	if downloadedAny(s.Hits()[hits:]) {
		t.Errorf("downloaded %q", s.Hits()[hits:])
	}
}

// A jar sent up that Modrinth said it does not know is listed as the owner's once it is in
// place, before any look for updates; one sent while Modrinth could not be asked is not.
func TestUploadOwnAtOnce(t *testing.T) {
	t.Parallel()
	_, r, s := withUpdates(t, lithium1, easyauth1)
	up := r.upload("mine-1.jar", modrinthtest.FabricJar("mine", "1"))
	s.Fail(http.StatusServiceUnavailable)
	down := r.upload("down-1.jar", modrinthtest.FabricJar("down", "1"))
	s.Fail(0)
	r.d.checkMu.Lock() // the look after the change does not run
	defer r.d.checkMu.Unlock()
	r.asked = []state.ModChange{ownAdd(up), ownAdd(down)}
	_, err := r.applyMods(api.ApplyModsRequest{})
	must(t, err)
	got, err := r.Mods(t.Context())
	must(t, err)
	own := func(file string) bool {
		i := slices.IndexFunc(got.Installed, func(j api.Mod) bool { return j.File == file })
		return i >= 0 && got.Installed[i].Own
	}
	if !own("mine-1.jar") || own("down-1.jar") {
		t.Errorf("%s", jsonText(got.Installed))
	}
	if i := slices.IndexFunc(got.Installed, func(j api.Mod) bool { return j.File == "lithium.jar" }); i < 0 || got.Installed[i].Own {
		t.Errorf("lithium: %s", jsonText(got.Installed))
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
	zone := filepath.Join(m.p.ServerDir, ".mcsctl", "uploads")
	var shas []string
	for i := range mods.MaxUploads + 1 {
		jar := modrinthtest.FabricJar(fmt.Sprintf("mine%d", i), "1")
		shas = append(shas, shaOf(jar)+".jar")
		r.upload(fmt.Sprintf("mine%d.jar", i), jar)
		at := time.Now().Add(time.Duration(i-30) * time.Minute) // a later one is newer
		must(t, os.Chtimes(filepath.Join(zone, shas[i]), at, at))
	}
	if got := m.uploaded(); !sameSet(got, shas[1:]) {
		t.Fatalf("zone %q, want %q", got, shas[1:])
	}
	_, err := r.ModsPlan(t.Context(), []state.ModChange{{Action: string(mods.ActionAdd), File: "mine0.jar", SHA512: strings.TrimSuffix(shas[0], ".jar")}})
	wantKey(t, err, "mods.upload_gone")

	old := time.Now().Add(-2 * time.Hour)
	must(t, os.Chtimes(filepath.Join(zone, shas[1]), old, old))
	must(t, os.WriteFile(filepath.Join(zone, ".upload-left"), []byte("cut by a crash"), 0o600)) // young
	r.shutdown()
	r = m.boot()
	r.until("stopped")
	if got := m.uploaded(); !sameSet(got, shas[2:]) {
		t.Errorf("zone %q, want %q", got, shas[2:])
	}
}

// While a change of the server's files runs, nothing of the zone goes, and an upload that
// ends then is refused and leaves nothing.
func TestUploadsKeptWhileChanging(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	jar := modrinthtest.FabricJar("mine", "1")
	r.upload("mine.jar", jar)
	zone := filepath.Join(m.p.ServerDir, ".mcsctl", "uploads")
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	other := modrinthtest.FabricJar("other", "1")
	go func() {
		_, err := r.d.UploadMod(t.Context(), me(t), "other.jar", pr, int64(len(other)))
		done <- err
	}()
	_, err := pw.Write(other[:10]) // it is reading
	must(t, err)
	old := time.Now().Add(-2 * time.Hour) // after the sweep of its start
	must(t, os.Chtimes(filepath.Join(zone, shaOf(jar)+".jar"), old, old))
	op, err := r.d.ops.begin(opDelete, asker{})
	must(t, err)
	r.d.sweepUploads("")
	if got := m.uploaded(); !slices.Contains(got, shaOf(jar)+".jar") {
		t.Errorf("swept while a change runs: %q", got)
	}
	_, err = pw.Write(other[10:])
	must(t, err)
	pw.Close()
	wantKey(t, <-done, "daemon.busy_delete")
	if got := m.uploaded(); !slices.Equal(got, []string{shaOf(jar) + ".jar"}) {
		t.Errorf("zone %q", got)
	}
	r.d.ops.end(op)
	r.d.sweepUploads("")
	if got := m.uploaded(); len(got) != 0 {
		t.Errorf("not swept after: %q", got)
	}
}

// At most maxSending uploads run at once; another is refused before its body is read.
func TestUploadsAtOnce(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	var writers []*io.PipeWriter
	done := make(chan error, maxSending)
	for i := range maxSending {
		pr, pw := io.Pipe()
		writers = append(writers, pw)
		go func() {
			_, err := r.d.UploadMod(t.Context(), me(t), fmt.Sprintf("x%d.jar", i), pr, 100)
			done <- err
		}()
		_, err := pw.Write([]byte("PK")) // it is reading
		must(t, err)
	}
	_, err := r.d.UploadMod(t.Context(), me(t), "y.jar", failing{t}, 100)
	wantKey(t, err, "mods.upload_busy")
	if e, ok := errors.AsType[*api.Error](err); !ok || e.Code != http.StatusConflict {
		t.Errorf("%v", err)
	}
	for _, pw := range writers {
		pw.CloseWithError(io.ErrUnexpectedEOF)
		wantKey(t, <-done, "mods.upload_cut")
	}
	if got := m.uploaded(); len(got) != 0 {
		t.Errorf("zone %q", got)
	}
	r.upload("mine.jar", modrinthtest.FabricJar("mine", "1")) // the places are free again
}

// The jar sent is not added from Modrinth unless Modrinth has that very jar for the server.
func TestUploadNotFromModrinth(t *testing.T) {
	t.Parallel()
	alpha := modVersion("AlPa0001", "AlPaProj", "Alpa", "1.0.0", 0, "26.3")
	alpha.Type = "alpha"
	later := modVersion("LaTe0001", "LaTeProj", "Late", "1.0.0", 0, "26.4")
	paper := modVersion("PaPe0001", "PaPeProj", "Pape", "1.0.0", 0, "26.3")
	paper.Loaders = []string{"paper"}
	_, r, s := withUpdates(t, lithium1, easyauth1, alpha, later, paper)
	for _, v := range []modrinthtest.Version{alpha, later, paper} {
		if up := r.upload(v.ID+".jar", v.Jar); !up.Own || up.Project != "" || up.Version != "" || up.Offline {
			t.Errorf("%s: %+v", v.ID, up)
		}
	}
	s.Fail(503)
	if up := r.upload("down.jar", modrinthtest.FabricJar("down", "1")); !up.Own || !up.Offline || up.Project != "" {
		t.Errorf("Modrinth down: %+v", up)
	}
}

func TestFromModrinth(t *testing.T) {
	m := instance.Manifest{Loader: "fabric", GameVersion: "26.3"}
	sha, other := strings.Repeat("a", 128), strings.Repeat("b", 128)
	good := mods.Version{ID: "GoOd0001", Project: "GoOdProj", Type: "release", Games: []string{"26.3"}, Loaders: []string{"fabric"},
		Files: []mods.File{{Name: "good.jar", SHA512: sha, Primary: true}}}
	if !fromModrinth(good, m, sha) {
		t.Error("the very jar is not taken")
	}
	for name, change := range map[string]func(*mods.Version){
		"secondary": func(v *mods.Version) {
			v.Files = []mods.File{{Name: "main.jar", SHA512: other, Primary: true}, {Name: "good.jar", SHA512: sha}}
		},
		"bad file":   func(v *mods.Version) { v.BadFile = true },
		"alpha":      func(v *mods.Version) { v.Type = "alpha" },
		"other game": func(v *mods.Version) { v.Games = []string{"26.4"} },
		"paper":      func(v *mods.Version) { v.Loaders = []string{"paper"} },
		"bad id":     func(v *mods.Version) { v.ID = "../x" },
		"no files":   func(v *mods.Version) { v.Files = nil },
	} {
		v := good
		change(&v)
		if fromModrinth(v, m, sha) {
			t.Errorf("%s is taken", name)
		}
	}
}

// A plan reads each jar sent once, and not with too many changes or once its asker has left.
func TestUploadsOfBounded(t *testing.T) {
	t.Parallel()
	m, r, _ := withUpdates(t, lithium1, easyauth1)
	up := r.upload("mine.jar", modrinthtest.FabricJar("mine", "1"))
	many := slices.Repeat([]state.ModChange{ownAdd(up)}, state.MaxChanges+1)
	_, err := r.ModsPlan(t.Context(), many)
	wantKey(t, err, "mods.too_many")
	manifest, err := instance.ReadManifest(m.p.ServerDir)
	must(t, err)
	got, err := r.d.uploadsOf(t.Context(), manifest, many[:3])
	if must(t, err); len(got) != 1 || got[up.SHA512].File != "mine.jar" {
		t.Errorf("%+v", got)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := r.d.uploadsOf(ctx, manifest, many[:1]); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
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
