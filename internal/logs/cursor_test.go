// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/testutil"
)

// starts are what several logs can have in common. Their lines have a time but no
// date, so two starts at the same time can be equal.
var starts = map[string]struct {
	start []string
	whole bool // there is nothing else
}{
	"short": {start: []string{"[04:00:00] [main/INFO]: Loading Minecraft"}},
	"long":  {start: []string{"[04:00:00] [main/INFO]: Loading mods:" + strings.Repeat(" mod", 1500), "[04:00:01] [main/INFO]: next"}},
	"whole": {start: []string{"[00:00:00] [main/INFO]: hi", "[00:00:00] [main/INFO]: bye"}, whole: true},
	"whole and long": {start: []string{"[00:00:00] [main/INFO]: hi" + strings.Repeat(" mod", 1500), "[00:00:00] [main/INFO]: bye"},
		whole: true},
}

// issued is a cursor and how many lines there are before it.
type issued struct {
	c Cursor
	n int
}

// check reads everything before and after a cursor.
func (m *minecraft) check(what string, i issued) {
	m.t.Helper()
	if i.n <= m.gone {
		return // its file is not there, or nothing before it is
	}
	if got, want := texts(m.back(&i.c, 1000, nil)), m.all[m.gone:i.n]; !slices.Equal(got, want) {
		m.t.Fatalf("%s: before %d of %d, %+v: got %d lines, want %d", what, i.n, len(m.all), i.c, len(got), len(want))
	}
	n := i.n
	if n == len(m.all) {
		return
	}
	err := FollowUntil(m.t.Context(), nil, m.dir, i.c, func(l Line) error {
		if l.Text != m.all[n] {
			return fmt.Errorf("line %d is %.60q", n, l.Text)
		}
		if n++; n == len(m.all) {
			return io.EOF
		}
		return nil
	})
	if err != io.EOF {
		m.t.Fatalf("%s: after %d of %d, %+v: %v", what, i.n, len(m.all), i.c, err)
	}
}

// Cursors are issued and used at every moment while logs that look alike rotate.
func TestCursorsOfSimilarLogs(t *testing.T) {
	for name, common := range starts {
		for _, daily := range []bool{true, false} { // without it they are renumbered
			t.Run(fmt.Sprintf("%s, daily %v", name, daily), func(t *testing.T) {
				t.Parallel()
				m := newMinecraft(t)
				rng := rand.New(rand.NewPCG(1, 2))
				var old []issued
				look := func(what string) {
					t.Helper()
					all := m.back(nil, 1000, nil)
					if !slices.Equal(texts(all), m.all[m.gone:]) {
						t.Fatalf("%s: got %d lines, want %d", what, len(all), len(m.all)-m.gone)
					}
					for i, l := range all {
						old = append(old, issued{l.At, m.gone + i + 1})
					}
					for range 12 {
						m.check(what, old[rng.IntN(len(old))])
					}
					for _, i := range old[len(old)-min(3, len(old)):] {
						m.check(what+", new", i)
					}
				}
				for day := range 10 {
					for _, l := range common.start {
						m.line(l)
						look(fmt.Sprintf("%d, writing", day))
					}
					if !common.whole {
						m.line(fmt.Sprintf("only in %d", day), "[04:00:02] [main/INFO]: last")
						look(fmt.Sprintf("%d, written", day))
					}
					for i, step := range m.rotation() {
						step()
						look(fmt.Sprintf("%d, step %d", day, i))
					}
					if daily {
						m.day++
						m.index, m.sizes = 0, nil
					}
				}
			})
		}
	}
}

// What is after the part that is hashed at the start also counts.
func TestCursorIsTiedToItsPosition(t *testing.T) {
	m := newMinecraft(t)
	start := strings.Repeat("x", 5000)
	m.line(start, "one", "two")
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	must(t, os.Remove(m.path(latestLog)))
	m.create()
	m.line(start, "new", "two")
	if p, err := Before(t.Context(), m.dir, &p.Next, 1); err != ErrStale {
		t.Errorf("got %+v, %v", p, err)
	}
	if err := FollowUntil(t.Context(), nil, m.dir, p.Next, nil); err != ErrStale {
		t.Errorf("got %v", err)
	}
}

