package logs

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"os"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
)

const (
	maxLine      = 64 << 10
	block        = 64 << 10
	prefixLength = 4 << 10   // what identifies a file
	maxLookBack  = 256 << 10 // to find the level of a line without one
	ellipsis     = "…"
)

var (
	errDamaged = errors.New("damaged log file")
	levelRe    = regexp.MustCompile(`^\[\d\d:\d\d:\d\d\] \[[^\]]*/(TRACE|DEBUG|INFO|WARN|ERROR|FATAL)\]: `)
)

// levelOf returns the level in the prefix of a line, empty if it has none.
func levelOf(line []byte) string {
	if m := levelRe.FindSubmatch(line[:min(len(line), 512)]); m != nil {
		return string(m[1])
	}
	return ""
}

// rawLine is a line and the offsets where it starts and where the next one does.
type rawLine struct {
	start, end int64
	text       string
	level      string
}

// size is how much of the line can be shown.
func (l rawLine) size() int64 { return min(l.end-l.start, maxLine) }

// lines splits a file. It keeps at most the part of a line that will be shown.
type lines struct {
	r     *bufio.Reader
	start int64 // of the line being read
	pos   int64
	part  []byte
	level string // of the last line
}

// next returns the next complete line. With any error, including io.EOF, the
// start of a line may remain; next goes on with it if there is more to read later.
func (l *lines) next() (rawLine, error) {
	for {
		chunk, err := l.r.ReadSlice('\n')
		l.pos += int64(len(chunk))
		// Two more for the line break, and to know that it has to be cut.
		l.part = append(l.part, chunk[:min(len(chunk), maxLine+2-len(l.part))]...)
		if err == nil {
			return l.take(), nil
		}
		if err != bufio.ErrBufferFull {
			return rawLine{}, err
		}
	}
}

// rest returns the last line of a file that does not end with a line break.
func (l *lines) rest() (rawLine, bool) {
	if l.pos == l.start {
		return rawLine{}, false
	}
	return l.take(), true
}

func (l *lines) take() rawLine {
	text := bytes.TrimSuffix(bytes.TrimSuffix(l.part, []byte("\n")), []byte("\r"))
	if level := levelOf(text); level != "" {
		l.level = level
	}
	mark := ""
	if len(text) > maxLine {
		cut := maxLine - len(ellipsis)
		for back := 0; back < utf8.UTFMax && !utf8.RuneStart(text[cut]); back++ {
			cut--
		}
		text, mark = text[:cut], ellipsis
	}
	line := rawLine{start: l.start, end: l.pos, text: strings.ToValidUTF8(string(text), "\uFFFD") + mark, level: l.level}
	l.start, l.part = l.pos, l.part[:0]
	return line
}

// reader reads one file, of which it keeps only the line being read and, if it is
// compressed, the prefix that identifies it.
type reader struct {
	entry
	ctx  context.Context // nil means no limit
	f    *os.File        // nil if it could not be opened
	at   io.ReaderAt
	size int64 // when it was opened, as it is on disk
	gz   io.Reader
	head []byte // only if compressed
	bad  error  // why nothing can be read
	id   string
	lines
}

// readerAt lets the tests count what is read.
var readerAt = func(f *os.File) io.ReaderAt { return f }

// open returns a reader at the start of a file. One that is not latest.log and
// cannot be read is treated as damaged, so that it does not hide the others.
func (fo *folder) open(ctx context.Context, i int) (*reader, error) {
	e := fo.entries[i]
	r := &reader{entry: e, ctx: ctx}
	f, err := fo.file(e)
	if err == errChanged {
		return nil, err
	}
	if err != nil {
		if e.latest() {
			return nil, unreadable(e.name, err)
		}
		r.bad = err
		return r, nil
	}
	r.f, r.at = f, readerAt(f)
	if info, err := f.Stat(); err == nil {
		r.size = info.Size()
	}
	if !e.compressed() {
		r.identify()
		r.seek(0)
		return r, nil
	}
	gz, err := gzip.NewReader(bufio.NewReaderSize(limited{ctx, f}, block))
	if err != nil {
		r.bad = err
		return r, nil
	}
	r.head = make([]byte, prefixLength)
	n, _ := io.ReadFull(gz, r.head) // gz gives the same error again
	r.head = r.head[:n]
	r.gz = io.MultiReader(bytes.NewReader(r.head), gz)
	r.identify()
	r.r = bufio.NewReaderSize(r.gz, block/2)
	return r, nil
}

func (r *reader) close() {
	if r.f != nil {
		r.f.Close()
	}
}

// limited stops reading when its context ends.
type limited struct {
	ctx context.Context
	r   io.Reader
}

func (l limited) Read(p []byte) (int, error) {
	if l.ctx != nil && l.ctx.Err() != nil {
		return 0, l.ctx.Err()
	}
	return l.r.Read(p)
}

