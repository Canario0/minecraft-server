package logs

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// Follow calls emit with every line after from, and then with each one that
// Minecraft writes, until ctx ends or emit fails. It goes from a file to the next
// one. The zero Cursor starts at the oldest line. It reads no further while emit
// does not return.
func Follow(ctx context.Context, dir string, from Cursor, emit func(Line) error) error {
	if err := from.check(); err != nil {
		return err
	}
	w := newWaker(dir)
	defer w.close()
	f := &follower{ctx: ctx, dir: dir, from: from, emit: emit}
	defer func() {
		if f.cur != nil {
			f.cur.close()
		}
	}()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := f.step()
		switch {
		case errors.Is(err, errChanged):
			select {
			case <-ctx.Done():
			case <-time.After(changePause):
			}
		case err != nil:
			return err
		case !more:
			if err := w.wait(ctx); err != nil {
				return err
			}
		}
	}
}

type follower struct {
	ctx  context.Context
	dir  string
	from Cursor
	emit func(Line) error

	cur  *reader // nil until there is a file to start with
	done bool    // there is nothing else in cur
	// fresh is whether a line of cur was emitted or it was read from its start.
	fresh bool
	// prev is in the last file with something in it before cur, because Minecraft
	// deletes the empty ones. It is nil if there is none.
	prev *Cursor
}

// step does what can be done now. If there is more to do it returns true.
func (f *follower) step() (more bool, err error) {
	if f.cur == nil {
		return f.start()
	}
	if f.done {
		return f.advance()
	}
	// This goes before reading, so that what is read is all that there will be:
	// Minecraft closes the file before it renames it.
	renamed := false
	if f.cur.latest() {
		if renamed, err = f.renamed(); err != nil {
			return false, err
		}
		if !renamed {
			if err := f.checkRewritten(); err != nil {
				return false, err
			}
		}
	}
	damaged := false
	for {
		l, err := f.cur.next()
		if err == io.EOF && f.cur.latest() && !renamed {
			return false, nil
		}
		if damaged = err == errDamaged; damaged || err == io.EOF {
			break
		}
		if err != nil {
			return false, err
		}
		if err := f.send(f.cur.line(l)); err != nil {
			return false, err
		}
	}
	if l, ok := f.cur.rest(); ok {
		if err := f.send(f.cur.line(l)); err != nil {
			return false, err
		}
	}
	f.done = true
	if damaged && f.fresh {
		if err := f.send(f.cur.damage()); err != nil {
			return false, err
		}
	}
	return true, nil
}

func (f *follower) send(l Line) error {
	f.fresh = true
	if err := f.ctx.Err(); err != nil {
		return err
	}
	return f.emit(l)
}

// start opens the file where f.from is, if there is one already.
func (f *follower) start() (bool, error) {
	fo, err := openFolder(f.dir)
	if err != nil {
		return false, err
	}
	defer fo.close()
	i := 0
	if f.from.File != "" {
		i, err = fo.locate(f.from)
		if err == ErrStale && f.from == (Cursor{File: latestLog}) {
			return false, nil // it will come
		}
		if err != nil {
			return false, err
		}
	} else if len(fo.entries) == 0 {
		return false, nil
	}
	r, err := fo.open(f.ctx, i)
	if err != nil {
		return false, err
	}
	if err := r.skip(f.from.Offset); err != nil {
		r.close()
		return false, err
	}
	for j := i - 1; j >= 0 && f.prev == nil; j-- {
		if f.prev, err = fo.anchor(j); err != nil {
			r.close()
			return false, err
		}
	}
	f.cur = r
	// If it was read to the end of a damaged file, that was already said.
	f.fresh = r.pos != f.from.Offset || f.from.Offset == 0
	return true, nil
}

// anchor returns a cursor to a file, nil if it is empty.
func (fo *folder) anchor(i int) (*Cursor, error) {
	r, err := fo.open(nil, i)
	if err != nil {
		return nil, err
	}
	defer r.close()
	if c := r.cursor(0); c.ID != "" {
		return &c, nil
	}
	return nil, nil
}

// renamed reports whether latest.log is not the file that is being read.
func (f *follower) renamed() (bool, error) {
	info, err := os.Lstat(filepath.Join(f.dir, folderName, latestLog))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return false, unreadable(latestLog, err)
	}
	return !os.SameFile(info, f.cur.info), nil
}

// checkRewritten goes back if someone truncated the file. What was already shown
// and is still there is not repeated.
func (f *follower) checkRewritten() error {
	r := f.cur
	info, err := r.f.Stat()
	if err != nil {
		return unreadable(r.name, err)
	}
	same := r.id == "" || r.matches(r.id)
	if same && info.Size() >= r.pos {
		return nil
	}
	pos := int64(0)
	if same {
		pos = info.Size()
	}
	r.identify()
	r.seek(pos)
	return nil
}

// afterPrev finds the file being read, whose ID is id, by the one before it. That
// is for identical files, such as those of days when nothing happens but the same
// message at midnight, and for empty ones, which are deleted: then it returns the
// one before.
func (f *follower) afterPrev(fo *folder, id string) (int, error) {
	i := -1
	if f.prev != nil {
		var err error
		if i, err = fo.locate(*f.prev); err != nil {
			return 0, err
		}
	}
	if id == "" {
		return i, nil
	}
	if i++; i == len(fo.entries) || fo.entries[i].latest() {
		return 0, ErrStale
	}
	ok, err := fo.matches(i, id)
	if err == nil && !ok {
		err = ErrStale
	}
	return i, err
}

// advance opens the file that follows the one being read, if it is there.
func (f *follower) advance() (bool, error) {
	fo, err := openFolder(f.dir)
	if err != nil {
		return false, err
	}
	defer fo.close()
	here := f.cur.cursor(0)
	i, err := fo.locateReader(f.cur)
	if err == ErrStale && f.cur.bad == nil {
		i, err = f.afterPrev(fo, here.ID)
	}
	if err != nil {
		return false, err
	}
	if here.ID != "" {
		here.File = fo.entries[i].name
	}
	if i++; i == len(fo.entries) {
		return false, nil
	}
	r, err := fo.open(f.ctx, i)
	if err != nil {
		return false, err
	}
	if here.ID != "" {
		f.prev = &here
	}
	f.cur.close()
	f.cur, f.done, f.fresh = r, false, true
	return true, nil
}
