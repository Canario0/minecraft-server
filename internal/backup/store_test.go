// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
)

var epoch = time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)

// put writes a ficha and an archive of size bytes for info, as Create leaves them.
func put(t *testing.T, s Store, info Info, size int) Info {
	t.Helper()
	if info.ID == "" {
		info.ID = NewID(info.Created)
	}
	info.Size = int64(size)
	info.Permanent = !info.Kind.Temporary() || info.Permanent
	data, err := json.Marshal(info)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(s.Dir, info.ID+".json"), data, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(info.ID), make([]byte, size), 0o640); err != nil {
		t.Fatal(err)
	}
	return info
}

// at is a backup of kind made n seconds after epoch, with a fixed suffix.
func at(n int, kind Kind, suffix string) Info {
	c := epoch.Add(time.Duration(n) * time.Second)
	return Info{ID: c.Format("20060102-150405") + "-" + suffix, Created: c, Kind: kind, World: "world"}
}

func newStore(t *testing.T) Store { return Store{Dir: t.TempDir()} }

func names(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out
}

func ids(items []Info) []string {
	var out []string
	for _, i := range items {
		out = append(out, i.ID)
	}
	return out
}

func key(err error) string {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Msg.Key
	}
	return ""
}

func TestIDs(t *testing.T) {
	id := NewID(epoch)
	if !ValidID(id) || !strings.HasPrefix(id, "20261216-120000-") {
		t.Fatalf("id %q", id)
	}
	if id == NewID(epoch) {
		t.Fatal("two ids equal")
	}
	for _, bad := range []string{"", "../x", "a/b", "20261216-120000-abcde", "20261216-120000-ABCD", "20261216-120000-ABCD1", "20261216-120000-ABCDE.json", "x20261216-120000-ABCDE"} {
		if ValidID(bad) {
			t.Errorf("%q is valid", bad)
		}
	}
}

func TestCreateIsWholeOrNothing(t *testing.T) {
	s := newStore(t)
	srv := server(t)
	info := someInfo
	info.ID = ""
	info.Created = time.Time{}
	got, err := s.Create(t.Context(), Source{Dir: srv}, info, CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if !ValidID(got.ID) || got.Created.IsZero() {
		t.Fatalf("info %+v", got)
	}
	if want := []string{got.ID + ".json", got.ID + ".tar.gz"}; !slices.Equal(names(t, s.Dir), want) {
		t.Fatalf("folder %v, want %v", names(t, s.Dir), want)
	}
	data, err := os.ReadFile(s.Path(got.ID))
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	if got.SHA256 != hex.EncodeToString(sum[:]) || got.Size != int64(len(data)) {
		t.Fatalf("sha/size %s %d", got.SHA256, got.Size)
	}
	again, err := s.Get(got.ID)
	if err != nil || again.SHA256 != got.SHA256 || again.Size != got.Size || again.Content != got.Content || again.Content == 0 {
		t.Fatalf("ficha %+v %v", again, err)
	}
	if !again.Permanent {
		t.Error("a manual backup is permanent")
	}
	for _, n := range []string{got.ID + ".json", got.ID + ".tar.gz"} {
		fi, err := os.Stat(filepath.Join(s.Dir, n))
		if err != nil || fi.Mode().Perm() != 0o640 {
			t.Errorf("%s: %v %v", n, fi, err)
		}
	}
	if _, err := verify(t.Context(), s.Path(got.ID), again); err != nil {
		t.Fatal(err)
	}
}

// limited fails with ENOSPC after n bytes.
type limited struct {
	w io.Writer
	n int
}

func (l *limited) Write(p []byte) (int, error) {
	if len(p) > l.n {
		k, _ := l.w.Write(p[:l.n])
		l.n = 0
		return k, syscall.ENOSPC
	}
	l.n -= len(p)
	return l.w.Write(p)
}

func TestDiskFullAtEachStep(t *testing.T) {
	dir := server(t)
	noise := make([]byte, 40<<10) // does not compress
	r := rand.New(rand.NewPCG(1, 2))
	for i := range noise {
		noise[i] = byte(r.Uint32())
	}
	if err := os.WriteFile(filepath.Join(dir, "world", "region.mca"), noise, 0o644); err != nil {
		t.Fatal(err)
	}
	src := Source{Dir: dir}
	ref := newStore(t)
	whole, err := ref.Create(t.Context(), src, someInfo, CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	cases := map[string]CreateOptions{}
	for name, n := range map[string]int{"zero": 0, "1KiB": 1024, "half": int(whole.Size / 2), "end": int(whole.Size) - 1} {
		cases[name] = CreateOptions{Wrap: func(w io.Writer) io.Writer { return &limited{w: w, n: n} }}
	}
	cases["ficha"] = CreateOptions{WriteInfo: func(string, []byte) error { return syscall.ENOSPC }}
	for name, o := range cases {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			_, err := s.Create(t.Context(), src, someInfo, o)
			if key(err) != "backup.disk_full" || !strings.Contains(err.Error(), s.Dir) {
				t.Fatalf("error %v", err)
			}
			if got := names(t, s.Dir); len(got) != 0 {
				t.Fatalf("left %v", got)
			}
		})
	}
}

