// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// MaxPage is the most fichas that Page returns.
const MaxPage = 50

// maxFicha is the most bytes of a ficha that are read.
const maxFicha = 1 << 20

// batch is how many names are read from the folder at once.
const batch = 256

var idPattern = regexp.MustCompile(`^\d{8}-\d{6}-[A-Z2-7]{5}$`)

// NewID is a new ID for a backup made at now: ordering IDs by name orders them by date.
// Read the clock once and use it for both NewID and Info.Created, which Create requires
// to fall in the second of the ID.
func NewID(now time.Time) string {
	return now.UTC().Format("20060102-150405") + "-" + rand.Text()[:5]
}

// ValidID reports whether id has the format of NewID, which has no separator in it.
func ValidID(id string) bool { return idPattern.MatchString(id) }

// Store is the folder of backups. A backup exists if it has a ficha, <ID>.json, next to
// its archive, <ID>.tar.gz. Calls that change the folder are not safe to run at once on
// the same ID; the daemon does one operation at a time.
type Store struct {
	Dir  string
	Held func(n int) // tests only: how many fichas Page, Newest or Prune hold at once, after each read

	ReadFicha  func(path string, max int64) ([]byte, error) // tests only: replaces the read of <ID>.json
	WriteFicha func(path string, data []byte) error         // tests only: replaces the write of a change of it
}

// CreateOptions are all optional.
type CreateOptions struct {
	Progress  Progress
	Syncing   func()           // all is copied, and waits for the disk
	Checking  func()           // the server folder is no longer read
	Checked   Progress         // how much of the archive has been checked
	Copied    func(rel string) // tests only
	Wrap      func(io.Writer) io.Writer
	WriteInfo func(path string, data []byte) error // tests only: replaces the write of <ID>.json
}

// Path is the archive of id.
func (s Store) Path(id string) string { return filepath.Join(s.Dir, id+".tar.gz") }

func (s Store) ficha(id string) string { return filepath.Join(s.Dir, id+".json") }

func (s Store) part(id string) string { return filepath.Join(s.Dir, "."+id+".tar.gz.part") }

func (s Store) held(n int) {
	if s.Held != nil {
		s.Held(n)
	}
}

func badID(id string) error { return fail(nil, "backup.bad_id", shown(id)) }

func notFound(id string) error { return fail(nil, "backup.not_found", shown(id)) }

// failed is err in the words of the person: the disk being full is said as that, with
// the folder; a context error stays as it is.
func (s Store) failed(err error) error {
	switch {
	case err == nil:
		return nil
	case errors.Is(err, context.Canceled), errors.Is(err, context.DeadlineExceeded):
		return err
	case errors.Is(err, syscall.ENOSPC), errors.Is(err, syscall.EDQUOT):
		return fail(err, "backup.disk_full", shown(s.Dir))
	}
	if _, ok := errors.AsType[*Error](err); ok {
		return err
	}
	return fail(err, "backup.cannot_write", i18n.Known(err))
}

// counted counts the bytes that were written through it.
type counted struct {
	w io.Writer
	n int64
}

func (c *counted) Write(p []byte) (int, error) {
	n, err := c.w.Write(p)
	c.n += int64(n)
	return n, err
}

// Create writes .<ID>.tar.gz.part, hashing it while it is written, syncs it, verifies it
// whole with Check and that sum as want.SHA256, renames it, and only then writes
// <ID>.json. On any error nothing of it is left. info.ID and info.Created are made if
// they are empty; Permanent follows Kind.
func (s Store) Create(ctx context.Context, src Source, info Info, o CreateOptions) (Info, error) {
	if info.Created.IsZero() {
		info.Created = time.Now().UTC()
	}
	if info.ID == "" {
		info.ID = NewID(info.Created)
	}
	if !ValidID(info.ID) || info.Created.UTC().Format("20060102-150405") != info.ID[:15] {
		return info, badID(info.ID) // an ID of another second than Created is not a backup
	}
	info.Permanent = !info.Kind.Temporary()
	info.SHA256, info.Size = "", 0
	for _, p := range []string{s.ficha(info.ID), s.Path(info.ID)} {
		if _, err := os.Lstat(p); err == nil {
			return info, fail(syscall.EEXIST, "backup.cannot_write", "os.exists")
		}
	}
	done, err := s.create(ctx, src, info, o)
	if err != nil {
		s.discard(info.ID)
		return info, s.failed(err)
	}
	return done, nil
}

// discard removes whatever Create of id left.
func (s Store) discard(id string) {
	os.Remove(s.part(id))
	os.Remove(s.ficha(id))
	os.Remove(s.Path(id))
}

