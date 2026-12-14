package logs

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

const maxQuery = 1000 // bytes

// Query chooses lines: the ones that have Text, whatever the case, and are of
// Level or a more serious one. Empty fields choose all.
type Query struct {
	Text  string `json:"text"`
	Level string `json:"level"`
}

var levels = []string{"TRACE", "DEBUG", "INFO", "WARN", "ERROR", "FATAL"}

func severity(level string) int { return slices.Index(levels, strings.ToUpper(level)) }

// Check returns an error if the query is not valid.
func (q Query) Check() error {
	if q.Level != "" && severity(q.Level) < 0 {
		return &Error{Msg: i18n.Message{Key: "logs.bad_level", Args: []string{q.Level, strings.ToLower(strings.Join(levels, ", "))}}}
	}
	if len(q.Text) > maxQuery {
		return &Error{Msg: i18n.Message{Key: "logs.long_text"}}
	}
	return nil
}

// Matcher returns what tells whether a line is one of those that q chooses. The
// Damaged ones always are.
func (q Query) Matcher() func(Line) bool {
	least := severity(q.Level) // -1 if there is none
	text := fold(q.Text)
	return func(l Line) bool {
		return l.Level == Damaged || severity(l.Level) >= least && strings.Contains(fold(l.Text), text)
	}
}

func fold(s string) string { return strings.ToLower(strings.ToValidUTF8(s, string(utf8.RuneError))) }

// Search calls emit with the lines that q chooses, the newest file first and from
// the start to the end of each one, until it has read them all, ctx ends or emit
// fails.
func Search(ctx context.Context, dir string, q Query, emit func(Line) error) error {
	if err := q.Check(); err != nil {
		return err
	}
	s := &searcher{ctx: ctx, dir: dir, match: q.Matcher(), emit: emit}
	defer func() {
		if s.last != nil {
			s.last.close()
		}
	}()
	for tries := 0; ; {
		before := s.last
		err := s.pass()
		if !errors.Is(err, errChanged) {
			return err
		}
		// The files can change many times while the search advances.
		if tries++; s.last != before {
			tries = 0
		}
		if tries == changeTries {
			return ErrBusy
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(changePause):
		}
	}
}

type searcher struct {
	ctx   context.Context
	dir   string
	match func(Line) bool
	emit  func(Line) error
	last  *reader // the last file that was searched, still open; nil at the start
}

// pass searches the files that are older than s.last, until one is not where it
// was.
func (s *searcher) pass() error {
	fo, err := openFolder(s.dir)
	if err != nil {
		return err
	}
	defer fo.close()
	i := len(fo.entries)
	if s.last != nil {
		i, err = fo.locateReader(s.last)
		if err == ErrStale && i >= 0 {
			// There are identical ones, and it was the newest until now.
			err = nil
		}
		if err == ErrStale {
			// Minecraft deletes the first ones of a day and renumbers the rest, so
			// the ones before were deleted too.
			i = 0
			for i < len(fo.entries) && !fo.entries[i].latest() && (s.last.latest() || fo.entries[i].date < s.last.date) {
				i++
			}
		} else if err != nil {
			return err
		}
	}
	for i--; i >= 0; i-- {
		r, err := fo.open(s.ctx, i)
		if err != nil {
			return err
		}
		if s.last != nil {
			s.last.close()
		}
		s.last = r
		if err := s.file(r); err != nil {
			return err
		}
	}
	return s.ctx.Err()
}

func (s *searcher) file(r *reader) error {
	for !r.latest() || r.pos < r.size { // what comes later is not searched
		l, err := r.next()
		if err == io.EOF || err == errDamaged {
			if l, ok := r.rest(); ok && !r.latest() {
				if err := s.line(r.line(l)); err != nil {
					return err
				}
			}
			if err == errDamaged {
				return s.line(r.damage())
			}
			return nil
		}
		if err != nil {
			return err
		}
		if err := s.line(r.line(l)); err != nil {
			return err
		}
	}
	return nil
}

func (s *searcher) line(l Line) error {
	if !s.match(l) {
		return nil
	}
	if err := s.ctx.Err(); err != nil {
		return err
	}
	return s.emit(l)
}
