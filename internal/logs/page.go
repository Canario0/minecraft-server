// Package logs reads the logs that Minecraft writes, without changing or copying
// them. It only reads what is asked for and keeps nothing.
//
// The dir of its functions is the folder of the server.
package logs

import (
	"bytes"
	"context"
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
	// ErrStale means that the content that a cursor was about is not there.
	ErrStale error = &Error{Msg: i18n.Message{Key: "logs.stale"}}
	// ErrCursor means that a cursor was not made by this package.
	ErrCursor error = &Error{Msg: i18n.Message{Key: "logs.bad_cursor"}}
	// ErrBusy means that the log files kept changing for too long to be read.
	ErrBusy error = &Error{Msg: i18n.Message{Key: "logs.busy"}}
)

func unreadable(name string, err error) error {
	return &Error{Msg: i18n.Message{Key: "logs.unreadable", Args: []string{name, i18n.Known(err)}}, Err: err}
}

func (c Cursor) check() error {
	if c == (Cursor{}) {
		return nil
	}
	if _, ok := parseName(c.File); !ok || c.Offset < 0 {
		return ErrCursor
	}
	if _, ok := parseIdentity(c.ID); c.ID != "" && !ok {
		return ErrCursor
	}
	return nil
}

// Before returns the lines that end at c, or the last ones if it is nil, at most
// limit and MaxLimit. Fewer do not mean that there are no more: Prev says that. A
// line that Minecraft has not finished writing is left out.
func Before(ctx context.Context, dir string, c *Cursor, limit int) (Page, error) {
	return page(ctx, dir, c, limit, nil)
}

// Matching is Before with only the lines that q chooses. It reads as far back as it
// needs to find them.
func Matching(ctx context.Context, dir string, c *Cursor, q Query, limit int) (Page, error) {
	if err := q.Check(); err != nil {
		return Page{}, err
	}
	return page(ctx, dir, c, limit, q.Matcher())
}

func page(ctx context.Context, dir string, c *Cursor, limit int, match func(Line) bool) (Page, error) {
	if c != nil {
		if err := c.check(); err != nil {
			return Page{}, err
		}
	}
	limit = min(max(limit, 1), MaxLimit)
	for range changeTries {
		p, err := before(ctx, dir, c, limit, match)
		if !errors.Is(err, errChanged) {
			return p, err
		}
		select {
		case <-ctx.Done():
			return Page{}, ctx.Err()
		case <-time.After(changePause):
		}
	}
	return Page{}, ErrBusy
}

func before(ctx context.Context, dir string, c *Cursor, limit int, match func(Line) bool) (Page, error) {
	p := Page{Lines: []Line{}}
	if c != nil && c.File == "" {
		return p, nil
	}
	fo, err := openFolder(ctx, dir)
	if err != nil {
		return Page{}, err
	}
	defer fo.close()
	i, end := len(fo.entries)-1, int64(-1)
	if c != nil {
		if i, err = fo.locate(ctx, *c); err != nil {
			return Page{}, err
		}
		end = c.Offset
	}
	room := room{lines: limit, bytes: maxPage, alone: true}
	for ; i >= 0; i-- {
		t, err := fo.tail(ctx, i, end, &room, match)
		if err != nil {
			return Page{}, err
		}
		end = -1
		if t.empty {
			continue
		}
		if p.Next.File == "" {
			p.Next = t.end
		}
		p.Lines = append(t.lines, p.Lines...)
		p.Prev = &t.start
		if t.start.Offset > 0 || room.lines == 0 {
			break
		}
	}
	if p.Prev != nil && p.Prev.Offset == 0 && fo.previous(max(i, 0)) < 0 {
		p.Prev = nil
	}
	return p, nil
}

// room is how much still fits in a page.
type room struct {
	lines int
	bytes int64
	alone bool // there is nothing in it yet, so one line fits whatever its size
}

func (r room) fits(size int64) bool { return r.lines > 0 && (size <= r.bytes || r.alone) }

func (r *room) take(size int64) {
	r.lines--
	r.bytes -= size
	r.alone = false
}

// tail is the last lines of a file, or of its part up to a position.
type tail struct {
	lines      []Line
	start, end Cursor
	empty      bool // the file is
}

// tail returns the lines before end, or before the end of the file if it is
// negative, that match and for which there is room. A nil match is all of them. If
// start is not the one of the file there may be more.
func (fo *folder) tail(ctx context.Context, i int, end int64, room *room, match func(Line) bool) (tail, error) {
	r, err := fo.open(ctx, i)
	if err != nil {
		return tail{}, err
	}
	defer r.close()
	if r.compressed() || r.bad != nil {
		return r.streamed(end, room, match)
	}
	if end, err = r.lastEnd(end); err != nil {
		return tail{}, err
	}
	past, err := r.tailAt(end)
	if err != nil {
		return tail{}, err
	}
	t := tail{end: r.cursor(end, past)}
	t.start, t.empty = t.end, r.id.length == 0
	for end > 0 && room.lines > 0 {
		// Without match only what fits is read.
		part := *room
		if match != nil {
			part = roomToLook
		}
		start, err := r.startOf(end, part)
		if err != nil {
			return tail{}, err
		}
		if err := r.skip(start); err != nil {
			return tail{}, err
		}
		kept := newRing(*room)
		from := r.here()
		if _, err := r.collect(end, kept, match); err != nil {
			return tail{}, err
		}
		t.lines = append(kept.take(r, room), t.lines...)
		if t.start = from; kept.dropped.offset > 0 {
			t.start = kept.dropped.cursor(r)
			break
		}
		end = start
		if match == nil {
			break
		}
	}
	return t, nil
}