// seek goes to the start of a line of a file that is not compressed.
func (r *reader) seek(offset int64) {
	src := limited{r.ctx, io.NewSectionReader(r.at, offset, math.MaxInt64-offset)}
	r.lines = lines{r: bufio.NewReaderSize(src, block/2), start: offset, pos: offset}
}

// next is lines.next with io.EOF as the only error that comes from a good file.
func (r *reader) next() (rawLine, error) {
	if r.bad != nil {
		return rawLine{}, errDamaged
	}
	l, err := r.lines.next()
	if err == nil || err == io.EOF {
		return l, err
	}
	if r.ctx != nil && r.ctx.Err() != nil {
		return l, r.ctx.Err()
	}
	if r.latest() {
		return l, unreadable(r.name, err)
	}
	return l, errDamaged
}

// prefix returns the first n bytes, or less if there are not so many.
func (r *reader) prefix(n int) []byte {
	if r.bad != nil {
		return nil
	}
	if r.compressed() {
		return r.head[:min(n, len(r.head))]
	}
	buf := make([]byte, n)
	n, _ = r.at.ReadAt(buf, 0)
	return buf[:n]
}

// identify works out the ID again, because a file that was short may have grown.
func (r *reader) identify() {
	r.id = makeID(r.prefix(prefixLength))
}

func (r *reader) matches(id string) bool {
	n := idLength(id)
	return n > 0 && makeID(r.prefix(n)) == id
}

func (r *reader) cursor(offset int64) Cursor {
	if n := idLength(r.id); n < prefixLength && (offset == 0 || offset > int64(n)) {
		r.identify()
	}
	return Cursor{File: r.name, Offset: offset, ID: r.id}
}

func (r *reader) line(l rawLine) Line {
	return Line{Text: l.text, Level: l.level, At: r.cursor(l.end)}
}

// damage is the line that says that the rest of the file cannot be read.
func (r *reader) damage() Line {
	return Line{Text: r.name, Level: Damaged, At: r.cursor(r.pos)}
}

// makeID returns the ID of a file that starts with prefix: its length and a hash.
// It is valid however much the file grows.
func makeID(prefix []byte) string {
	if len(prefix) == 0 {
		return ""
	}
	sum := sha256.Sum256(prefix)
	return strconv.Itoa(len(prefix)) + "-" + hex.EncodeToString(sum[:12])
}

var idRe = regexp.MustCompile(`^([1-9]\d{0,3})-[0-9a-f]{24}$`)

// idLength returns how many bytes an ID is about, 0 if it is not valid.
func idLength(id string) int {
	m := idRe.FindStringSubmatch(id)
	if m == nil {
		return 0
	}
	n, _ := strconv.Atoi(m[1])
	if n > prefixLength {
		return 0
	}
	return n
}

// endsLine reports whether a line of an uncompressed file ends at offset.
func (r *reader) endsLine(offset int64) (bool, error) {
	if offset == 0 || offset == r.size && !r.latest() {
		return true, nil
	}
	if offset > r.size {
		return false, nil
	}
	var b [1]byte
	if _, err := r.at.ReadAt(b[:], offset-1); err != nil {
		return false, r.readError(err)
	}
	return b[0] == '\n', nil
}

// readError is for a part of an uncompressed file that was there.
func (r *reader) readError(err error) error {
	if err == io.EOF { // it was truncated
		return errChanged
	}
	return unreadable(r.name, err)
}

// skip goes to offset, where a line must end. If the file is damaged before that,
// next will say so.
func (r *reader) skip(offset int64) error {
	if r.bad != nil || offset == 0 {
		return nil
	}
	if !r.compressed() {
		ok, err := r.endsLine(offset)
		if err != nil {
			return err
		}
		if !ok {
			return ErrStale
		}
		r.seek(offset)
		r.level, err = r.levelBefore(offset)
		return err
	}
	for r.pos < offset {
		_, err := r.next()
		if err == io.EOF || err == errDamaged && r.pos == offset {
			r.rest()
			break
		}
		if err == errDamaged {
			return nil
		}
		if err != nil {
			return err
		}
	}
	if r.pos != offset {
		return ErrStale
	}
	return nil
}

// levelBefore returns the level of the line that ends at offset. It gives up if
// the line that has it is too far.
func (r *reader) levelBefore(offset int64) (string, error) {
	for _, size := range []int64{4 << 10, maxLookBack} {
		size = min(size, offset)
		buf := make([]byte, size)
		if _, err := r.at.ReadAt(buf, offset-size); err != nil {
			return "", r.readError(err)
		}
		for end := len(buf); end > 0; {
			start := bytes.LastIndexByte(buf[:end-1], '\n') + 1
			if start > 0 || size == offset {
				if level := levelOf(buf[start:end]); level != "" {
					return level, nil
				}
			}
			end = start
		}
		if size == offset {
			break
		}
	}
	return "", nil
}