func TestCreateCancelledLeavesNothing(t *testing.T) {
	s := newStore(t)
	ctx, cancel := contextWithCancel(t)
	_, err := s.Create(ctx, Source{Dir: server(t)}, someInfo, CreateOptions{Copied: func(string) { cancel() }})
	if !errors.Is(err, ctx.Err()) {
		t.Fatalf("error %v", err)
	}
	if got := names(t, s.Dir); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

func TestNewestBySameSecond(t *testing.T) {
	s := newStore(t)
	// Same second; the one with the greater Created has the smaller suffix.
	older := at(0, Automatic, "ZZZZZ")
	older.Created = older.Created.Add(100 * time.Millisecond)
	newer := at(0, Automatic, "AAAAA")
	newer.Created = newer.Created.Add(900 * time.Millisecond)
	put(t, s, older, 10)
	put(t, s, newer, 10)
	got, ok, err := s.Newest()
	if err != nil || !ok || got.ID != newer.ID {
		t.Fatalf("newest %v %v %v", got.ID, ok, err)
	}
	removed, err := s.Prune(1)
	if err != nil || !slices.Equal(removed, []string{older.ID}) {
		t.Fatalf("removed %v %v", removed, err)
	}
	p, _ := s.Page(Query{})
	if !slices.Equal(ids(p.Items), []string{newer.ID}) {
		t.Fatalf("page %v", ids(p.Items))
	}
}

func TestPageNewestFirst(t *testing.T) {
	s := newStore(t)
	var all []Info
	for i := 0; i < 120; i++ {
		kind := Automatic
		if i%4 == 0 {
			kind = Manual
		}
		all = append(all, put(t, s, at(i, kind, "AAAAA"), 100+i))
	}
	slices.Reverse(all) // newest first
	p1, err := s.Page(Query{Limit: 50})
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(ids(p1.Items), ids(all[:50])) || !p1.More {
		t.Fatalf("page 1: %d items, more %v", len(p1.Items), p1.More)
	}
	var wantTemp, wantPerm Group
	for _, i := range all {
		g := &wantTemp
		if i.Permanent {
			g = &wantPerm
		}
		g.Count++
		g.Bytes += i.Size
	}
	if p1.Totals.Temporary != wantTemp || p1.Totals.Permanent != wantPerm || wantTemp.Count+wantPerm.Count != 120 {
		t.Fatalf("totals %+v want %+v %+v", p1.Totals, wantTemp, wantPerm)
	}
	p2, _ := s.Page(Query{Before: p1.Items[49].ID, Limit: 50})
	if !slices.Equal(ids(p2.Items), ids(all[50:100])) || !p2.More {
		t.Fatalf("page 2: %v more %v", ids(p2.Items), p2.More)
	}
	p3, _ := s.Page(Query{Before: p2.Items[49].ID})
	if !slices.Equal(ids(p3.Items), ids(all[100:])) || p3.More {
		t.Fatalf("page 3: %d more %v", len(p3.Items), p3.More)
	}
	back, _ := s.Page(Query{After: p2.Items[0].ID, Limit: 50})
	if !slices.Equal(ids(back.Items), ids(p1.Items)) || !back.More {
		t.Fatalf("back: %v more %v", ids(back.Items), back.More)
	}
	small, _ := s.Page(Query{After: all[10].ID, Limit: 3})
	if !slices.Equal(ids(small.Items), ids(all[7:10])) {
		t.Fatalf("after: %v", ids(small.Items))
	}
	if _, err := s.Page(Query{Before: all[0].ID, After: all[1].ID}); key(err) != "backup.two_cursors" {
		t.Fatalf("both cursors: %v", err)
	}
}

func TestPageOfNoFolderIsEmpty(t *testing.T) {
	p, err := Store{Dir: filepath.Join(t.TempDir(), "none")}.Page(Query{})
	if err != nil || len(p.Items) != 0 || p.More {
		t.Fatalf("%+v %v", p, err)
	}
}

func TestPageIsBounded(t *testing.T) {
	s := newStore(t)
	for i := 0; i < 2000; i++ {
		put(t, s, at(i, Automatic, "AAAAA"), 1)
	}
	most := 0
	s.Held = func(n int) { most = max(most, n) }
	p, err := s.Page(Query{Limit: 50})
	if err != nil || len(p.Items) != 50 || !p.More || p.Totals.Temporary.Count != 2000 {
		t.Fatalf("%d %v %v", len(p.Items), p.More, err)
	}
	if most == 0 || most > 51 {
		t.Fatalf("held %d at once", most)
	}
	most = 0
	p, _ = s.Page(Query{After: at(1000, Automatic, "AAAAA").ID, Limit: 50})
	if len(p.Items) != 50 || most > 51 {
		t.Fatalf("after: %d items, held %d", len(p.Items), most)
	}
	most = 0
	if _, _, err := s.Newest(); err != nil || most > 2 {
		t.Fatalf("newest held %d, %v", most, err)
	}
}

func TestBadIDs(t *testing.T) {
	s := newStore(t)
	good := put(t, s, at(0, Manual, "AAAAA"), 5)
	// A ficha that is not named as its id.
	data, _ := json.Marshal(Info{ID: good.ID, Created: epoch, Kind: Manual})
	liar := "20261216-130000-LIARS"
	os.WriteFile(filepath.Join(s.Dir, liar+".json"), data, 0o640)
	os.WriteFile(s.Path(liar), []byte("x"), 0o640)
	outside := filepath.Join(filepath.Dir(s.Dir), "x.json")
	os.WriteFile(outside, []byte("{}"), 0o640)
	before := names(t, s.Dir)
	for _, id := range []string{"../x", "a/b", "", "other-format", good.ID + "/.."} {
		_, e1 := s.Get(id)
		_, e2 := s.Keep(id)
		e3 := s.Delete(id)
		_, e4 := s.Page(Query{Before: id})
		if id == "" {
			e4 = nil // no cursor
		}
		for i, e := range []error{e1, e2, e3, e4} {
			if i == 3 && id == "" {
				continue
			}
			if key(e) != "backup.bad_id" {
				t.Errorf("%q call %d: %v", id, i, e)
			}
		}
	}
	if !slices.Equal(before, names(t, s.Dir)) {
		t.Fatalf("folder changed: %v", names(t, s.Dir))
	}
	if _, err := os.Stat(outside); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(liar); key(err) != "backup.not_found" {
		t.Fatalf("liar: %v", err)
	}
	p, _ := s.Page(Query{})
	if !slices.Equal(ids(p.Items), []string{good.ID}) {
		t.Fatalf("page %v", ids(p.Items))
	}
}

func TestKeep(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(0, Automatic, "AAAAA"), 5)
	got, err := s.Keep(a.ID)
	if err != nil || !got.Permanent || got.ID != a.ID || got.Kind != Automatic {
		t.Fatalf("%+v %v", got, err)
	}
	fi1, _ := os.Stat(filepath.Join(s.Dir, a.ID+".json"))
	again, err := s.Keep(a.ID)
	fi2, _ := os.Stat(filepath.Join(s.Dir, a.ID+".json"))
	if err != nil || !again.Permanent || !fi1.ModTime().Equal(fi2.ModTime()) || fi2.Mode().Perm() != 0o640 {
		t.Fatalf("again %+v %v", again, err)
	}
	if removed, _ := s.Prune(0); len(removed) != 0 {
		t.Fatalf("a kept backup was pruned: %v", removed)
	}
	if _, err := s.Keep("20261216-120000-NONEX"); key(err) != "backup.not_found" {
		t.Fatalf("missing: %v", err)
	}
}

