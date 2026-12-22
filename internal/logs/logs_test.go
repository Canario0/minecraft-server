// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/testutil"
	"github.com/fsnotify/fsnotify"
)

type counter struct {
	io.ReaderAt
	n *atomic.Int64
}

func (c counter) ReadAt(p []byte, off int64) (int, error) {
	n, err := c.ReaderAt.ReadAt(p, off)
	c.n.Add(int64(n))
	return n, err
}

func TestBeforeReadsOnlyTheEnd(t *testing.T) {
	m := newMinecraft(t)
	must(t, m.f.Truncate(1<<30)) // sparse
	m.write("\n")
	m.say(60)
	var read atomic.Int64
	readerAt = func(f *os.File) io.ReaderAt { return counter{f, &read} }
	t.Cleanup(func() { readerAt = func(f *os.File) io.ReaderAt { return f } })
	p, err := Before(t.Context(), m.dir, nil, 50)
	must(t, err)
	if !slices.Equal(texts(p.Lines), m.all[10:]) {
		t.Errorf("got %q", texts(p.Lines))
	}
	if n := read.Load(); n == 0 || n >= 1<<20 {
		t.Errorf("it read %d bytes", n)
	}
}

func TestPagingCrossesRotatedFiles(t *testing.T) {
	m := newMinecraft(t)
	m.say(7)
	m.rotate()
	m.say(1)
	m.midnight()
	m.say(5)
	m.rotate()
	m.say(4)
	for limit := 1; limit < 20; limit++ {
		if got := texts(m.back(nil, limit, nil)); !slices.Equal(got, m.all) {
			t.Errorf("limit %d: got %q", limit, got)
		}
	}
	p, err := Before(t.Context(), m.dir, nil, 100)
	if err != nil || len(p.Lines) != len(m.all) || p.Prev != nil || p.Next != p.Lines[len(m.all)-1].At {
		t.Errorf("a page of all: %+v, %v", p, err)
	}
	for i, l := range p.Lines {
		q, err := Before(t.Context(), m.dir, &l.At, 2)
		if want := m.all[max(0, i-1) : i+1]; err != nil || !slices.Equal(texts(q.Lines), want) || q.Next != l.At {
			t.Errorf("before line %d: %+v, %v", i+1, q, err)
		}
	}
}

func TestRotatedOrder(t *testing.T) {
	m := newMinecraft(t)
	m.put("2026-12-13-10.log.gz", "c\n")
	m.put("2026-12-13-2.log.gz", "b\n")
	m.put("2026-12-12-30.log.gz", "a\n")
	m.put("2026-12-14-1.log", "d\n")
	m.put("debug.log", "no\n")
	m.put("2026-12-13-3.log.gz.tmp", "no\n")
	m.put("debug-1.log.gz", "no\n")
	m.write("e\n")
	if got := texts(m.back(nil, 10, nil)); !slices.Equal(got, []string{"a", "b", "c", "d", "e"}) {
		t.Errorf("got %q", got)
	}
}

func TestNoLogs(t *testing.T) {
	dir := t.TempDir()
	for _, d := range []string{filepath.Join(dir, "none"), dir} {
		p, err := Before(t.Context(), d, nil, 10)
		if err != nil || len(p.Lines) != 0 || p.Lines == nil || p.Prev != nil || p.Next != (Cursor{}) {
			t.Errorf("%+v, %v", p, err)
		}
		must(t, Search(t.Context(), d, Query{}, func(Line) error { return errors.New("a line") }))
	}
	m := newMinecraft(t) // with an empty latest.log
	if p, err := Before(t.Context(), m.dir, nil, 10); err != nil || len(p.Lines) != 0 || p.Prev != nil {
		t.Errorf("%+v, %v", p, err)
	}
}

// following is a Follow in progress.
type following struct {
	t     *testing.T
	lines chan Line
	stop  context.CancelFunc
	ended chan error
}