// The start of the file counts too.
func TestCursorIsTiedToItsStart(t *testing.T) {
	m := newMinecraft(t)
	m.line("one", strings.Repeat("x", 1000))
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	must(t, os.Remove(m.path(latestLog)))
	m.create()
	m.line("two", strings.Repeat("x", 1000))
	if p, err := Before(t.Context(), m.dir, &p.Next, 1); err != ErrStale {
		t.Errorf("got %+v, %v", p, err)
	}
}

// endless writes a .gz of equal lines that would take minutes to read: the same
// compressed part many times over, which gzip reads as one stream.
func (m *minecraft) endless(name string) (lines int) {
	m.t.Helper()
	part := compressed(m.t, []byte(strings.Repeat(sameLine, linesInPart)))
	f, err := os.Create(m.path(name))
	must(m.t, err)
	defer f.Close()
	_, err = f.Write(bytes.Repeat(part, parts))
	must(m.t, err)
	return linesInPart * parts
}

const (
	sameLine    = "[12:00:00] [x/INFO]: y\n"
	linesInPart = 1_000_000
	parts       = 1000 // 23 GB of text
)

// cancelled checks that f stops soon after its context is cancelled. Soon is two
// seconds, which a loaded machine can take for a moment, but f would go on for far
// longer, and the check is between every few thousand lines.
func cancelled(t *testing.T, what string, f func(context.Context) error) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	var asked atomic.Int64
	go func() { ended <- f(asking{ctx, &asked}) }()
	eventually(t, what+" reads", func() bool { return asked.Load() >= reading || len(ended) > 0 })
	start := time.Now()
	cancel()
	select {
	case err := <-ended:
		if !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v after %v", what, err, time.Since(start))
		}
	case <-time.After(2 * time.Second):
		t.Errorf("%s: it goes on after the cancel", what) // and it is left behind
	}
}

// reading is how many times f asks its context by the time it is some blocks into the
// file: it asks four or five times before it begins.
const reading = 10

// asking counts how often its context is asked whether it ended, which the logs do
// before each block they read.
type asking struct {
	context.Context
	n *atomic.Int64
}

func (c asking) Err() error { c.n.Add(1); return c.Context.Err() }

func TestCancelInACompressedFile(t *testing.T) {
	m := newMinecraft(t)
	n := m.endless("2026-12-13-1.log.gz")
	cancelled(t, "Search", func(ctx context.Context) error {
		return Search(ctx, m.dir, Query{Text: "z"}, func(Line) error { return nil })
	})
	cancelled(t, "Before", func(ctx context.Context) error { _, err := Before(ctx, m.dir, nil, 10); return err })
	huge := newMinecraft(t)
	must(t, huge.f.Truncate(64<<30)) // a line without an end, which takes no space
	cancelled(t, "Before in a huge line", func(ctx context.Context) error { _, err := Before(ctx, huge.dir, nil, 10); return err })
	cancelled(t, "Matching", func(ctx context.Context) error {
		_, err := Matching(ctx, m.dir, nil, Query{Text: "z"}, 10)
		return err
	})
	cancelled(t, "Follow", func(ctx context.Context) error {
		at := int64(len(sameLine) * (n - 1))
		return FollowUntil(ctx, nil, m.dir, Cursor{File: "2026-12-13-1.log.gz", Offset: at}, func(Line) error { return nil })
	})
}

// bytesRead returns how much f reads from files that are not compressed.
func bytesRead(t *testing.T, f func()) int64 {
	t.Helper()
	var n atomic.Int64
	readerAt = func(f *os.File) io.ReaderAt { return counter{f, &n} }
	defer func() { readerAt = func(f *os.File) io.ReaderAt { return f } }()
	f()
	return n.Load()
}

func TestPageBudgetLimitsWhatIsRead(t *testing.T) {
	m := newMinecraft(t)
	m.write(strings.Repeat(strings.Repeat("x", 50<<10)+"\n", 1000))
	n := bytesRead(t, func() {
		if p, err := Before(t.Context(), m.dir, nil, MaxLimit); err != nil || len(p.Lines) != 20 {
			t.Errorf("%d lines, %v", len(p.Lines), err)
		}
	})
	if n > 3*maxPage {
		t.Errorf("it reads %d bytes", n)
	}
}