func TestDeleteRemovesBoth(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(0, Manual, "AAAAA"), 5)
	if err := s.Delete(a.ID); err != nil {
		t.Fatal(err)
	}
	if got := names(t, s.Dir); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
	if err := s.Delete(a.ID); key(err) != "backup.not_found" {
		t.Fatalf("twice: %v", err)
	}
}

func TestCleanOnlyOurs(t *testing.T) {
	s := newStore(t)
	kept := put(t, s, at(0, Manual, "AAAAA"), 5)
	for _, n := range []string{".20261216-120001-BBBBB.tar.gz.part", ".20261216-120004-EEEEE.json.tmp-123"} {
		os.WriteFile(filepath.Join(s.Dir, n), []byte("x"), 0o640)
	}
	orphan := "20261216-120002-CCCCC.tar.gz" // put there by a person, maybe
	ours := []string{orphan, "notas.txt", "x.tar.gz", ".mcsctl-backups", ".bad.tar.gz.part", "20261216-120003-DDDDD.json", ".20261216-120005-FFFFF.json", ".20261216-120006-GGGGG.json.tmp-"}
	for _, n := range ours {
		os.WriteFile(filepath.Join(s.Dir, n), []byte("x"), 0o640)
	}
	var told []string
	if err := s.Clean(func(archive string) { told = append(told, archive) }); err != nil {
		t.Fatal(err)
	}
	want := append([]string{kept.ID + ".json", kept.ID + ".tar.gz"}, ours...)
	sort.Strings(want)
	if got := names(t, s.Dir); !slices.Equal(got, want) {
		t.Fatalf("folder %v, want %v", got, want)
	}
	if !slices.Equal(told, []string{filepath.Join(s.Dir, orphan)}) {
		t.Errorf("orphans %q", told)
	}
}