func (s Store) create(ctx context.Context, src Source, info Info, o CreateOptions) (Info, error) {
	f, err := os.OpenFile(s.part(info.ID), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o640)
	if err != nil {
		return info, err
	}
	closed := false
	defer func() {
		if !closed {
			f.Close()
		}
	}()
	if err := f.Chmod(0o640); err != nil {
		return info, err
	}
	var dst io.Writer = f
	if o.Wrap != nil {
		dst = o.Wrap(dst)
	}
	sum := sha256.New()
	out := &counted{w: io.MultiWriter(dst, sum)}
	zw, err := gzip.NewWriterLevel(out, gzip.BestSpeed)
	if err != nil {
		return info, err
	}
	name := info.Name
	info.Name = "" // not in the archive, which never changes
	info, err = Write(ctx, zw, src, info, o.Progress, o.Copied)
	if err != nil {
		return info, err
	}
	if err := zw.Close(); err != nil {
		return info, err
	}
	if o.Syncing != nil {
		o.Syncing()
	}
	if err := f.Sync(); err != nil {
		return info, err
	}
	closed = true
	if err := f.Close(); err != nil {
		return info, err
	}
	info.SHA256 = hex.EncodeToString(sum.Sum(nil))
	info.Size = out.n
	if o.Checking != nil {
		o.Checking()
	}
	// Checked before the rename, so that an archive without a ficha is never left by a
	// cut during the check: Clean does not remove one.
	if _, err := Check(ctx, s.part(info.ID), info, o.Checked); err != nil {
		return info, err
	}
	if err := os.Rename(s.part(info.ID), s.Path(info.ID)); err != nil {
		return info, err
	}
	if err := fsutil.SyncDir(s.Dir); err != nil {
		return info, err
	}
	info.Name = name
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return info, err
	}
	write := o.WriteInfo
	if write == nil {
		write = func(path string, data []byte) error { return fsutil.WriteAtomic(path, data, 0o640) }
	}
	if err := write(s.ficha(info.ID), data); err != nil {
		return info, err
	}
	// It is made only if it is a backup now: something may have taken the archive.
	if _, ok, err := s.read(info.ID); err != nil || !ok {
		return info, fail(err, "backup.cannot_write", "os.unexpected")
	}
	return info, nil
}

// read is the ficha of id, if it is a backup: a readable ficha that is of that ID and
// was made at the second its ID says, with its archive a regular file beside it. Size
// is that of the archive. Only a ficha or archive that is missing or not what it
// should be means "not a backup"; any other error is returned, so that a failing disk
// is never taken for a folder without backups.
func (s Store) read(id string) (Info, bool, error) {
	info, ok, err := s.readFicha(id)
	if !ok {
		return Info{}, false, err
	}
	fi, err := os.Lstat(s.Path(id))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Info{}, false, nil
	case err != nil:
		return Info{}, false, cannotRead(id+".tar.gz", err)
	case !fi.Mode().IsRegular():
		return Info{}, false, nil
	}
	info.Size = fi.Size()
	return info, true, nil
}

// Sized fails with backup.corrupt unless the archive of id has the size its ficha says.
// It reads none of the archive: Check is the whole look.
func (s Store) Sized(id string) error {
	info, ok, err := s.readFicha(id)
	switch {
	case err != nil:
		return err
	case !ok:
		return notFound(id)
	}
	fi, err := os.Stat(s.Path(id))
	if err != nil {
		return cannotRead(id+".tar.gz", err)
	}
	if fi.Size() != info.Size {
		return corrupt(s.Path(id), nil)
	}
	return nil
}

// readFicha is the ficha of id as it was written, if it is one of that ID.
func (s Store) readFicha(id string) (Info, bool, error) {
	data, err := s.loadFicha(id)
	if err != nil {
		return Info{}, false, err
	}
	info, ok := parseFicha(id, data)
	return info, ok, nil
}

// loadFicha is what the ficha of id has, or nothing if there is none.
func (s Store) loadFicha(id string) ([]byte, error) {
	load := s.ReadFicha
	if load == nil {
		load = fsutil.ReadRegular
	}
	data, err := load(s.ficha(id), maxFicha)
	switch {
	case err == nil:
		return data, nil
	case errors.Is(err, fs.ErrNotExist), errors.Is(err, fsutil.ErrSymlink), errors.Is(err, fsutil.ErrNotRegular),
		errors.Is(err, fsutil.ErrTooBig), errors.Is(err, syscall.EISDIR):
		return nil, nil
	}
	return nil, cannotRead(id+".json", err)
}