func TestMatching(t *testing.T) {
	m := newMinecraft(t)
	var want []string
	for i := range 4 {
		for j := range 3000 { // several blocks
			if j%700 == 0 {
				want = append(want, fmt.Sprintf("[12:00:00] [x/WARN]: %d %d", i, j), "\tat y")
				m.line(want[len(want)-2:]...)
			}
			m.line(fmt.Sprintf("[12:00:00] [x/INFO]: %0500d", j))
		}
		if i < 3 {
			m.rotate()
		}
	}
	q := Query{Level: "warn"}
	for _, limit := range []int{1, 2, 3, 7, 10, 1000} {
		var got []string
		var c *Cursor
		for first := true; first || c != nil; first = false {
			p, err := Matching(t.Context(), m.dir, c, q, limit)
			must(t, err)
			if first {
				end, err := Before(t.Context(), m.dir, nil, 1)
				if err != nil || p.Next != end.Next {
					t.Errorf("it ends at %+v, want %+v, %v", p.Next, end.Next, err)
				}
			}
			if len(p.Lines) > limit {
				t.Errorf("%d lines", len(p.Lines))
			}
			got, c = append(texts(p.Lines), got...), p.Prev
		}
		if !slices.Equal(got, want) {
			t.Errorf("limit %d: got %d lines, want %d", limit, len(got), len(want))
		}
	}
	if n := bytesRead(t, func() {
		p, err := Matching(t.Context(), m.dir, nil, q, 1)
		must(t, err)
		if len(p.Lines) != 1 {
			t.Error("no line")
		}
	}); n > 5*maxPage/2 {
		t.Errorf("it reads %d bytes", n)
	}
	if _, err := Matching(t.Context(), m.dir, nil, Query{Level: "x"}, 1); err == nil {
		t.Error("no error")
	}
}

// Minecraft was killed while it compressed the third file, so it left both, and
// Log4j renumbers only the .gz: see getEligibleFiles and purgeAscending.
func TestLogLeftByAKillAndRenumbered(t *testing.T) {
	for renumbered := range 4 {
		m := newMinecraft(t)
		at := time.Now().Add(-time.Hour)
		put := func(n, index int, ext string) {
			name := fmt.Sprintf("2026-12-13-%d.log%s", index, ext)
			m.put(name, fmt.Sprintf("file %d\n", n))
			must(t, os.Chtimes(m.path(name), at, at.Add(time.Duration(n)*time.Minute)))
		}
		var want []string
		for n := 1; n <= 7; n++ {
			if n == 3 {
				put(n, n, "")
				want = append(want, "file 3")
			} else if n > renumbered {
				put(n, n-renumbered, ".gz")
				want = append(want, fmt.Sprintf("file %d", n))
			}
		}
		if got := texts(m.back(nil, 2, nil)); !slices.Equal(got, want) {
			t.Errorf("renumbered %d times: got %q, want %q", renumbered, got, want)
		}
		var got []string
		err := FollowUntil(t.Context(), nil, m.dir, Cursor{}, func(l Line) error {
			if got = append(got, l.Text); len(got) == len(want) {
				return io.EOF
			}
			return nil
		})
		if err != io.EOF || !slices.Equal(got, want) {
			t.Errorf("renumbered %d times: follow gives %q, %v", renumbered, got, err)
		}
	}
}

// FollowUntil gives everything that is written before stop.
func TestFollowUntil(t *testing.T) {
	fastest := patience
	defer func() {
		if fastest > lookEvery/2 {
			t.Errorf("it takes at least %v to end", fastest)
		}
	}()
	for range 20 {
		m := newMinecraft(t)
		stop, ended := make(chan struct{}), make(chan error, 1)
		var got []string
		var given atomic.Int32
		go func() {
			ended <- FollowUntil(t.Context(), stop, m.dir, Cursor{}, func(l Line) error {
				got = append(got, l.Text)
				given.Add(1)
				return nil
			})
		}()
		m.say(100)
		m.rotate()
		m.say(100)
		eventually(t, "it waits for more", func() bool { return int(given.Load()) == len(m.all) })
		start := time.Now()
		close(stop)
		select {
		case err := <-ended:
			fastest = min(fastest, time.Since(start))
			if err != nil || !slices.Equal(got, m.all) {
				t.Fatalf("%d lines, %v", len(got), err)
			}
		case <-time.After(patience):
			testutil.Stuck(t, "Follow")
		}
	}
}