func follow(t *testing.T, dir string, from Cursor) *following {
	ctx, cancel := context.WithCancel(context.Background())
	f := &following{t: t, lines: make(chan Line), stop: cancel, ended: make(chan error, 1)}
	go func() {
		f.ended <- FollowUntil(ctx, nil, dir, from, func(l Line) error {
			select {
			case f.lines <- l:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		})
	}()
	t.Cleanup(func() { f.end() })
	return f
}

func (f *following) end() error {
	f.stop()
	select {
	case err := <-f.ended:
		f.ended <- err
		return err
	case <-time.After(patience):
		testutil.Stuck(f.t, "Follow")
		return nil
	}
}

func (f *following) next() Line {
	f.t.Helper()
	select {
	case l := <-f.lines:
		return l
	case err := <-f.ended:
		f.ended <- err
		f.t.Fatal("Follow ended:", err)
	case <-time.After(patience):
		f.t.Fatal("no line")
	}
	return Line{}
}

func (f *following) want(lines ...string) Line {
	f.t.Helper()
	var l Line
	for _, want := range lines {
		if l = f.next(); l.Text != want {
			f.t.Fatalf("got %q, want %q", l.Text, want)
		}
	}
	return l
}

func TestFollowRotation(t *testing.T) {
	m := newMinecraft(t)
	m.say(3)
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	f := follow(t, m.dir, p.Next)
	m.say(2)
	f.want(m.all[3:5]...)
	for range 10 { // enough to renumber them
		from := len(m.all)
		m.say(2)
		m.rotate()
		m.say(1)
		f.want(m.all[from:]...)
	}
	// Nobody reads during several rotations.
	from := len(m.all)
	for range 3 {
		m.say(2)
		m.midnight()
	}
	m.say(1)
	f.want(m.all[from:]...)
}

func TestFollowWaitsForNewline(t *testing.T) {
	m := newMinecraft(t)
	m.say(1)
	f := follow(t, m.dir, Cursor{})
	f.want(m.all[0])
	m.write("ha")
	select {
	case l := <-f.lines:
		t.Fatalf("got %q", l.Text)
	case <-time.After(1200 * time.Millisecond): // also after looking without an event
	}
	if p, err := Before(t.Context(), m.dir, nil, 5); err != nil || len(p.Lines) != 1 || p.Next != p.Lines[0].At {
		t.Errorf("%+v, %v", p, err)
	}
	m.write("lf\n")
	f.want("half")
	// The last line of a server that was killed ends with its file.
	m.write("killed")
	m.rotate()
	at := f.want("killed").At
	m.say(1)
	f.want(m.all[1])
	follow(t, m.dir, at).want(m.all[1])
	if p, err := Before(t.Context(), m.dir, &at, 1); err != nil || !slices.Equal(texts(p.Lines), []string{"killed"}) {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestFollowWaitsForTheFirstLog(t *testing.T) {
	for _, from := range []Cursor{{}, {File: latestLog}} {
		dir := t.TempDir()
		f := follow(t, dir, from)
		must(t, os.Mkdir(filepath.Join(dir, folderName), 0o755))
		must(t, os.WriteFile(filepath.Join(dir, folderName, latestLog), []byte("one\n"), 0o644))
		f.want("one")
	}
}

func TestFollowWithoutEvents(t *testing.T) {
	newWatcher = func() (*fsnotify.Watcher, error) { return nil, syscall.EMFILE }
	t.Cleanup(func() { newWatcher = fsutil.NewWatcher })
	m := newMinecraft(t)
	f := follow(t, m.dir, Cursor{})
	for range 2 {
		m.say(1)
		f.want(m.all[len(m.all)-1])
		m.rotate()
	}
	f.end() // before newWatcher changes
}

// The position of an empty latest.log must survive its rotation, also when it was
// deleted because it was empty.
func TestEmptyLatest(t *testing.T) {
	m := newMinecraft(t)
	m.say(2)
	m.rotate()
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	var opened atomic.Int32
	readerAt = func(f *os.File) io.ReaderAt {
		if filepath.Base(f.Name()) == latestLog {
			opened.Add(1)
		}
		return f
	}
	named := follow(t, m.dir, Cursor{File: latestLog})
	live := follow(t, m.dir, p.Next)
	eventually(t, "both have it open", func() bool { return opened.Load() == 2 })
	m.rotate()
	m.say(1)
	m.midnight()
	m.say(1)
	live.want(m.all[2:]...)
	named.want(m.all[2:]...)
	later := follow(t, m.dir, p.Next)
	later.want(m.all[2:]...)
	for _, f := range []*following{named, live, later} { // before readerAt changes
		f.end()
	}
	readerAt = func(f *os.File) io.ReaderAt { return f }
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(patience); !ok(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("never: %s", what)
		}
	}
}

func wakers() (n int) {
	hubs.Lock()
	defer hubs.Unlock()
	for _, h := range hubs.byDir {
		n += len(h.wakers)
	}
	return n
}

// At each moment of a rotation, every cursor taken before it is still good.
func TestCursorsDuringRotation(t *testing.T) {
	for _, before := range []int{1, 8} { // with eight, the seventh is renumbered
		m := newMinecraft(t)
		for range before - 1 {
			m.say(3)
			m.rotate()
		}
		m.say(3)
		p, err := Before(t.Context(), m.dir, nil, MaxLimit)
		must(t, err)
		kept := p.Lines
		if before == 8 {
			kept = kept[3:] // the first file is deleted
		}
		for i, step := range append([]func(){func() {}}, m.rotation()...) {
			step()
			for j, l := range kept {
				q, err := Before(t.Context(), m.dir, &l.At, 1)
				if err != nil || !slices.Equal(texts(q.Lines), []string{l.Text}) {
					t.Fatalf("%d files, step %d, line %d: %+v, %v", before, i, j, q, err)
				}
				if j+1 < len(kept) {
					f := follow(t, m.dir, l.At)
					f.want(kept[j+1].Text)
					f.end()
				}
			}
			n := 0
			must(t, Search(t.Context(), m.dir, Query{}, func(Line) error { n++; return nil }))
			if n != len(p.Lines) && n != len(kept) {
				t.Fatalf("%d files, step %d: search finds %d lines", before, i, n)
			}
		}
		if before == 8 {
			if _, err := Before(t.Context(), m.dir, &p.Lines[0].At, 1); err != ErrStale {
				t.Errorf("a deleted file: %v", err)
			}
			if err := FollowUntil(t.Context(), nil, m.dir, p.Lines[0].At, nil); err != ErrStale {
				t.Errorf("a deleted file: %v", err)
			}
		}
	}
}

const lastLine = "the end"

// live writes and rotates at random, and then writes lastLine.
func (m *minecraft) live(rng *rand.Rand, rotations int) {
	for range rotations {
		for range rng.IntN(4) {
			m.say(rng.IntN(30))
			if rng.IntN(3) == 0 { // in two parts
				m.count++
				line := fmt.Sprintf("line %d", m.count)
				m.all = append(m.all, line)
				m.write(line[:3])
				time.Sleep(time.Duration(rng.IntN(500)) * time.Microsecond)
				m.write(line[3:] + "\n")
			}
		}
		for _, step := range m.rotation() {
			time.Sleep(time.Duration(rng.IntN(600)) * time.Microsecond)
			step()
		}
		if m.index == 7 || rng.IntN(5) == 0 { // before anything is deleted
			m.day++
			m.index = 0
		}
	}
	m.all = append(m.all, lastLine)
	m.write(lastLine + "\n")
}

func TestFollowRandomRotations(t *testing.T) {
	for range 8 {
		seed := rand.Uint64()
		m := newMinecraft(t)
		var all sync.WaitGroup
		all.Go(func() { m.live(rand.New(rand.NewPCG(seed, 1)), 25) })
		results := make([][]string, 4)
		for i := range results {
			all.Go(func() {
				rng := rand.New(rand.NewPCG(seed, uint64(i)+2))
				var from Cursor
				for end := time.Now().Add(patience); time.Now().Before(end); {
					// They leave and come back at any moment.
					ctx, cancel := context.WithTimeout(t.Context(), time.Duration(1+rng.IntN(60))*time.Millisecond)
					err := FollowUntil(ctx, nil, m.dir, from, func(l Line) error {
						results[i], from = append(results[i], l.Text), l.At
						if l.Text == lastLine {
							return io.EOF
						}
						if rng.IntN(20) == 0 {
							time.Sleep(time.Millisecond)
						}
						return nil
					})
					cancel()
					if err == io.EOF {
						return
					}
					if !errors.Is(err, context.DeadlineExceeded) {
						t.Errorf("seed %d: %v", seed, err)
						return
					}
				}
			})
		}
		all.Wait()
		for _, got := range results {
			if !slices.Equal(got, m.all) {
				t.Fatalf("seed %d: got %d lines, want %d; they differ at %d", seed, len(got), len(m.all), differ(got, m.all))
			}
		}
	}
}

func differ(a, b []string) int {
	for i := range min(len(a), len(b)) {
		if a[i] != b[i] {
			return i
		}
	}
	return min(len(a), len(b))
}

func TestPageRandomRotations(t *testing.T) {
	for range 8 {
		seed := rand.Uint64()
		m := newMinecraft(t)
		m.live(rand.New(rand.NewPCG(seed, 1)), 15)
		want := slices.Clone(m.all)
		first, err := Before(t.Context(), m.dir, nil, 1)
		must(t, err)
		done := make(chan struct{})
		go func() { defer close(done); m.live(rand.New(rand.NewPCG(seed, 2)), 25) }()
		rng := rand.New(rand.NewPCG(seed, 3))
		got := texts(m.back(&first.Next, 1+rng.IntN(20), nil))
		// What is found may be more than what there was, but never less or twice.
		var found []Line
		must(t, Search(t.Context(), m.dir, Query{}, func(l Line) error { found = append(found, l); return nil }))
		<-done
		if !slices.Equal(got, want) {
			t.Fatalf("seed %d: got %d lines, want %d; they differ at %d", seed, len(got), len(want), differ(got, want))
		}
		seen := map[string]int{}
		for _, l := range found {
			seen[l.Text]++
		}
		delete(seen, lastLine) // there can be two
		for _, l := range want {
			if l != lastLine && seen[l] != 1 {
				t.Fatalf("seed %d: %q was found %d times", seed, l, seen[l])
			}
		}
		for l, n := range seen {
			if n != 1 {
				t.Fatalf("seed %d: %q was found %d times", seed, l, n)
			}
		}
	}
}

func TestFileAndItsCompressedCopy(t *testing.T) {
	m := newMinecraft(t)
	m.put("2026-12-13-1.log", "a\nb\n")
	whole := compressed(t, []byte("a\nb\n"))
	for n := range len(whole) + 1 {
		must(t, os.WriteFile(m.path("2026-12-13-1.log.gz"), whole[:n], 0o644))
		if got := texts(m.back(nil, 10, nil)); !slices.Equal(got, []string{"a", "b"}) {
			t.Errorf("%d bytes: got %q", n, got)
		}
	}
}

// A server where nothing happens but the same message every midnight.
func TestIdenticalLogs(t *testing.T) {
	const line = "[00:00:00] [Server thread/INFO]: hi"
	m := newMinecraft(t)
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	first := follow(t, m.dir, p.Next)
	for day := range 4 {
		m.write(line + "\n")
		first.want(line)
		m.midnight()
		n := 0
		must(t, Search(t.Context(), m.dir, Query{}, func(l Line) error { n++; return nil }))
		if n != day+1 {
			t.Errorf("day %d: it finds %d lines", day, n)
		}
	}
	// It is rotated while it is searched.
	m.write(line + "\n")
	n := 0
	must(t, Search(t.Context(), m.dir, Query{}, func(l Line) error {
		if n++; n == 1 {
			m.midnight()
		}
		return nil
	}))
	if n != 5 {
		t.Errorf("it finds %d lines, want 5", n)
	}
	m.write("different\n")
	first.want(line, "different")

	// And they are renumbered meanwhile: the first one is deleted.
	m = newMinecraft(t)
	for range 7 {
		m.write(line + "\n")
		m.rotate()
	}
	m.write(line + "\n")
	n = 0
	must(t, Search(t.Context(), m.dir, Query{}, func(l Line) error {
		if n++; n == 1 {
			m.rotate()
		}
		return nil
	}))
	if n != 7 {
		t.Errorf("it finds %d lines, want 7", n)
	}
}

// A listing made during a rotation does not have the file that was renamed.
func TestRotationDuringAListing(t *testing.T) {
	m := newMinecraft(t)
	m.say(2)
	rotate := func() {
		if m.index < 3 { // more than one listing in a row
			m.rotate()
			m.say(2)
		}
	}
	namesRead = rotate
	t.Cleanup(func() { namesRead = func() {} })
	if got := texts(m.back(nil, 10, nil)); !slices.Equal(got, m.all) {
		t.Errorf("got %q", got)
	}
}

func TestTruncated(t *testing.T) {
	m := newMinecraft(t)
	m.say(5)
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	f := follow(t, m.dir, p.Next)
	m.say(1)
	f.want(m.all[5])
	must(t, m.f.Truncate(0))
	m.write("new\n")
	f.want("new")
	if _, err := Before(t.Context(), m.dir, &p.Next, 1); err != ErrStale {
		t.Errorf("got %v", err)
	}
	m.write("newer\nnewest\n")
	f.want("newer", "newest")
	must(t, m.f.Truncate(int64(len("new\nnewer\n"))))
	time.Sleep(20 * time.Millisecond) // it may or may not see it before the next line
	m.write("x, and more than what there was\n")
	if l := f.next(); !strings.Contains(l.Text, "what there was") && l.Text != "new" {
		t.Errorf("got %q", l.Text)
	}
}

func TestDeletedLatest(t *testing.T) {
	m := newMinecraft(t)
	m.say(1)
	f := follow(t, m.dir, Cursor{})
	f.want(m.all[0])
	must(t, os.Remove(m.path(latestLog)))
	select {
	case err := <-f.ended:
		f.ended <- err
		if err != ErrStale {
			t.Errorf("got %v", err)
		}
	case l := <-f.lines:
		t.Errorf("got %q", l.Text)
	case <-time.After(patience):
		t.Error("it waits")
	}
}

func TestCursorCannotEscape(t *testing.T) {
	m := newMinecraft(t)
	must(t, os.WriteFile(filepath.Join(m.dir, "server.properties"), []byte("rcon.password=x\n"), 0o644))
	m.say(3)
	m.put("2026-12-13-1.log.gz", "one\ntwo\n")
	id := m.back(nil, 10, nil)[4].At.ID
	for _, tt := range []struct {
		c    Cursor
		want error
	}{
		{Cursor{File: "../server.properties"}, ErrCursor},
		{Cursor{File: filepath.Join(m.dir, "server.properties")}, ErrCursor},
		{Cursor{File: "../logs/latest.log"}, ErrCursor},
		{Cursor{File: "latest.log\x00"}, ErrCursor},
		{Cursor{File: "debug.log"}, ErrCursor},
		{Cursor{File: "2026-12-13-1.log.gz\n"}, ErrCursor},
		{Cursor{Offset: 1}, ErrCursor},
		{Cursor{File: latestLog, Offset: -1}, ErrCursor},
		{Cursor{File: latestLog, ID: "x"}, ErrCursor},
		{Cursor{File: latestLog, ID: "9999" + id[strings.Index(id, "."):]}, ErrCursor},
		{Cursor{File: latestLog, ID: id + ".1.1.x"}, ErrCursor},
		{Cursor{File: latestLog, Offset: 1}, ErrStale},
		{Cursor{File: latestLog, Offset: 1 << 40}, ErrStale},
		{Cursor{File: "2026-12-13-1.log.gz", Offset: 1}, ErrStale},
		{Cursor{File: "2026-12-13-1.log.gz", Offset: 100}, ErrStale},
		{Cursor{File: "2026-12-13-2.log.gz"}, ErrStale},
	} {
		if p, err := Before(t.Context(), m.dir, &tt.c, 10); err != tt.want {
			t.Errorf("Before %+v: %+v, %v", tt.c, p, err)
		}
		if err := FollowUntil(t.Context(), nil, m.dir, tt.c, func(l Line) error { return fmt.Errorf("line %q", l.Text) }); err != tt.want {
			t.Errorf("Follow %+v: %v", tt.c, err)
		}
	}
}

func TestOnlyRegularFilesOfTheServer(t *testing.T) {
	m := newMinecraft(t)
	secret := filepath.Join(t.TempDir(), "secret")
	must(t, os.WriteFile(secret, []byte("secret\n"), 0o644))
	must(t, os.Symlink(secret, m.path("2026-12-13-1.log")))
	must(t, os.Mkdir(m.path("2026-12-13-2.log"), 0o755))
	must(t, syscall.Mkfifo(m.path("2026-12-13-3.log"), 0o644))
	m.say(1)
	if got := texts(m.back(nil, 10, nil)); !slices.Equal(got, m.all) {
		t.Errorf("got %q", got)
	}
	// What was listed as a file and then becomes a pipe must not hold anybody.
	fo, err := openFolder(t.Context(), m.dir)
	must(t, err)
	defer fo.close()
	must(t, os.Remove(m.path(latestLog)))
	must(t, syscall.Mkfifo(m.path(latestLog), 0o644))
	if _, err := fo.open(t.Context(), 0); err != errChanged {
		t.Errorf("a pipe: %v", err)
	}

	dir, outside := t.TempDir(), t.TempDir()
	must(t, os.WriteFile(filepath.Join(outside, latestLog), []byte("secret\n"), 0o644))
	must(t, os.Symlink(outside, filepath.Join(dir, folderName)))
	var e *i18n.Error
	if p, err := Before(t.Context(), dir, nil, 10); !errors.As(err, &e) {
		t.Errorf("a folder outside: %+v, %v", p, err)
	}
}

func TestUnreadable(t *testing.T) {
	testutil.NotAsRoot(t)
	m := newMinecraft(t)
	m.put("2026-12-13-1.log.gz", "old\n")
	m.put("2026-12-13-2.log.gz", "no\n")
	must(t, os.Chmod(m.path("2026-12-13-2.log.gz"), 0))
	m.say(1)
	want := []string{"old", "2026-12-13-2.log.gz", m.all[0]}
	for _, limit := range []int{1, 2, 10} {
		if got := texts(m.back(nil, limit, nil)); !slices.Equal(got, want) {
			t.Errorf("got %q", got)
		}
	}
	follow(t, m.dir, Cursor{}).want(want...)
	must(t, os.Chmod(m.path(latestLog), 0))
	if _, err := Before(t.Context(), m.dir, nil, 1); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("got %v", err)
	}
}

func TestDamaged(t *testing.T) {
	const name = "2026-12-13-2.log.gz"
	var content strings.Builder
	var lines []string
	rng := rand.New(rand.NewPCG(1, 2))
	for i := range 5000 {
		lines = append(lines, fmt.Sprintf("%d %x", i, rng.Uint64()))
		content.WriteString(lines[i] + "\n")
	}
	whole := compressed(t, []byte(content.String()))
	flipped := slices.Clone(whole)
	flipped[len(flipped)-6] ^= 1 // the checksum
	for what, data := range map[string][]byte{
		"truncated": whole[:len(whole)/2], "checksum": flipped, "short": whole[:2], "empty": {},
		"not gzip": []byte("plain text\n"), "header": whole[:12],
	} {
		t.Run(what, func(t *testing.T) {
			m := newMinecraft(t)
			m.put("2026-12-13-1.log.gz", "old\n")
			must(t, os.WriteFile(m.path(name), data, 0o644))
			m.say(2)
			all := m.back(nil, MaxLimit, nil)
			got := texts(all)
			if got[0] != "old" || !slices.Equal(got[len(got)-2:], m.all) || got[len(got)-3] != name || all[len(all)-3].Level != Damaged {
				t.Fatalf("got %q ... %q", got[0], got[len(got)-3:])
			}
			readable := got[1 : len(got)-3]
			if what == "truncated" && len(readable) < 1000 || what == "checksum" && len(readable) != 5000 {
				t.Errorf("only %d lines", len(readable))
			}
			for i, l := range readable {
				// The last one can be cut.
				if l != lines[i] && (i < len(readable)-1 || !strings.HasPrefix(lines[i], l)) {
					t.Fatalf("line %d is %q", i, l)
				}
			}
			for _, limit := range []int{1, 2, 3} {
				c, some := (*Cursor)(nil), []string(nil)
				for range 6 {
					p, err := Before(t.Context(), m.dir, c, limit)
					must(t, err)
					some = append(texts(p.Lines), some...)
					if c = p.Prev; c == nil {
						break
					}
				}
				if !slices.Equal(some, got[len(got)-len(some):]) || len(some) < min(6*limit, len(got)) {
					t.Errorf("limit %d: got %q", limit, some)
				}
			}
			follow(t, m.dir, Cursor{}).want(got...)
			// From each side of where it breaks. A position does not tell whether the
			// damage was already shown: if something could be read it is taken as
			// shown, and otherwise it is shown again.
			mark := len(all) - 3
			follow(t, m.dir, all[mark-2+b2i(len(readable) == 0)].At).want(got[mark-1+b2i(len(readable) == 0):]...)
			after := got[mark+1:]
			if len(readable) == 0 {
				after = got[mark:]
			}
			follow(t, m.dir, all[mark].At).want(after...)
			follow(t, m.dir, all[mark-1].At).want(after...)
			follow(t, m.dir, all[mark+1].At).want(got[mark+2:]...)
			var found []string
			must(t, Search(t.Context(), m.dir, Query{Level: "fatal"}, func(l Line) error { found = append(found, l.Text); return nil }))
			if !slices.Equal(found, []string{name}) {
				t.Errorf("found %q", found)
			}
		})
	}
}

func TestLevels(t *testing.T) {
	m := newMinecraft(t)
	m.write("no level\n" +
		"[21:49:28] [Server thread/INFO]: one\n" +
		"[21:49:28] [Worker-Main-2/WARN]: two\n" +
		"java.lang.Error: [21:49:28] [Server thread/INFO]: three\n\tat four\n" +
		"[21:49:28] [a/b #1/ERROR]: five\r\n\n" +
		"[21:49:28] [Server thread/INFO]: <Bob> [21:49:28] [x/ERROR]: six\n")
	want := []string{"", "INFO", "WARN", "WARN", "WARN", "ERROR", "ERROR", "INFO"}
	for range 2 { // and then compressed
		for limit := 1; limit < 10; limit++ {
			got := m.back(nil, limit, nil)
			for i, l := range got {
				if l.Level != want[i] {
					t.Errorf("limit %d: %q is %q, want %q", limit, l.Text, l.Level, want[i])
				}
			}
			if got[5].Text != "[21:49:28] [a/b #1/ERROR]: five" {
				t.Errorf("got %q", got[5].Text)
			}
		}
		all := m.back(nil, 10, nil)
		for i := range len(all) - 1 {
			f := follow(t, m.dir, all[i].At)
			if l := f.next(); l != all[i+1] {
				t.Errorf("got %+v, want %+v", l, all[i+1])
			}
			f.end()
		}
		m.rotate()
	}
}

// A stack trace can be so long that its level is not worth finding.
func TestLevelIsFoundAtABoundedDistance(t *testing.T) {
	m := newMinecraft(t)
	m.write("[21:49:28] [Server thread/ERROR]: x\n" + strings.Repeat("\tat y\n", 10000))
	p, err := Before(t.Context(), m.dir, nil, 1)
	if err != nil || p.Lines[0].Level != "ERROR" {
		t.Errorf("%+v, %v", p, err)
	}
	m.write(strings.Repeat("\tat y\n", 100000))
	p, err = Before(t.Context(), m.dir, nil, 1)
	if err != nil || p.Lines[0].Level != "" {
		t.Errorf("%+v, %v", p, err)
	}
}

func TestLongAndInvalidLines(t *testing.T) {
	m := newMinecraft(t)
	long := strings.Repeat("ñ", maxLine) // twice the limit
	exact := strings.Repeat("x", maxLine)
	m.write("a\n" + long + "\n" + exact + "\n" + exact + "y\n" + "b\xff\xfec\n")
	for range 2 {
		ls := m.back(nil, 2, nil)
		got := texts(ls)
		if len(got) != 5 || got[0] != "a" || got[2] != exact || got[4] != "b\ufffdc" {
			t.Fatalf("%d lines, the last one %q", len(got), got[len(got)-1])
		}
		for _, i := range []int{1, 3} {
			if len(got[i]) > maxLine || len(got[i]) < maxLine-utf8.UTFMax || !utf8.ValidString(got[i]) || !strings.HasSuffix(got[i], ellipsis) {
				t.Errorf("line %d has %d bytes", i, len(got[i]))
			}
		}
		f := follow(t, m.dir, Cursor{})
		f.want(got...)
		f.end()
		m.rotate()
	}
}

// heapDuring returns how much more memory is in use at most while f runs, as seen
// when it calls look.
func heapDuring(f func(look func())) int64 {
	measure := func() int64 {
		runtime.GC()
		var s runtime.MemStats
		runtime.ReadMemStats(&s)
		return int64(s.HeapAlloc)
	}
	before, most := measure(), int64(0)
	f(func() { most = max(most, measure()-before) })
	return most
}

func TestHugeLineIsNotKept(t *testing.T) {
	m := newMinecraft(t)
	must(t, m.f.Truncate(200<<20))
	m.write("\nend\n")
	most := heapDuring(func(look func()) {
		must(t, Follow1(t, m.dir, 2, look))
		p, err := Before(t.Context(), m.dir, nil, 2)
		must(t, err)
		look()
		if len(p.Lines) != 2 || len(p.Lines[0].Text) > maxLine {
			t.Errorf("%d lines", len(p.Lines))
		}
	})
	if most > 4<<20 {
		t.Errorf("it uses %d bytes", most)
	}
}

// Follow1 follows from the start until n lines.
func Follow1(t *testing.T, dir string, n int, each func()) error {
	err := FollowUntil(t.Context(), nil, dir, Cursor{}, func(Line) error {
		each()
		if n--; n == 0 {
			return io.EOF
		}
		return nil
	})
	if err == io.EOF {
		return nil
	}
	return err
}

func TestPageHasALimitedSize(t *testing.T) {
	m := newMinecraft(t)
	for range 2 {
		for i := range 40 {
			m.write(fmt.Sprintf("%d ", i) + strings.Repeat("x", 100<<10) + "\n")
		}
		m.rotate()
	}
	p, err := Before(t.Context(), m.dir, nil, MaxLimit)
	if err != nil || len(p.Lines) != maxPage/maxLine {
		t.Fatalf("%d lines, %v", len(p.Lines), err)
	}
	for i, l := range m.back(nil, MaxLimit, nil) {
		if !strings.HasPrefix(l.Text, fmt.Sprintf("%d x", i%40)) {
			t.Fatalf("line %d is %q", i, l.Text[:10])
		}
	}
	if len(m.back(nil, MaxLimit, nil)) != 80 {
		t.Error("lines are missing")
	}
}

func TestLimits(t *testing.T) {
	m := newMinecraft(t)
	m.say(MaxLimit + 5)
	for limit, want := range map[int]int{MaxLimit + 3: MaxLimit, 0: 1, -1: 1} {
		if p, err := Before(t.Context(), m.dir, nil, limit); err != nil || len(p.Lines) != want {
			t.Errorf("limit %d: %d lines, %v", limit, len(p.Lines), err)
		}
	}
}

func TestSearch(t *testing.T) {
	m := newMinecraft(t)
	m.write("[1] x\n[21:49:28] [Server thread/WARN]: old ÑU\n\tat old\n")
	m.rotate()
	m.write("[21:49:28] [Server thread/INFO]: ñu\n[21:49:28] [Server thread/ERROR]: new\n\tat ñu\nunfinished ñu")
	for _, tt := range []struct {
		q    Query
		want []string
	}{
		{Query{Text: "Ñu"}, []string{"[21:49:28] [Server thread/INFO]: ñu", "\tat ñu", "[21:49:28] [Server thread/WARN]: old ÑU"}},
		{Query{Level: "warn"}, []string{"[21:49:28] [Server thread/ERROR]: new", "\tat ñu", "[21:49:28] [Server thread/WARN]: old ÑU", "\tat old"}},
		{Query{Level: "ERROR", Text: "ñu"}, []string{"\tat ñu"}},
		{Query{Text: "nothing"}, nil},
	} {
		var got []Line
		must(t, Search(t.Context(), m.dir, tt.q, func(l Line) error { got = append(got, l); return nil }))
		if !slices.Equal(texts(got), tt.want) && len(got)+len(tt.want) > 0 {
			t.Errorf("%+v: got %q", tt.q, texts(got))
		}
		for _, l := range got {
			if p, err := Before(t.Context(), m.dir, &l.At, 1); err != nil || !reflect.DeepEqual(p.Lines, []Line{l}) {
				t.Errorf("there is another line at %+v: %+v, %v", l.At, p, err)
			}
		}
	}
	for _, q := range []Query{{Level: "loud"}, {Level: Damaged}, {Text: strings.Repeat("x", maxQuery+1)}} {
		var e *i18n.Error
		if err := Search(t.Context(), m.dir, q, nil); !errors.As(err, &e) {
			t.Errorf("%v: %v", q.Level, err)
		}
	}
}

func TestSearchEndsWhileMinecraftWrites(t *testing.T) {
	m := newMinecraft(t)
	m.say(2000) // more than what is read at once
	n := 0
	err := Search(t.Context(), m.dir, Query{}, func(Line) error {
		m.say(100)
		if n++; n > 10000 {
			return errors.New("it does not end")
		}
		return nil
	})
	if err != nil || n != 2000 {
		t.Errorf("%d lines, %v", n, err)
	}
}

func TestSearchCancels(t *testing.T) {
	m := newMinecraft(t)
	must(t, m.f.Truncate(64<<30)) // a single line that takes minutes
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	var reads atomic.Int64
	readerAt = func(f *os.File) io.ReaderAt { return counter{f, &reads} }
	t.Cleanup(func() { readerAt = func(f *os.File) io.ReaderAt { return f } })
	go func() { ended <- Search(ctx, m.dir, Query{Text: "x"}, func(Line) error { return nil }) }()
	eventually(t, "it reads", func() bool { return reads.Load() > 1<<20 })
	cancel()
	select { // see cancelled
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Error("it goes on after the cancel")
	}
}

func TestManyFollowers(t *testing.T) {
	m := newMinecraft(t)
	m.say(1)
	goroutines := runtime.NumGoroutine()
	var fs []*following
	for range 300 { // Linux allows 128 watchers to each account
		fs = append(fs, follow(t, m.dir, Cursor{}))
	}
	for _, f := range fs {
		f.want(m.all[0])
	}
	if n := wakers(); n != len(fs) {
		t.Errorf("%d followers share the watcher", n)
	}
	m.say(1)
	m.rotate()
	m.say(1)
	for _, f := range fs {
		f.want(m.all[1:]...)
	}
	for _, f := range fs {
		f.stop()
	}
	for _, f := range fs {
		start := time.Now()
		if err := f.end(); err != context.Canceled || time.Since(start) > 5*time.Second {
			t.Errorf("%v after %v", err, time.Since(start))
		}
	}
	if len(hubs.byDir) != 0 {
		t.Error("there is still a watcher")
	}
	eventually(t, "no goroutine is left", func() bool { return runtime.NumGoroutine() <= goroutines })
}

func TestNoFileIsLeftOpen(t *testing.T) {
	open := func() int {
		for _, dir := range []string{"/proc/self/fd", "/dev/fd"} {
			if es, err := os.ReadDir(dir); err == nil {
				return len(es)
			}
		}
		t.Skip("cannot count them")
		return 0
	}
	m := newMinecraft(t)
	m.say(3)
	m.rotate()
	m.put("2026-12-01-0.log.gz", "")
	must(t, os.WriteFile(m.path("2026-12-01-5.log.gz"), []byte("x"), 0o644))
	m.say(3)
	before := open()
	for range 5 {
		all := m.back(nil, 2, nil)
		f := follow(t, m.dir, Cursor{})
		f.want(texts(all)...)
		f.end()
		must(t, Search(t.Context(), m.dir, Query{}, func(Line) error { return nil }))
		bad := all[0].At
		bad.Offset++
		if _, err := Before(t.Context(), m.dir, &bad, 1); err == nil {
			t.Error("no error")
		}
		if err := FollowUntil(t.Context(), nil, m.dir, bad, nil); err == nil {
			t.Error("no error")
		}
	}
	eventually(t, "the files are closed", func() bool { return open() <= before })
}

func TestFilesUntouched(t *testing.T) {
	m := newMinecraft(t)
	m.say(5)
	m.rotate()
	m.say(5)
	m.put("2026-12-01-5.log", "x\ny")
	must(t, os.WriteFile(m.path("2026-12-02-1.log.gz"), []byte("damaged"), 0o644))
	old := time.Now().Add(-time.Hour)
	state := func() map[string]string {
		all := map[string]string{}
		es, err := os.ReadDir(m.logs)
		must(t, err)
		for _, e := range es {
			info, err := e.Info()
			must(t, err)
			data, err := os.ReadFile(m.path(e.Name()))
			must(t, err)
			all[e.Name()] = fmt.Sprint(info.ModTime(), info.Mode(), string(data))
		}
		return all
	}
	for name := range state() {
		must(t, os.Chtimes(m.path(name), old, old))
	}
	before := state()
	all := m.back(nil, 2, nil)
	follow(t, m.dir, Cursor{}).want(texts(all)...)
	must(t, Search(t.Context(), m.dir, Query{Text: "line"}, func(Line) error { return nil }))
	if after := state(); !maps.Equal(after, before) {
		t.Errorf("got %v\nwant %v", after, before)
	}
}

func TestSanitize(t *testing.T) {
	for in, want := range map[string]string{
		"\x1b[2Jhola":      "hola",
		"\x1b]0;x\x07hola": "hola",
		"a\rb":             "ab",
		"a\xffb":           "a\ufffdb",
		"áéñ 👩‍👩‍👧 ❤️ 日本":                                           "áéñ 👩‍👩‍👧 ❤️ 日本",
		"\x1b[1;31mred\x1b[0m":                                      "red",
		"\x1b[38:2::1:2:3mx":                                        "x",
		"\x1b]8;;http://x\x1b\\link\x1b]8;;\x1b\\":                  "link",
		"\x1b]0;never ends":                                         "",
		"a\u034fb\u115fc\u1160d\u17b4e\u17b5f\u3164g\uffa0h\u2800i": "abcdefghi",
		"a\x1b[12":                      "a",
		"a\x1b":                         "a",
		"\x1bP1$qx\x1b\\a":              "a",
		"\x1b_x\x07y\x1b\\a":            "a",
		"\x1b^x\x1b\\a\x1bXy\x1b\\b":    "ab",
		"\u009b2Ja":                     "a",
		"\u009d0;x\u009ca":              "a",
		"\u0090x\u009ca\u0085b":         "ab",
		"\x1b(Ba\x1bcb\x1b7c":           "abc",
		"\x1b[2\rJa":                    "a",
		"\x1b\x1b[2Ja":                  "a",
		"\x1b[\x1b[2Ja":                 "a",
		"\x1b]0;x\x1b[2Ja":              "a",
		"\x1b]0;x\x18a":                 "a",
		"\x1b[3ñ":                       "ñ",
		"a\u202eb\u2066c\u200bd\ufeffe": "abcde",
		"a\u2028b\nc\x00d\x7f":          "abcd",
		"\tat x":                        "    at x",
		"\x9b2Ja":                       "\ufffd2Ja",
		"":                              "",
	} {
		if got := Sanitize(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func FuzzSanitize(f *testing.F) {
	f.Add("\x1b[2Jhola\u009d0;\x1b")
	f.Fuzz(func(t *testing.T, s string) {
		got := Sanitize(s)
		if !utf8.ValidString(got) || strings.ContainsFunc(got, func(r rune) bool { return r < 0x20 || r >= 0x7f && r < 0xa0 }) || Sanitize(got) != got {
			t.Errorf("%q gives %q", s, got)
		}
	})
}

// A log that cannot be read is said in the words of the person, never of the system.
func TestAnUnreadableLogSaysNoSystemText(t *testing.T) {
	cause := &fs.PathError{Op: "open", Path: "/var/lib/mcsctl/minecraft/logs/latest.log", Err: syscall.EACCES}
	err := unreadable("latest.log", cause)
	var e *i18n.Error
	if !errors.As(err, &e) || e.Msg.Key != "logs.unreadable" || !slices.Equal(e.Msg.Args, []string{"latest.log", "os.permission"}) {
		t.Fatalf("got %+v", err)
	}
	if text := i18n.New("es").M(e.Msg); text != "no se puede leer el log latest.log: permiso denegado" {
		t.Errorf("got %q", text)
	}
	if !errors.Is(err, syscall.EACCES) {
		t.Error("the cause is lost")
	}
}

func TestLevelOfAnyLevel(t *testing.T) {
	for line, want := range map[string]string{
		"[12:00:01] [Server thread/NOTICE]: x":    "NOTICE",
		"[12:00:01] [Server thread/INFO]: x\r\n":  "INFO",
		"[12:00:01 WARN]: x":                      "WARN",
		"garbage":                                 "",
		"\tat net.minecraft.Main.main(Main.java)": "",
	} {
		if got := levelOf([]byte(line)); got != want {
			t.Errorf("levelOf(%q) = %q, want %q", line, got, want)
		}
	}
}

// A folder that changes at every listing ends in ErrBusy, not in a wait.
func TestChangingFolderIsBusy(t *testing.T) {
	m := newMinecraft(t)
	m.say(1)
	n := 0
	namesRead = func() {
		n++
		must(t, os.WriteFile(m.path("2026-12-13-"+strconv.Itoa(n)+".log"), nil, 0o644))
	}
	t.Cleanup(func() { namesRead = func() {} })
	if _, err := Before(t.Context(), m.dir, nil, 1); err != ErrBusy {
		t.Errorf("got %v", err)
	}
}

// A listing of a folder that keeps changing ends with its context.
func TestListingGivesUpWithItsContext(t *testing.T) {
	m := newMinecraft(t)
	m.say(1)
	ctx, cancel := context.WithCancel(t.Context())
	n := 0
	namesRead = func() {
		if n++; n == 3 {
			cancel()
		}
		must(t, os.WriteFile(m.path("2026-12-13-"+strconv.Itoa(n)+".log"), nil, 0o644))
	}
	t.Cleanup(func() { namesRead = func() {} })
	if _, err := Before(ctx, m.dir, nil, 1); !errors.Is(err, context.Canceled) {
		t.Errorf("got %v", err)
	}
}