func parseFicha(id string, data []byte) (Info, bool) {
	var record struct {
		Info
		Name json.RawMessage `json:"name"` // whatever it is, the rest is good
	}
	if json.Unmarshal(data, &record) != nil || record.ID != id || record.Created.UTC().Format("20060102-150405") != id[:15] {
		return Info{}, false
	}
	record.Info.Name = recordedName(record.Name)
	return record.Info, true
}

// names calls fn with each name in the folder, a batch at a time, so that the whole
// list is never held. A folder that is not there has none.
func (s Store) names(fn func(name string) error) error {
	d, err := os.Open(s.Dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return cannotRead(s.Dir, err)
	}
	defer d.Close()
	for {
		es, err := d.ReadDir(batch)
		for _, e := range es {
			if err := fn(e.Name()); err != nil {
				return err
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return cannotRead(s.Dir, err)
		}
	}
}

// each calls fn with every backup, one at a time, in no order.
func (s Store) each(fn func(Info) error) error {
	return s.names(func(name string) error {
		id, ok := strings.CutSuffix(name, ".json")
		if !ok || !ValidID(id) {
			return nil
		}
		info, ok, err := s.read(id)
		if err != nil || !ok {
			return err
		}
		return fn(info)
	})
}

// permanent reports whether retention keeps info for ever.
func (i Info) permanent() bool { return i.Permanent || !i.Kind.Temporary() }

// newer reports whether a is a newer backup than b: by Created, then by ID.
func newer(a, b Info) bool {
	if c := a.Created.Compare(b.Created); c != 0 {
		return c > 0
	}
	return a.ID > b.ID
}

func order(a, b Info) int {
	switch {
	case newer(a, b):
		return -1
	case newer(b, a):
		return 1
	}
	return 0
}

// Get is the ficha of id.
func (s Store) Get(id string) (Info, error) {
	if !ValidID(id) {
		return Info{}, badID(id)
	}
	info, ok, err := s.read(id)
	if err != nil {
		return Info{}, err
	}
	if !ok {
		return Info{}, notFound(id)
	}
	return info, nil
}

// Keep makes a backup permanent. The ID does not change.
func (s Store) Keep(id string) (Info, error) {
	return s.change(id, "permanent", func(i *Info) any { i.Permanent = true; return true })
}

// change writes a field of the ficha of a backup, whose new value is what set leaves in the
// Info and returns, if that changes anything. The rest stays as it was written: what a
// later mcsctl may have added, and the size, which tells an archive that was cut (see
// Sized). It fails if what is written would be read in any other way.
func (s Store) change(id, field string, set func(*Info) any) (Info, error) {
	found, err := s.Get(id)
	if err != nil {
		return found, err
	}
	data, err := s.loadFicha(id)
	if err != nil {
		return found, err
	}
	was, ok := parseFicha(id, data)
	var record map[string]json.RawMessage
	if !ok || json.Unmarshal(data, &record) != nil { // it has gone since
		return found, notFound(id)
	}
	want := was
	value := set(&want)
	if reflect.DeepEqual(want, was) {
		return found, nil
	}
	maps.DeleteFunc(record, func(key string, _ json.RawMessage) bool { return strings.EqualFold(key, field) }) // as it is read
	if value != "" {
		if record[field], err = json.Marshal(value); err != nil {
			return found, err
		}
	}
	if data, err = json.MarshalIndent(record, "", "  "); err != nil {
		return found, err
	}
	if after, ok := parseFicha(id, data); !ok || len(data) > maxFicha || !reflect.DeepEqual(after, want) {
		return found, corrupt(s.ficha(id), nil)
	}
	write := s.WriteFicha
	if write == nil {
		write = func(path string, data []byte) error { return fsutil.WriteAtomic(path, data, 0o640) }
	}
	if err := write(s.ficha(id), data); err != nil {
		return found, s.failed(err)
	}
	want.Size = found.Size
	return want, nil
}

// Delete removes the ficha, so that it stops being a backup, and then the archive.
func (s Store) Delete(id string) error {
	if !ValidID(id) {
		return badID(id)
	}
	if err := os.Remove(s.ficha(id)); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return notFound(id)
		}
		return s.failed(err)
	}
	if err := os.Remove(s.Path(id)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return s.failed(err)
	}
	return nil
}

// Query says which page of backups Page returns.
type Query struct {
	Before, After string // IDs; at most one of them
	Limit         int    // 1..MaxPage; 0 is MaxPage
}

// Group is a count of backups and their bytes.
type Group struct {
	Count int   `json:"count"`
	Bytes int64 `json:"bytes"`
}

