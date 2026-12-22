// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

const (
	prefixLength = 4 << 10 // of the start of a file
	tailLength   = 512     // of what is before a position
)

// identity is what a cursor knows about its file, whose name changes. The lines
// have no date, so several files can have the same start, or even be equal. Then
// what surrounds them tells which one it is.
type identity struct {
	length int    // of the prefix: the file may have been shorter then
	prefix string // a hash
	tail   string // a hash of what is just before the position, empty at the start
	own    mark
	prev   string // the name of the file before, empty if there was none
	before mark   // of that file
}

// mark is the inode of a file and when it was last written. A rename changes
// neither, and compressing changes both.
type mark struct{ inode, written uint64 }

func (e entry) mark() mark {
	m := mark{written: uint64(e.info.ModTime().UnixNano())}
	if st, ok := e.info.Sys().(*syscall.Stat_t); ok {
		m.inode = uint64(st.Ino)
	}
	return m
}

func hash(data []byte) string {
	if len(data) == 0 {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:8])
}

func (m mark) String() string {
	return strconv.FormatUint(m.inode, 36) + "." + strconv.FormatUint(m.written, 36)
}

func (id identity) String() string {
	s := strconv.Itoa(id.length) + "." + id.prefix + "." + id.tail + "." + id.own.String()
	if id.prev != "" {
		s += "." + id.before.String() + "." + id.prev
	}
	return s
}

var identityRe = regexp.MustCompile(`^([1-9]\d{0,3})\.([0-9a-f]{16})\.([0-9a-f]{16}|)\.([0-9a-z]{1,13})\.([0-9a-z]{1,13})(?:\.([0-9a-z]{1,13})\.([0-9a-z]{1,13})\.(.+))?$`)

func parseIdentity(s string) (id identity, ok bool) {
	m := identityRe.FindStringSubmatch(s)
	if m == nil {
		return id, false
	}
	var errs [5]error
	number := func(i int, s string) (n uint64) {
		if s != "" {
			n, errs[i] = strconv.ParseUint(s, 36, 64)
		}
		return n
	}
	id = identity{prefix: m[2], tail: m[3], prev: m[8],
		own: mark{number(0, m[4]), number(1, m[5])}, before: mark{number(2, m[6]), number(3, m[7])}}
	id.length, errs[4] = strconv.Atoi(m[1])
	if id.prev != "" {
		e, named := parseName(id.prev)
		ok = named && !e.latest()
	} else {
		ok = true
	}
	return id, ok && id.length <= prefixLength && errs == [5]error{}
}

// How much each thing says about which of several equal files it is.
const (
	sameBefore     = 10 // the file before is the same
	sameMark       = 8  // a later file can have the inode, and even the time in a copy
	sameInode      = 4
	sameNameBefore = 5 // the file before has been compressed since, or so it seems
)

// evidence returns how likely it is that an entry is the one that id and want,
// its name then, are about, apart from its content. sure means that it is if it also
// has that name.
func (fo *folder) evidence(i int, want entry, id identity) (points int, sure bool) {
	e := fo.entries[i]
	prev := fo.previous(i)
	before := 0
	switch {
	case prev < 0 && id.prev == "", prev >= 0 && id.prev != "" && fo.entries[prev].mark() == id.before:
		before = sameBefore
	case prev >= 0 && strings.HasSuffix(id.prev, ".log") && id.prev+".gz" == fo.entries[prev].name:
		before = sameNameBefore
	}
	own := e.mark()
	marked := !want.latest() && !e.latest() && own == id.own
	// Only a rotation puts a file before latest.log, and it renames latest.log too. So
	// one that has another file before it is a new one, which got the inode of a
	// deleted one.
	inode := own.inode == id.own.inode && !(e.latest() && prev >= 0 && before == 0)
	if marked {
		points += sameMark
	} else if want.latest() && inode && !e.compressed() {
		points += sameInode
	}
	points += before
	return points, marked || want.latest() && e.latest() && points == sameBefore+sameInode
}

// previous returns the index of the file before one, without the empty ones, which
// Minecraft deletes. It is -1 if there is none.
func (fo *folder) previous(i int) int {
	for i--; i >= 0 && fo.entries[i].info.Size() == 0; i-- {
	}
	return i
}

// locate returns the index of the file that c is about, which may have another
// name by now, or ErrStale if its content is not there. Among equal files it
// chooses the most plausible one.
func (fo *folder) locate(ctx context.Context, c Cursor) (int, error) {
	return fo.locateBefore(ctx, c, len(fo.entries))
}