// A stop that is already closed still gives the lines that are there.
func TestFollowUntilStopped(t *testing.T) {
	m := newMinecraft(t)
	m.say(100)
	m.rotate()
	m.say(100)
	stop := make(chan struct{})
	close(stop)
	var got []string
	err := FollowUntil(t.Context(), stop, m.dir, Cursor{}, func(l Line) error { got = append(got, l.Text); return nil })
	if err != nil || !slices.Equal(got, m.all) {
		t.Errorf("%d lines of %d, %v", len(got), len(m.all), err)
	}
}

// sameTime is what a copy of the server can do to its files.
func (m *minecraft) sameTime() {
	es, err := os.ReadDir(m.logs)
	must(m.t, err)
	at := time.Unix(1_700_000_000, 0)
	for _, e := range es {
		must(m.t, os.Chtimes(m.path(e.Name()), at, at))
	}
}

// Equal logs are told apart by the file before when their times say nothing.
func TestCursorsOfEqualLogsWithoutTimes(t *testing.T) {
	m := newMinecraft(t)
	var old []issued
	look := func(what string) {
		t.Helper()
		m.sameTime()
		for i, l := range m.back(nil, 1000, nil) {
			old = append(old, issued{l.At, i + 1})
		}
		for _, i := range old[max(0, len(old)-30):] { // of the last steps, in every file
			m.check(what, i)
		}
	}
	for start := range 7 {
		m.line("[00:00:00] [main/INFO]: hi")
		look(fmt.Sprintf("%d, written", start))
		for i, step := range m.rotation() {
			step()
			look(fmt.Sprintf("%d, step %d", start, i))
		}
	}
}

// If the file before has changed too, what is left is the inode.
func TestCursorOfTheSameInode(t *testing.T) {
	m := newMinecraft(t)
	m.put("2026-12-13-1.log.gz", "same\n")
	m.put("2026-12-13-2.log.gz", "same\n")
	m.put("2026-12-13-3.log", "other\n")
	m.write("same\n")
	m.sameTime()
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	must(t, os.Remove(m.path("2026-12-13-1.log.gz")))
	must(t, os.Rename(m.path("2026-12-13-2.log.gz"), m.path("2026-12-13-1.log.gz")))
	must(t, os.Remove(m.path("2026-12-13-3.log")))
	m.put("2026-12-13-2.log.gz", "other\n")
	must(t, os.Rename(m.path(latestLog), m.path("2026-12-13-3.log")))
	m.put(latestLog, "new\n")
	m.sameTime()
	follow(t, m.dir, p.Next).want("new")
}

// And if it was compressed as well, the name of the one before.
func TestCursorAfterTheFileBeforeIsCompressed(t *testing.T) {
	m := newMinecraft(t)
	m.put("2026-12-13-1.log.gz", "same\n")
	m.put("2026-12-13-2.log", "other\n")
	m.write("same\n")
	m.sameTime()
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	must(t, os.Remove(m.path("2026-12-13-2.log")))
	m.put("2026-12-13-2.log.gz", "other\n")
	must(t, os.Remove(m.path(latestLog)))
	m.put("2026-12-13-3.log.gz", "same\n")
	m.put(latestLog, "new\n")
	m.sameTime()
	follow(t, m.dir, p.Next).want("new")
}

// Linux gives the inode of a deleted file to a new one.
func TestCursorWhenItsInodeIsReused(t *testing.T) {
	for _, name := range []string{latestLog, "2026-12-13-3.log"} {
		m := newMinecraft(t)
		m.put("2026-12-13-1.log", "same\n")
		m.sameTime()
		p, err := Matching(t.Context(), m.dir, nil, Query{Text: "same"}, 1)
		must(t, err)
		must(t, os.Rename(m.path("2026-12-13-1.log"), m.path(name)))
		m.put("2026-12-13-1.log.gz", "same\n")
		m.put("2026-12-13-2.log.gz", "other\n")
		m.sameTime()
		follow(t, m.dir, p.Lines[0].At).want("other", "same")
	}
}

