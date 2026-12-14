// Package logs reads the logs that Minecraft writes, without changing or copying
// them. It only reads what is asked for and keeps nothing.
//
// The dir of its functions is the folder of the server.
package logs

import (
	"bytes"
	"errors"
	"io"
	"slices"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

const (
	// MaxLimit is the most lines that a page can have.
	MaxLimit = 1000
	// maxPage is how many bytes of the files a page can take, unless it is only one
	// line.
	maxPage = 1 << 20
)

// Damaged is the Level of a line that is not in the logs: it says that the rest of
// the file named in Text cannot be read.
const Damaged = "DAMAGED"

// Cursor is a position between two lines. The zero value is the one before all the
// logs.
type Cursor struct {
	File   string `json:"file"` // a base name inside logs/
	Offset int64  `json:"offset"`
	// ID identifies the content of the file, because Minecraft renames them.
	// Without it, File is taken as it is.
	ID string `json:"id,omitempty"`
}

// Line is a line of the logs. At is the position just after it, so it serves to go
// on from there. A line that does not say its level has the one before.
type Line struct {
	Text  string `json:"text"`
	Level string `json:"level"` // as Minecraft writes it, or Damaged; empty if unknown
	At    Cursor `json:"at"`
	By    string `json:"by,omitempty"` // Linux account, only on live "sent by" lines
}

// Page is some consecutive lines, the oldest first. Prev is where the page before
// ends, nil if there is nothing else. Next is where this one does.
type Page struct {
	Lines []Line  `json:"lines"`
	Prev  *Cursor `json:"prev"`
	Next  Cursor  `json:"next"`
}

// Error is a failure with a translation.
type Error struct {
	Msg i18n.Message
	Err error // may be nil
}

func (e *Error) Error() string         { return i18n.New("en").M(e.Msg) }
func (e *Error) Message() i18n.Message { return e.Msg }
func (e *Error) Unwrap() error         { return e.Err }

var (
	// ErrStale means that the content that a cursor was about is not there, or that
	// it cannot be told which one it is.
	ErrStale error = &Error{Msg: i18n.Message{Key: "logs.stale"}}
	// ErrCursor means that a cursor was not made by this package.
	ErrCursor error = &Error{Msg: i18n.Message{Key: "logs.bad_cursor"}}
	ErrBusy   error = &Error{Msg: i18n.Message{Key: "logs.busy"}}
)

func unreadable(name string, err error) error {
	return &Error{Msg: i18n.Message{Key: "logs.unreadable", Args: []string{name, err.Error()}}, Err: err}
}

func (c Cursor) check() error {
	if c == (Cursor{}) {
		return nil
	}
	if _, ok := parseName(c.File); !ok || c.Offset < 0 || c.ID != "" && idLength(c.ID) == 0 {
		return ErrCursor
	}
	return nil
}

// Before returns the lines that end at c, or the last ones if it is nil, at most
// limit and MaxLimit. Fewer do not mean that there are no more: Prev says that. A
// line that Minecraft has not finished writing is left out.
func Before(dir string, c *Cursor, limit int) (Page, error) {
	if c != nil {
		if err := c.check(); err != nil {
			return Page{}, err
		}
	}
	limit = min(max(limit, 1), MaxLimit)
	for range changeTries {
		p, err := before(dir, c, limit)
		if !errors.Is(err, errChanged) {
			return p, err
		}
		time.Sleep(changePause)
	}
	return Page{}, ErrBusy
}

func before(dir string, c *Cursor, limit int) (Page, error) {
	p := Page{Lines: []Line{}}
	if c != nil && c.File == "" {
		return p, nil
	}
	fo, err := openFolder(dir)
	if err != nil {
		return Page{}, err
	}
	defer fo.close()
	i, end := len(fo.entries)-1, int64(-1)
	if c != nil {
		if i, err = fo.locate(*c); err != nil {
			return Page{}, err
		}
		end = c.Offset
	}
	budget := int64(maxPage)
	for ; i >= 0; i-- {
		part, err := fo.tail(i, end, limit-len(p.Lines), budget)
		if err != nil {
			return Page{}, err
		}
		end = -1
		if part.empty {
			continue
		}
		if p.Next.File == "" {
			p.Next = part.end
		}
		p.Lines = append(part.lines, p.Lines...)
		budget -= part.size
		p.Prev = &part.start
		if part.start.Offset > 0 || len(p.Lines) == limit {
			break
		}
	}
	if p.Prev != nil && p.Prev.Offset == 0 &&
		!slices.ContainsFunc(fo.entries[:max(i, 0)], func(e entry) bool { return e.info.Size() > 0 }) {
		p.Prev = nil
	}
	return p, nil
}

// tail is the last lines of a file, or of its part up to a position.
type tail struct {
	lines      []Line
	start, end Cursor
	size       int64 // of the lines
	empty      bool  // the file is
}

// tail reads at most limit lines up to end, or up to the end of the file if it is
// negative. If budget is not all of a page there are already lines in it, so this
// may find no room for any.
func (fo *folder) tail(i int, end int64, limit int, budget int64) (tail, error) {
	r, err := fo.open(nil, i)
	if err != nil {
		return tail{}, err
	}
	defer r.close()
	var raw []rawLine
	damaged := false
	if r.compressed() || r.bad != nil {
		raw, damaged, err = r.lastStreamed(end, limit, budget)
		end = r.pos
	} else {
		raw, end, err = r.last(end, limit, budget)
	}
	if err != nil {
		return tail{}, err
	}
	t := tail{end: r.cursor(end), empty: end == 0 && !damaged && r.id == ""}
	t.start = t.end
	if len(raw) > 0 {
		t.start = r.cursor(raw[0].start)
	}
	for _, l := range raw {
		t.lines = append(t.lines, r.line(l))
		t.size += l.size()
	}
	if damaged {
		t.lines = append(t.lines, r.damage())
	}
	return t, nil
}

// last reads a file that is not compressed from its end. It also returns where
// the last line ends.
func (r *reader) last(end int64, limit int, budget int64) ([]rawLine, int64, error) {
	if end >= 0 {
		ok, err := r.endsLine(end)
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			return nil, 0, ErrStale
		}
	} else if end = r.size; r.latest() {
		// Without the line that is being written, if there is one.
		breaks, err := lastBreaks(r.at, end, 1)
		if err != nil {
			return nil, 0, r.readError(err)
		}
		end = breaks[0]
	}
	if end == 0 {
		return nil, 0, nil
	}
	starts, err := lastBreaks(r.at, end-1, limit)
	if err != nil {
		return nil, 0, r.readError(err)
	}
	start, n := end, 0
	for _, s := range starts {
		size := min(start-s, maxLine)
		if size > budget && (n > 0 || budget < maxPage) {
			break
		}
		start, budget, n = s, budget-size, n+1
	}
	if n == 0 {
		return nil, end, nil
	}
	r.seek(start)
	raw := make([]rawLine, 0, n)
	for len(raw) < n {
		l, err := r.next()
		if err == io.EOF {
			var ok bool
			if l, ok = r.rest(); !ok {
				return nil, 0, errChanged
			}
		} else if err != nil {
			return nil, 0, err
		}
		raw = append(raw, l)
	}
	if raw[0].level == "" {
		level, err := r.levelBefore(start)
		if err != nil {
			return nil, 0, err
		}
		for i := 0; i < n && raw[i].level == ""; i++ {
			raw[i].level = level
		}
	}
	return raw, end, nil
}