func writeFile(path, s string) error { return os.WriteFile(path, []byte(s), 0o640) }

func contextWithCancel(t *testing.T) (ctx context.Context, cancel context.CancelFunc) {
	return context.WithCancel(t.Context())
}

func TestCreateFailsIfItIsNotABackupAfterAll(t *testing.T) {
	s := newStore(t)
	o := CreateOptions{WriteInfo: func(path string, data []byte) error {
		os.Remove(s.Path(someInfo.ID)) // something took the archive
		return os.WriteFile(path, data, 0o640)
	}}
	if _, err := s.Create(t.Context(), Source{Dir: server(t)}, someInfo, o); err == nil {
		t.Fatal("Create said it made a backup that is not there")
	}
	if got := names(t, s.Dir); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

// Clean runs before any Create can: what was written a moment ago is left over too.
func TestCleanRemovesWhatIsRecent(t *testing.T) {
	s := newStore(t)
	for _, n := range []string{".20261216-120001-BBBBB.tar.gz.part", ".20261216-120004-EEEEE.json.tmp-9"} {
		writeFile(filepath.Join(s.Dir, n), "x")
	}
	if err := s.Clean(func(string) {}); err != nil || len(names(t, s.Dir)) != 0 {
		t.Fatalf("left %v %v", names(t, s.Dir), err)
	}
}

func TestReadErrorIsNotAbsence(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(1, Automatic, "AAAAA"), 5)
	b := put(t, s, at(2, Automatic, "AAAAA"), 5)
	newest := put(t, s, at(3, Automatic, "AAAAA"), 5)
	s.ReadFicha = func(path string, max int64) ([]byte, error) {
		if strings.HasSuffix(path, newest.ID+".json") {
			return nil, &os.PathError{Op: "read", Path: path, Err: syscall.EIO}
		}
		return fsutil.ReadRegular(path, max)
	}
	removed, err := s.Prune(0)
	if key(err) != "backup.cannot_read" || len(removed) != 0 {
		t.Fatalf("prune: %v %v", removed, err)
	}
	for _, id := range []string{a.ID, b.ID, newest.ID} {
		if _, err := os.Stat(s.Path(id)); err != nil {
			t.Fatalf("%s deleted: %v", id, err)
		}
	}
	if _, _, err := s.Newest(); key(err) != "backup.cannot_read" {
		t.Fatalf("newest: %v", err)
	}
	if ids, n := s.Freeable(1); len(ids) != 0 || n != 0 {
		t.Fatalf("freeable: %v %d", ids, n)
	}
	if _, err := s.Page(Query{}); key(err) != "backup.cannot_read" {
		t.Fatalf("page: %v", err)
	}
	if _, err := s.Get(newest.ID); key(err) != "backup.cannot_read" {
		t.Fatalf("get: %v", err)
	}
}

