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
	"os"
	"path/filepath"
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
}

// CreateOptions are for tests, except Progress.
type CreateOptions struct {
	Progress  Progress
	Copied    func(rel string)                     // tests only
	Wrap      func(io.Writer) io.Writer            // tests only: what the archive is written through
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

// Create writes .<ID>.tar.gz.part, hashing it while it is written, syncs it, renames it,
// verifies it whole with Check and that sum as want.SHA256, and only then writes
// <ID>.json. On any error nothing of it is left. info.ID and info.Created are made if
// they are empty; Permanent follows Kind.
func (s Store) Create(ctx context.Context, src Source, info Info, o CreateOptions) (Info, error) {
	if info.Created.IsZero() {
		info.Created = time.Now().UTC()
	}
	if info.ID == "" {
		info.ID = NewID(info.Created)
	}
	if !ValidID(info.ID) {
		return info, badID(info.ID)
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
	info, err = Write(ctx, zw, src, info, o.Progress, o.Copied)
	if err != nil {
		return info, err
	}
	if err := zw.Close(); err != nil {
		return info, err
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
	if err := os.Rename(s.part(info.ID), s.Path(info.ID)); err != nil {
		return info, err
	}
	if err := syncDir(s.Dir); err != nil {
		return info, err
	}
	if _, err := Check(ctx, s.Path(info.ID), info); err != nil {
		return info, err
	}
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
	return info, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

// read is the ficha of id, if it is a backup: a readable ficha that is of that ID, with
// its archive a regular file beside it.
func (s Store) read(id string) (Info, bool) {
	data, err := fsutil.ReadRegular(s.ficha(id), maxFicha)
	if err != nil {
		return Info{}, false
	}
	var info Info
	if json.Unmarshal(data, &info) != nil || info.ID != id {
		return Info{}, false
	}
	if fi, err := os.Lstat(s.Path(id)); err != nil || !fi.Mode().IsRegular() {
		return Info{}, false
	}
	return info, true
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
		if info, ok := s.read(id); ok {
			return fn(info)
		}
		return nil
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
	info, ok := s.read(id)
	if !ok {
		return Info{}, notFound(id)
	}
	return info, nil
}

// Keep makes a backup permanent. The ID does not change.
func (s Store) Keep(id string) (Info, error) {
	info, err := s.Get(id)
	if err != nil {
		return info, err
	}
	if info.Permanent {
		return info, nil
	}
	info.Permanent = true
	data, err := json.MarshalIndent(info, "", "  ")
	if err != nil {
		return info, err
	}
	if err := fsutil.WriteAtomic(s.ficha(id), data, 0o640); err != nil {
		return info, s.failed(err)
	}
	return info, nil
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
		return Page{}, badID(q.After)
	}
	var cursor Info
	cursorID := q.Before + q.After
	if cursorID != "" {
		var err error
		if cursor, err = s.Get(cursorID); err != nil {
			return Page{}, err
		}
	}
	after := q.After != ""
	p := Page{Items: []Info{}}
	err := s.each(func(c Info) error {
		g := &p.Totals.Temporary
		if c.permanent() {
			g = &p.Totals.Permanent
		}
		g.Count++
		g.Bytes += c.Size
		s.held(len(p.Items) + 1)
		switch {
		case after && !newer(c, cursor):
			return nil
		case !after && cursorID != "" && !newer(cursor, c):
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
		p.More = true // the cursor itself is older than the last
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
// <ID>.tar.gz archives without a ficha, with a valid ID; nothing else. Call it when no
// Create is running.
func (s Store) Clean() error {
	var first error
	remove := func(name string) {
		if err := os.Remove(filepath.Join(s.Dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) && first == nil {
			first = s.failed(err)
		}
	}
	var doomed []string
	err := s.names(func(name string) error {
		if id, ok := strings.CutPrefix(name, "."); ok {
			if id, ok := strings.CutSuffix(id, ".tar.gz.part"); ok && ValidID(id) {
				doomed = append(doomed, name)
			}
		} else if id, ok := strings.CutSuffix(name, ".tar.gz"); ok && ValidID(id) {
			if _, err := os.Lstat(s.ficha(id)); errors.Is(err, fs.ErrNotExist) {
				doomed = append(doomed, name)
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
