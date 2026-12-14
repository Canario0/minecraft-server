package logs

import (
	"cmp"
	"errors"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	folderName = "logs"
	latestLog  = "latest.log"

	// How often and for how long to look again at a folder that keeps changing. A
	// rotation takes milliseconds.
	changePause = 10 * time.Millisecond
	changeTries = 200
)

// errChanged means that a file is no longer where it was listed.
var errChanged = errors.New("the log files changed meanwhile")

// entry is a file with lines. Minecraft writes latest.log and renames it to
// DATE-N.log when it starts and at midnight. Then it compresses it as
// DATE-N.log.gz and removes the other one. After seven in the same day it deletes
// the first one and renumbers the rest, so no name identifies a content.
type entry struct {
	name  string
	info  fs.FileInfo
	date  string // empty for latest.log
	index int
}

func (e entry) latest() bool     { return e.date == "" }
func (e entry) compressed() bool { return strings.HasSuffix(e.name, ".gz") }

var rotatedName = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})-(0|[1-9]\d{0,8})\.log(\.gz)?$`)

// parseName returns an entry without info, if name is one that Minecraft uses.
func parseName(name string) (entry, bool) {
	if name == latestLog {
		return entry{name: name}, true
	}
	m := rotatedName.FindStringSubmatch(name)
	if m == nil {
		return entry{}, false
	}
	index, err := strconv.Atoi(m[2])
	return entry{name: name, date: m[1], index: index}, err == nil
}

// compare orders by age, the oldest first.
func compare(a, b entry) int {
	if a.latest() || b.latest() {
		return cmp.Compare(b2i(a.latest()), b2i(b.latest()))
	}
	return cmp.Or(cmp.Compare(a.date, b.date), cmp.Compare(a.index, b.index))
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

// folder is what there was in logs/ at one moment, the oldest first. Opening an
// entry fails with errChanged if it is not that file any more.
type folder struct {
	root    *os.Root // nil if there is no folder
	entries []entry
}

func (fo *folder) close() {
	if fo.root != nil {
		fo.root.Close()
	}
}

// openFolder lists the logs of the server in dir. It looks until it sees the same
// twice, because a listing made during a rotation can miss a file or have it
// twice.
func openFolder(dir string) (*folder, error) {
	var last *folder
	for range changeTries {
		fo, err := readFolder(dir)
		if err != nil {
			if last != nil {
				last.close()
			}
			return nil, err
		}
		if last != nil {
			last.close()
			if slices.EqualFunc(last.entries, fo.entries, sameEntry) {
				return fo, nil
			}
			time.Sleep(time.Millisecond)
		}
		last = fo
	}
	last.close()
	return nil, ErrBusy
}

func sameEntry(a, b entry) bool {
	return a.name == b.name && os.SameFile(a.info, b.info) &&
		(a.latest() || a.info.ModTime().Equal(b.info.ModTime()))
}

// namesRead lets the tests change the folder in the middle of a listing.
var namesRead = func() {}

func readFolder(dir string) (*folder, error) {
	// A Root does not follow links that leave the server's folder.
	server, err := os.OpenRoot(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return &folder{}, nil
	}
	if err != nil {
		return nil, unreadable(folderName, err)
	}
	defer server.Close()
	root, err := server.OpenRoot(folderName)
	if errors.Is(err, fs.ErrNotExist) {
		return &folder{}, nil
	}
	if err != nil {
		return nil, unreadable(folderName, err)
	}
	fo := &folder{root: root}
	d, err := root.Open(".")
	if err == nil {
		var names []string
		names, err = d.Readdirnames(-1)
		d.Close()
		namesRead()
		fo.add(names)
	}
	if err != nil {
		root.Close()
		return nil, unreadable(folderName, err)
	}
	return fo, nil
}

func (fo *folder) add(names []string) {
	for _, name := range names {
		e, ok := parseName(name)
		if !ok {
			continue
		}
		info, err := fo.root.Lstat(name)
		if err != nil || !info.Mode().IsRegular() {
			continue
		}
		e.info = info
		fo.entries = append(fo.entries, e)
	}
	slices.SortFunc(fo.entries, func(a, b entry) int {
		return cmp.Or(compare(a, b), cmp.Compare(a.name, b.name))
	})
	// While the .log is there, the .gz of the same rotation may be incomplete.
	fo.entries = slices.CompactFunc(fo.entries, func(a, b entry) bool { return compare(a, b) == 0 })
}

// file opens an entry.
func (fo *folder) file(e entry) (*os.File, error) {
	// O_NONBLOCK so that a pipe put there meanwhile cannot hold us.
	f, err := fo.root.OpenFile(e.name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, errChanged
	}
	if err != nil {
		return nil, err
	}
	info, err := f.Stat()
	if err == nil && !os.SameFile(info, e.info) {
		err = errChanged
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// locate returns the index of the file that c is about, which may have another
// name by now, or ErrStale if it is not there or could be more than one.
func (fo *folder) locate(c Cursor) (int, error) {
	want, ok := parseName(c.File)
	if !ok {
		return 0, ErrCursor
	}
	named := slices.IndexFunc(fo.entries, func(e entry) bool { return compare(e, want) == 0 })
	if c.ID == "" {
		if named < 0 {
			return -1, ErrStale
		}
		return named, nil
	}
	if named >= 0 {
		ok, err := fo.matches(named, c.ID)
		if err != nil {
			return 0, err
		}
		// The start of a short latest.log may well be that of the next one.
		if ok && (!want.latest() || idLength(c.ID) == prefixLength) {
			return named, nil
		}
	}
	return fo.search(c.ID, len(fo.entries))
}

// search looks for the only file before end whose content has that ID. With
// ErrStale it returns the newest of them if there are several, or -1.
func (fo *folder) search(id string, end int) (int, error) {
	found := -1
	for i := end - 1; i >= 0; i-- {
		ok, err := fo.matches(i, id)
		switch {
		case err != nil:
			return 0, err
		case !ok:
		case idLength(id) == prefixLength:
			return i, nil
		case found >= 0:
			return found, ErrStale
		default:
			found = i
		}
	}
	if found < 0 {
		return -1, ErrStale
	}
	return found, nil
}

// locateReader returns what search does for the file of r, a latest.log that has
// been renamed or any older one.
func (fo *folder) locateReader(r *reader) (int, error) {
	c := r.cursor(0)
	if !r.latest() {
		return fo.locate(c)
	}
	if c.ID == "" {
		return -1, ErrStale
	}
	end := len(fo.entries)
	if end > 0 && fo.entries[end-1].latest() {
		end--
	}
	return fo.search(c.ID, end)
}

func (fo *folder) matches(i int, id string) (bool, error) {
	r, err := fo.open(nil, i)
	if err != nil {
		return false, err
	}
	defer r.close()
	return r.matches(id), nil
}