// lastBreaks returns the n positions before end that follow a line break, the last
// one first. The start of the file counts as one, and is always the last.
func lastBreaks(r io.ReaderAt, end int64, n int) ([]int64, error) {
	var found []int64
	buf := make([]byte, block)
	for pos := end; pos > 0; {
		size := min(block, pos)
		pos -= size
		if _, err := r.ReadAt(buf[:size], pos); err != nil {
			return nil, err
		}
		for rest := buf[:size]; ; {
			i := bytes.LastIndexByte(rest, '\n')
			if i < 0 {
				break
			}
			if found = append(found, pos+int64(i)+1); len(found) == n {
				return found, nil
			}
			rest = rest[:i]
		}
	}
	return append(found, 0), nil
}

// lastStreamed is for a compressed file, which can only be read from its start. It
// keeps the last lines that it has read.
func (r *reader) lastStreamed(end int64, limit int, budget int64) (raw []rawLine, damaged bool, err error) {
	alone := budget == maxPage
	first := 0 // the ones before are dropped
	fit := func() {
		for n := len(raw) - first; n > limit || budget < 0 && (n > 1 || n == 1 && !alone); n-- {
			budget += raw[first].size()
			raw[first] = rawLine{}
			first++
		}
		if first > MaxLimit {
			raw = slices.Delete(raw, 0, first)
			first = 0
		}
	}
	for err == nil && (end < 0 || r.pos < end) {
		var l rawLine
		ok := true
		if l, err = r.next(); err == io.EOF || err == errDamaged {
			// A cursor can be at the end of what could be read.
			if err == errDamaged && r.pos != end {
				damaged = true
				limit-- // for the line that says it
			}
			l, ok = r.rest()
		} else if err != nil {
			return nil, false, err
		}
		if ok {
			raw = append(raw, l)
			budget -= l.size()
		}
		fit()
	}
	if end >= 0 && r.pos != end && !damaged {
		return nil, false, ErrStale
	}
	return raw[first:], damaged, nil
}