// Totals are all the backups, not only those of a page.
type Totals struct {
	Temporary Group `json:"temporary"`
	Permanent Group `json:"permanent"`
}

// Page is some backups, newest first.
type Page struct {
	Items  []Info `json:"items"` // newest first
	More   bool   `json:"more"`  // there are older ones than the last
	Totals Totals `json:"totals"`
}

// Page reads the folder once and keeps at most Limit fichas, besides the one it is
// reading. Before and After are the IDs of backups that exist; one that does not gives
// backup.not_found.
func (s Store) Page(q Query) (Page, error) {
	limit := q.Limit
	if limit <= 0 || limit > MaxPage {
		limit = MaxPage
	}
	if q.Before != "" && q.After != "" {
		return Page{}, fail(nil, "backup.two_cursors")
	}
	var cursor Info
	cursorID := q.Before + q.After
	synthetic := false // the cursor is gone: it stands where its ID says
	if cursorID != "" {
		var err error
		if cursor, err = s.Get(cursorID); err != nil {
			e, ok := errors.AsType[*Error](err)
			if !ok || e.Msg.Key != "backup.not_found" {
				return Page{}, err
			}
			created, perr := time.Parse("20060102-150405", cursorID[:15])
			if perr != nil {
				return Page{}, badID(cursorID)
			}
			cursor, synthetic = Info{ID: cursorID, Created: created}, true
		}
	}
	// against is positive if c is newer than the cursor, negative if older.
	against := func(c Info) int {
		if !synthetic {
			return order(cursor, c)
		}
		if d := c.Created.UTC().Truncate(time.Second).Compare(cursor.Created); d != 0 {
			return d
		}
		return strings.Compare(c.ID, cursor.ID)
	}
	after := q.After != ""
	p := Page{Items: []Info{}}
	older := false // after: there is a backup older than the last item
	err := s.each(func(c Info) error {
		g := &p.Totals.Temporary
		if c.permanent() {
			g = &p.Totals.Permanent
		}
		g.Count++
		g.Bytes += c.Size
		s.held(len(p.Items) + 1)
		switch {
		case after && against(c) <= 0:
			older = true
			return nil
		case !after && cursorID != "" && against(c) >= 0:
			return nil
		}
		at, _ := slices.BinarySearchFunc(p.Items, c, order)
		switch {
		case len(p.Items) < limit:
			p.Items = slices.Insert(p.Items, at, c)
		case after && at > 0: // the oldest `limit` of those newer than the cursor
			p.Items = slices.Insert(p.Items[1:], at-1, c)
		case !after && at < limit: // the newest `limit`
			p.Items = slices.Insert(p.Items[:limit-1], at, c)
			p.More = true
		case !after:
			p.More = true
		}
		return nil
	})
	if err != nil {
		return Page{}, err
	}
	if after {
		p.More = older
	}
	return p, nil
}

// Newest is the newest valid backup.
func (s Store) Newest() (Info, bool, error) {
	var best Info
	found := false
	err := s.each(func(c Info) error {
		s.held(2)
		if !found || newer(c, best) {
			best, found = c, true
		}
		return nil
	})
	return best, found, err
}

// Clean removes what an interrupted Create left: .<ID>.tar.gz.part files and
// .<ID>.json.tmp-* files of an interrupted write of a ficha, with a valid ID; nothing
// else. No Create may run meanwhile: it would take what that one is writing. A
// <ID>.tar.gz without a ficha, which a person may have put there, stays: orphan is told
// its path.
func (s Store) Clean(orphan func(archive string)) error {
	var first error
	remove := func(name string) {
		if err := os.Remove(filepath.Join(s.Dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = s.failed(err)
		}
	}
	var doomed []string
	err := s.names(func(name string) error {
		if rest, ok := strings.CutPrefix(name, "."); ok {
			if id, ok := strings.CutSuffix(rest, ".tar.gz.part"); ok && ValidID(id) {
				doomed = append(doomed, name)
			} else if id, tail, ok := strings.Cut(rest, ".json.tmp-"); ok && ValidID(id) && tail != "" {
				doomed = append(doomed, name)
			}
		} else if id, ok := strings.CutSuffix(name, ".tar.gz"); ok && ValidID(id) {
			if _, err := os.Lstat(s.ficha(id)); errors.Is(err, fs.ErrNotExist) {
				orphan(s.Path(id))
			}
		}
		if len(doomed) >= batch { // removed as they come: only a batch is held
			for _, n := range doomed {
				remove(n)
			}
			doomed = doomed[:0]
		}
		return nil
	})
	for _, n := range doomed {
		remove(n)
	}
	if err != nil {
		return err
	}
	return first
}