func TestPageCursorThatIsGone(t *testing.T) {
	s := newStore(t)
	var all []Info
	for i := 0; i < 10; i++ {
		all = append(all, put(t, s, at(i*2, Automatic, "AAAAA"), 1))
	}
	slices.Reverse(all)                  // newest first: seconds 18, 16, ... 0
	gone := at(9, Automatic, "AAAAA").ID // between 8 and 10
	older, err := s.Page(Query{Before: gone, Limit: 3})
	if err != nil || !slices.Equal(ids(older.Items), ids(all[5:8])) || !older.More {
		t.Fatalf("before: %v %v", ids(older.Items), err)
	}
	newer, err := s.Page(Query{After: gone, Limit: 3})
	if err != nil || !slices.Equal(ids(newer.Items), ids(all[2:5])) || !newer.More {
		t.Fatalf("after: %v %v", ids(newer.Items), err)
	}
	// Past the oldest: nothing older.
	last, err := s.Page(Query{After: at(-5, Automatic, "AAAAA").ID, Limit: 50})
	if err != nil || len(last.Items) != 10 || last.More {
		t.Fatalf("after the oldest: %d %v %v", len(last.Items), last.More, err)
	}
	if _, err := s.Page(Query{Before: "nonsense"}); key(err) != "backup.bad_id" {
		t.Fatalf("bad: %v", err)
	}
}

func TestAFichaFromTheFutureIsNotABackup(t *testing.T) {
	s := newStore(t)
	real := put(t, s, at(1, Automatic, "AAAAA"), 5)
	liar := at(2, Automatic, "BBBBB")
	liar.Created = time.Date(2099, 1, 1, 0, 0, 0, 0, time.UTC)
	put(t, s, liar, 5)
	got, ok, err := s.Newest()
	if err != nil || !ok || got.ID != real.ID {
		t.Fatalf("newest %v %v %v", got.ID, ok, err)
	}
	if _, err := s.Get(liar.ID); key(err) != "backup.not_found" {
		t.Fatalf("get: %v", err)
	}
}

func TestSizeIsThatOfTheArchive(t *testing.T) {
	s := newStore(t)
	a := at(1, Automatic, "AAAAA")
	put(t, s, a, 7)
	data, _ := json.Marshal(Info{ID: a.ID, Created: a.Created, Kind: Automatic, Size: -1 << 40})
	os.WriteFile(filepath.Join(s.Dir, a.ID+".json"), data, 0o640)
	p, err := s.Page(Query{})
	if err != nil || p.Items[0].Size != 7 || p.Totals.Temporary.Bytes != 7 {
		t.Fatalf("%+v %v", p, err)
	}
	put(t, s, at(2, Automatic, "BBBBB"), 1)
	if _, n := s.Freeable(1 << 40); n != 7 {
		t.Fatalf("freeable %d", n)
	}
}

func TestSizedComparesTheArchiveWithItsFicha(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(1, Automatic, "AAAAA"), 7)
	if err := s.Sized(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path(a.ID), make([]byte, 8), 0o640); err != nil {
		t.Fatal(err)
	}
	if err := s.Sized(a.ID); key(err) != "backup.corrupt" {
		t.Errorf("%v", err)
	}
	if err := s.Sized(at(2, Automatic, "BBBBB").ID); key(err) != "backup.not_found" {
		t.Errorf("%v", err)
	}
}