// The inode of a cursor of latest.log went to a newer log that looks the same, while
// the file it was about is still there, compressed after the cursor was made.
func TestCursorWhoseInodeWentToANewerLog(t *testing.T) {
	m := newMinecraft(t)
	at := func(name string, second int64) {
		t.Helper()
		when := time.Unix(1_700_000_000+second, 0)
		must(t, os.Chtimes(m.path(name), when, when))
	}
	m.put("2026-12-13-1.log.gz", "same\n")
	at("2026-12-13-1.log.gz", 0)
	m.write("same\n")
	at(latestLog, 1)
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	// Rotated and compressed; the first one is deleted and the rest renumbered.
	m.put("2026-12-13-2.log.gz", "same\n")
	at("2026-12-13-2.log.gz", 2)
	must(t, os.Remove(m.path(latestLog)))
	must(t, os.Remove(m.path("2026-12-13-1.log.gz")))
	must(t, os.Rename(m.path("2026-12-13-2.log.gz"), m.path("2026-12-13-1.log.gz")))
	m.create()
	m.write("same\nnew\n")
	at(latestLog, 3)
	// Linux gave it the inode of the first latest.log.
	id, ok := parseIdentity(p.Next.ID)
	if !ok {
		t.Fatalf("cursor %+v", p.Next)
	}
	info, err := os.Stat(m.path(latestLog))
	must(t, err)
	id.own.inode = entry{info: info}.mark().inode
	c := p.Next
	c.ID = id.String()
	follow(t, m.dir, c).want("same", "new")
}

// A new latest.log can get the inode of the one that a cursor is about, once that was
// rotated and deleted. Then the file before it is not the one that was before.
func TestCursorWhenLatestGetsItsInodeAgain(t *testing.T) {
	m := newMinecraft(t)
	m.put("2026-12-13-1.log.gz", "before\n")
	m.write("same\n")
	p, err := Before(t.Context(), m.dir, nil, 1)
	must(t, err)
	// It is rotated, and the oldest one goes: its content is in 1.log.gz now.
	m.put("2026-12-13-2.log.gz", "same\n")
	must(t, os.Remove(m.path("2026-12-13-1.log.gz")))
	must(t, os.Rename(m.path("2026-12-13-2.log.gz"), m.path("2026-12-13-1.log.gz")))
	// The new latest.log, with the same inode and the same start.
	m.write("new\n")
	follow(t, m.dir, p.Next).want("same", "new")
}

// The file that was being read is gone, and the new one is not it.
func TestFollowALogReplacedByAnEqualOne(t *testing.T) {
	m := newMinecraft(t)
	m.line("same")
	f := follow(t, m.dir, Cursor{})
	f.want("same")
	must(t, os.Remove(m.path(latestLog)))
	m.create()
	m.write("same\n")
	select {
	case err := <-f.ended:
		if f.ended <- err; err != ErrStale {
			t.Errorf("got %v", err)
		}
	case <-time.After(patience):
		t.Error("it waits")
	}
}

func TestEmptyFileAtTheStart(t *testing.T) {
	m := newMinecraft(t)
	m.put("2026-12-13-1.log", "")
	m.put("2026-12-13-2.log", "one\n")
	if p, err := Before(t.Context(), m.dir, nil, 1); err != nil || len(p.Lines) != 1 || p.Prev != nil {
		t.Errorf("got %+v, %v", p, err)
	}
}

// A complete .gz that is only like the start of the .log is another log.
func TestLogThatGoesOnAfterItsCompressedCopy(t *testing.T) {
	m := newMinecraft(t)
	m.put("2026-12-13-1.log.gz", "one\n")
	m.put("2026-12-13-1.log", "one\ntwo\n")
	got := texts(m.back(nil, 10, nil))
	slices.Sort(got)
	if want := []string{"one", "one", "two"}; !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// The long lines leave the page while the short ones come in.
func TestPageOfLongAndShortLinesInACompressedFile(t *testing.T) {
	m := newMinecraft(t)
	var want []string
	for i := range 40 {
		want = append(want, fmt.Sprint(i, strings.Repeat("x", 60<<10)))
	}
	for i := range 500 {
		want = append(want, fmt.Sprint("short ", i))
	}
	m.put("2026-12-13-1.log.gz", strings.Join(want, "\n")+"\n")
	if got := texts(m.back(nil, MaxLimit, nil)); !slices.Equal(got, want) {
		t.Errorf("got %d lines, want %d", len(got), len(want))
	}
}