// roomToLook is how much of a file is read at once to look for lines that match.
var roomToLook = room{lines: 1 << 30, bytes: maxPage, alone: true}

// lastEnd returns end if a line ends there, or where the last line does if it is
// negative.
func (r *reader) lastEnd(end int64) (int64, error) {
	if end >= 0 {
		ok, err := r.endsLine(end)
		if err == nil && !ok {
			err = ErrStale
		}
		return end, err
	}
	if !r.latest() {
		return r.size, nil
	}
	// Without the line that is being written, if there is one.
	err := r.breaks(r.size, func(at int64) bool { end = at; return false })
	return end, err
}

// startOf returns where the lines before end start, as many as there is room for
// and perhaps one more.
func (r *reader) startOf(end int64, room room) (int64, error) {
	start := end
	err := r.breaks(end-1, func(at int64) bool {
		room.take(min(start-at, maxLine))
		start = at
		return room.fits(1)
	})
	return start, err
}

// breaks calls f with the positions before end that follow a line break, from the
// last one to the start of the file, which counts as one, until f returns false.
func (r *reader) breaks(end int64, f func(int64) bool) error {
	buf := make([]byte, block)
	for pos := end; pos > 0; {
		if err := r.ctx.Err(); err != nil {
			return err
		}
		size := min(block, pos)
		pos -= size
		if _, err := r.at.ReadAt(buf[:size], pos); err != nil {
			return r.readError(err)
		}
		for rest := buf[:size]; ; {
			i := bytes.LastIndexByte(rest, '\n')
			if i < 0 {
				break
			}
			if !f(pos + int64(i) + 1) {
				return nil
			}
			rest = rest[:i]
		}
	}
	f(0)
	return nil
}

// place is a position and what is before it.
type place struct {
	offset int64
	tail   [tailLength]byte
	n      int
}

func (p *place) set(r *reader) {
	p.offset = r.pos
	p.n = copy(p.tail[:], r.tail())
}

func (p *place) cursor(r *reader) Cursor { return r.cursor(p.offset, p.tail[:p.n]) }

// ring keeps the last lines that there is room for. It does not hash anything until
// it is known which ones they are.
type ring struct {
	room    room
	slots   []slot // grows up to the lines that fit, and then is reused
	first   int
	n       int
	dropped place // the end of the last one that was dropped, if any
}

type slot struct {
	text, level string
	size        int64
	end         place
}

func newRing(r room) *ring { return &ring{room: r} }

func (g *ring) drop() {
	s := &g.slots[g.first]
	g.dropped = s.end
	g.room.lines++
	g.room.bytes += s.size
	s.text = ""
	g.first = (g.first + 1) % len(g.slots)
	g.n--
}

func (g *ring) add(r *reader, l rawLine) {
	size := l.size()
	for g.n > 0 && (g.room.lines == 0 || size > g.room.bytes) {
		g.drop()
	}
	if g.n == 0 && !g.room.fits(size) {
		g.dropped.set(r)
		return
	}
	if g.n == len(g.slots) {
		g.slots = slices.Concat(g.slots[g.first:], g.slots[:g.first], make([]slot, max(8, g.n)))
		g.first = 0
	}
	s := &g.slots[(g.first+g.n)%len(g.slots)]
	s.text, s.level, s.size = l.text, l.level, size
	s.end.set(r)
	g.n++
	g.room.lines--
	g.room.bytes -= size
}

// take returns the lines and counts them in room.
func (g *ring) take(r *reader, room *room) []Line {
	out := make([]Line, 0, g.n)
	for i := range g.n {
		s := &g.slots[(g.first+i)%len(g.slots)]
		room.take(s.size)
		out = append(out, Line{Text: s.text, Level: s.level, At: s.end.cursor(r)})
	}
	return out
}

// collect reads up to end, or to the end of the file if it is negative. damaged
// means that the file is and that end was not reached.
func (r *reader) collect(end int64, kept *ring, match func(Line) bool) (damaged bool, err error) {
	for err == nil && (end < 0 || r.pos < end) {
		var l rawLine
		ok := true
		if l, err = r.next(); err == io.EOF || err == errDamaged {
			damaged = err == errDamaged && r.pos != end
			l, ok = r.rest()
		} else if err != nil {
			return false, err
		}
		if ok && (match == nil || match(Line{Text: l.text, Level: l.level})) {
			kept.add(r, l)
		}
	}
	if end >= 0 && r.pos != end && !damaged {
		return false, ErrStale
	}
	return damaged, nil
}

// streamed is tail for a compressed file, which can only be read from its start.
func (r *reader) streamed(end int64, room *room, match func(Line) bool) (tail, error) {
	kept := newRing(*room)
	t := tail{start: r.cursor(0, nil)}
	damaged, err := r.collect(end, kept, match)
	if err != nil {
		return tail{}, err
	}
	t.end = r.here()
	t.empty = r.id.length == 0 && !damaged
	if damaged { // which takes the place of a line
		if kept.room.lines == 0 {
			kept.drop()
		}
		room.take(0)
	}
	t.lines = kept.take(r, room)
	if damaged {
		t.lines = append(t.lines, r.damage())
	}
	if kept.dropped.offset > 0 {
		t.start = kept.dropped.cursor(r)
	}
	return t, nil
}