func TestCreateRefusesAnIDOfAnotherSecond(t *testing.T) {
	s := newStore(t)
	info := someInfo
	info.Created = info.Created.Add(time.Second)
	_, err := s.Create(t.Context(), Source{Dir: server(t)}, info, CreateOptions{})
	if key(err) != "backup.bad_id" {
		t.Fatalf("error %v", err)
	}
	if got := names(t, s.Dir); len(got) != 0 {
		t.Fatalf("left %v", got)
	}
}

// Checking comes once, when the archive is whole and its ficha is not written yet.
// The archive is checked before it takes its name: a cut while checking leaves only a .part.
func TestCheckedBeforeItIsNamed(t *testing.T) {
	s := newStore(t)
	_, err := s.Create(t.Context(), Source{Dir: server(t)}, someInfo, CreateOptions{Checking: func() {
		f, err := os.OpenFile(s.part(someInfo.ID), os.O_WRONLY|os.O_APPEND, 0)
		if err != nil {
			t.Fatal(err)
		}
		f.Write([]byte{0})
		f.Close()
	}})
	wantKey(t, err, "backup.corrupt", "."+someInfo.ID+".tar.gz.part")
}

func TestCheckingComesBetweenWritingAndTheFicha(t *testing.T) {
	s := newStore(t)
	info := someInfo
	info.ID = ""
	info.Created = time.Time{}
	var seen [][]string
	got, err := s.Create(t.Context(), Source{Dir: server(t)}, info, CreateOptions{Checking: func() {
		seen = append(seen, names(t, s.Dir))
	}})
	if err != nil {
		t.Fatal(err)
	}
	if want := [][]string{{"." + got.ID + ".tar.gz.part"}}; !reflect.DeepEqual(seen, want) {
		t.Errorf("seen %q, want %q", seen, want)
	}
}

// Once all is copied, the wait for the disk and the check are said, in that order.
func TestCreateSaysEachWait(t *testing.T) {
	s := newStore(t)
	var said []string
	say := func(what string) {
		if len(said) == 0 || said[len(said)-1] != what {
			said = append(said, what)
		}
	}
	var checked, size int64
	got, err := s.Create(t.Context(), Source{Dir: server(t)}, someInfo, CreateOptions{
		Progress: func(int64, int64) { say("copying") },
		Syncing:  func() { say("syncing") },
		Checking: func() { say("checking") },
		Checked:  func(done, total int64) { say("checked"); checked, size = done, total },
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"copying", "syncing", "checking", "checked"}; !reflect.DeepEqual(said, want) {
		t.Errorf("said %q, want %q", said, want)
	}
	if checked != got.Size || size != got.Size {
		t.Errorf("checked %d of %d, and it is %d", checked, size, got.Size)
	}
}

func TestPageHasAMost(t *testing.T) {
	s := newStore(t)
	for i := range MaxPage + 1 {
		put(t, s, at(i, Automatic, "AAAAA"), 1)
	}
	for _, limit := range []int{-1, 0, MaxPage + 1} {
		if p, err := s.Page(Query{Limit: limit}); err != nil || len(p.Items) != MaxPage || !p.More {
			t.Errorf("limit %d: %d items, more %v, %v", limit, len(p.Items), p.More, err)
		}
	}
}

// A record copied by hand to the name of another backup is of none, also within its second.
func TestARecordWithTheIDOfAnother(t *testing.T) {
	s := newStore(t)
	good := put(t, s, at(0, Manual, "AAAAA"), 5)
	data, err := os.ReadFile(s.ficha(good.ID))
	if err != nil {
		t.Fatal(err)
	}
	other := at(0, Manual, "BBBBB").ID
	if err := errors.Join(writeFile(s.ficha(other), string(data)), writeFile(s.Path(other), "x")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(other); key(err) != "backup.not_found" {
		t.Errorf("Get: %v", err)
	}
	if p, _ := s.Page(Query{}); !slices.Equal(ids(p.Items), []string{good.ID}) {
		t.Errorf("listed %v", ids(p.Items))
	}
}