// locateBefore only looks at the entries before end.
func (fo *folder) locateBefore(ctx context.Context, c Cursor, end int) (int, error) {
	want, ok := parseName(c.File)
	if !ok {
		return 0, ErrCursor
	}
	entries := fo.entries[:end]
	named := slices.IndexFunc(entries, func(e entry) bool { return e.name == c.File })
	if c.ID == "" {
		if named < 0 { // it may have been compressed
			named = slices.IndexFunc(entries, func(e entry) bool { return compare(e, want) == 0 })
		}
		if named < 0 {
			return 0, ErrStale
		}
		return named, nil
	}
	id, ok := parseIdentity(c.ID)
	if !ok {
		return 0, ErrCursor
	}
	if named >= 0 { // almost always
		if _, sure := fo.evidence(named, want, id); sure {
			if ok, err := fo.holds(ctx, named, c.Offset, id, entries[named].compressed()); ok || err != nil {
				return named, err
			}
		}
	}
	best, most := -1, -1
	for i := end - 1; i >= 0; i-- {
		points, sure := fo.evidence(i, want, id)
		if points == sameInode {
			reused, err := fo.leftBefore(ctx, i, c.Offset, id)
			if err != nil {
				return 0, err
			}
			if reused {
				points = 0
			}
		}
		if points < most {
			continue
		}
		ok, err := fo.holds(ctx, i, c.Offset, id, sure && entries[i].compressed())
		if err != nil {
			return 0, err
		}
		// With nothing else to go by, a file got its date when it was rotated, so
		// it is the first one after the cursor was made.
		if ok && (points > most || entries[i].mark().written >= id.own.written) {
			best, most = i, points
		}
	}
	if best < 0 {
		return 0, ErrStale
	}
	return best, nil
}

// leftBefore reports whether a file before i has the content of id and was written
// after the cursor was made: it can be the file of the cursor, compressed once
// Minecraft left it, and then Linux may have given its inode to a newer file, so the
// inode of i says nothing.
func (fo *folder) leftBefore(ctx context.Context, i int, offset int64, id identity) (bool, error) {
	for j := i - 1; j >= 0; j-- {
		if fo.entries[j].mark().written <= id.own.written {
			continue
		}
		if ok, err := fo.holds(ctx, j, offset, id, false); ok || err != nil {
			return ok, err
		}
	}
	return false, nil
}

// holds reports whether a file has the content that id describes before offset. If
// onlyStart, it does not read as far as offset, which takes long in a compressed
// file. A damaged file is given the benefit of the doubt.
func (fo *folder) holds(ctx context.Context, i int, offset int64, id identity, onlyStart bool) (bool, error) {
	r, err := fo.open(ctx, i)
	if err != nil {
		return false, err
	}
	defer r.close()
	if !r.startsLike(id) {
		return false, nil
	}
	if onlyStart || offset == 0 {
		return true, nil
	}
	var tail []byte
	if r.compressed() {
		err := r.pass(offset)
		if err == errDamaged {
			return true, nil
		}
		if err != nil {
			return false, err
		}
		if r.pos < offset {
			return false, nil
		}
		tail = r.tail()
	} else {
		if offset > r.size {
			return false, nil
		}
		if tail, err = r.tailAt(offset); err != nil {
			return false, err
		}
	}
	return hash(tail) == id.tail, nil
}

// locateReader is locate for the file of r, as far as it was read: a latest.log
// that has been renamed or any older one.
func (fo *folder) locateReader(ctx context.Context, r *reader) (int, error) {
	end := len(fo.entries)
	if r.latest() && end > 0 && fo.entries[end-1].latest() {
		end--
	}
	c := r.here()
	if r.latest() && c.ID == "" {
		return 0, ErrStale
	}
	return fo.locateBefore(ctx, c, end)
}

// splitTwins separates the pairs of a .log and a .gz with the same number that are
// not the same log. That happens if Minecraft is killed while it compresses, which
// leaves both, and later Log4j renumbers the .gz files and leaves the .log alone.
// Its date then tells its place.
func (fo *folder) splitTwins(ctx context.Context) error {
	for i := 0; i < len(fo.entries); i++ {
		e := fo.entries[i]
		if e.twin == nil {
			continue
		}
		fo.entries[i].twin = nil
		same, err := fo.sameLog(ctx, e, *e.twin)
		if err != nil {
			return err
		}
		if same {
			continue
		}
		fo.entries[i] = *e.twin
		e.twin = nil
		place := slices.IndexFunc(fo.entries, func(o entry) bool {
			if o.date == e.date {
				return o.info.ModTime().After(e.info.ModTime())
			}
			return compare(o, e) > 0
		})
		if place < 0 {
			place = len(fo.entries)
		}
		fo.entries = slices.Insert(fo.entries, place, e)
		if place <= i {
			i++
		}
	}
	return nil
}

// maxCompared is how much of two files is compared at most.
const maxCompared = 1 << 20

// sameLog reports whether gz is log compressed, completely or only in part.
func (fo *folder) sameLog(ctx context.Context, log, gz entry) (bool, error) {
	a, err := fo.openEntry(ctx, log, "", mark{})
	if err != nil {
		return false, err
	}
	defer a.close()
	b, err := fo.openEntry(ctx, gz, "", mark{})
	if err != nil {
		return false, err
	}
	defer b.close()
	if a.bad != nil || b.bad != nil {
		return true, nil // nothing can be read in one of them
	}
	bufA, bufB := make([]byte, block), make([]byte, block)
	for done := 0; done < maxCompared; done += block {
		n, errB := fill(b.r, bufB)
		if m, _ := fill(a.r, bufA[:n]); m < n || !bytes.Equal(bufA[:n], bufB[:n]) {
			return false, ctx.Err()
		}
		if errB == io.EOF { // it is complete, so the other one must end here too
			return a.size == int64(done+n), nil
		}
		if errB != nil {
			return true, ctx.Err()
		}
	}
	return true, nil
}

// fill reads until buf is full or there is an error, which it returns as it is.
func fill(r io.Reader, buf []byte) (n int, err error) {
	for n < len(buf) && err == nil {
		var m int
		m, err = r.Read(buf[n:])
		n += m
	}
	if n == len(buf) {
		err = nil
	}
	return n, err
}
