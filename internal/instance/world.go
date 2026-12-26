// SPDX-License-Identifier: GPL-3.0-only

package instance

import (
	"bufio"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf16"

	"github.com/Canario0/minecraft-server/internal/fsutil"
)

const (
	maxLevelSize  = 64 << 20 // decompressed
	maxLevelDepth = 512

	// The game also limits what the data takes in memory, by its own count:
	// per value at most 48 bytes, plus 64 for a name or 4 in a list, and at most
	// 2 for each byte of its content. valueCost rounds the fixed part up.
	maxLevelCost = 100 << 20
	valueCost    = 128
)

// WorldVersion returns the game version that last saved the world, or "" when
// there is no world yet. A world that is there but cannot be understood is an
// error, and that error never wraps os.ErrNotExist.
func WorldVersion(dir string) (string, error) {
	level, err := Property(dir, "level-name")
	if err != nil {
		return "", err
	}
	if filepath.IsAbs(level) || filepath.Clean(level) == "." || slices.Contains(strings.Split(level, "/"), "..") {
		return "", problem("instance.bad_level_name", filepath.Join(dir, "server.properties"), level)
	}
	world := filepath.Join(dir, level)
	if exists, err := worldExists(dir, level); err != nil {
		return "", unreadable(world, err)
	} else if !exists {
		return "", nil
	}

	path := filepath.Join(world, "level.dat")
	f, _, err := fsutil.OpenLinked(path, math.MaxInt64)
	if errors.Is(err, os.ErrNotExist) {
		// Minecraft would fall back to level.dat_old, or build a new world over
		// the old chunks.
		entries, err := os.ReadDir(world)
		if err != nil {
			return "", unreadable(world, err)
		}
		for _, e := range entries {
			if e.Name() != "session.lock" { // created before anything else
				return "", problem("instance.no_level_dat", world)
			}
		}
		return "", nil
	}
	if err != nil {
		return "", unreadable(path, err)
	}
	defer f.Close()
	v, err := levelVersion(f)
	if err != nil {
		return "", unreadable(path, err)
	}
	return v, nil
}

// worldExists looks at each step of the path, so that a link to a disk that is
// not mounted is an error and not a missing world.
func worldExists(dir, level string) (bool, error) {
	if _, err := os.Stat(dir); err != nil {
		return false, err
	}
	path := dir
	for _, name := range strings.Split(filepath.Clean(level), "/") {
		path = filepath.Join(path, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return false, nil
		} else if err != nil {
			return false, err
		}
		if _, err := os.Stat(path); err != nil {
			return false, err
		}
	}
	return true, nil
}

var (
	errNoVersion = errors.New("it does not say which game version saved it")
	errTooBig    = errors.New("too much data")
	errNBT       = errors.New("malformed NBT data")
	errString    = errors.New("malformed string in NBT data")
	errTrailing  = errors.New("unexpected data at the end")
)

const (
	tagEnd      = 0
	tagString   = 8
	tagList     = 9
	tagCompound = 10
)

// levelVersion reads Data.Version.Name from a level.dat. It goes through the
// whole file, so damage anywhere in it is an error.
//
// It must refuse whatever the game's own reader refuses: in that case the game
// silently opens level.dat_old instead, which may be of another version.
func levelVersion(r io.Reader) (string, error) {
	file := bufio.NewReader(r)
	head, err := file.Peek(4)
	if err != nil {
		return "", noEOF(err)
	}
	if head[3]&^0x1d != 0 { // header checksum or reserved flags: never in a level.dat
		return "", gzip.ErrHeader
	}
	z, err := gzip.NewReader(file)
	if err != nil {
		return "", noEOF(err)
	}
	z.Multistream(false) // Java may stop at the end of the first member
	limited := &io.LimitedReader{R: z, N: maxLevelSize}
	n := &nbtReader{r: bufio.NewReader(limited)}
	err = n.root()
	if err == nil {
		// Reading up to the end also verifies the gzip checksum.
		if err = atEOF(n.r); err == nil {
			err = atEOF(file)
		}
	}
	if limited.N == 0 || n.values*valueCost+2*(maxLevelSize-limited.N) > maxLevelCost {
		return "", errTooBig
	}
	if err != nil {
		return "", noEOF(err)
	}
	if n.version == "" || strings.ContainsFunc(n.version, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return "", errNoVersion
	}
	return n.version, nil
}

func atEOF(r io.ByteReader) error {
	switch _, err := r.ReadByte(); err {
	case nil:
		return errTrailing
	case io.EOF:
		return nil
	default:
		return err
	}
}

func noEOF(err error) error {
	if err == io.EOF {
		return io.ErrUnexpectedEOF
	}
	return err
}

// nbtReader walks NBT data and keeps only the version name.
type nbtReader struct {
	r       *bufio.Reader
	values  int64 // tags and list elements seen
	version string
}

// count adds values to the total and stops as soon as they alone cost too much.
func (n *nbtReader) count(values int64) error {
	n.values += values
	if n.values*valueCost > maxLevelCost {
		return errTooBig
	}
	return nil
}

func (n *nbtReader) root() error {
	typ, err := n.r.ReadByte()
	if err != nil {
		return err
	}
	if typ != tagCompound {
		return errNBT
	}
	// The game always writes an empty name here.
	if name, err := n.str(); err != nil {
		return err
	} else if name != "" {
		return errNBT
	}
	if err := n.count(1); err != nil {
		return err
	}
	return n.compound(1, []string{"Data", "Version", "Name"})
}

// compound reads a compound's tags. want is the path from here to the version
// name, or nil outside of it.
func (n *nbtReader) compound(depth int, want []string) error {
	if depth > maxLevelDepth {
		return errNBT
	}
	found := false
	for {
		typ, err := n.r.ReadByte()
		if err != nil {
			return err
		}
		if typ == tagEnd {
			return nil
		}
		if err := n.count(1); err != nil {
			return err
		}
		name, err := n.str()
		if err != nil {
			return err
		}
		if len(want) == 0 || name != want[0] {
			if err := n.skip(typ, depth); err != nil {
				return err
			}
			continue
		}
		if found {
			return errNBT // which of the two counts is anyone's guess
		}
		found = true
		switch {
		case len(want) > 1 && typ == tagCompound:
			err = n.compound(depth+1, want[1:])
		case len(want) == 1 && typ == tagString:
			n.version, err = n.str()
		default:
			err = errNoVersion
		}
		if err != nil {
			return err
		}
	}
}

func (n *nbtReader) skip(typ byte, depth int) error {
	switch typ {
	case 1: // byte
		return n.discard(1)
	case 2: // short
		return n.discard(2)
	case 3, 5: // int, float
		return n.discard(4)
	case 4, 6: // long, double
		return n.discard(8)
	case 7: // byte array
		return n.skipArray(1)
	case 11: // int array
		return n.skipArray(4)
	case 12: // long array
		return n.skipArray(8)
	case tagString:
		_, err := n.str()
		return err
	case tagList:
		return n.skipList(depth + 1)
	case tagCompound:
		return n.compound(depth+1, nil)
	}
	return errNBT
}

func (n *nbtReader) skipArray(size int64) error {
	count, err := n.length()
	if err != nil {
		return err
	}
	return n.discard(count * size)
}

func (n *nbtReader) skipList(depth int) error {
	if depth > maxLevelDepth {
		return errNBT
	}
	typ, err := n.r.ReadByte()
	if err != nil {
		return err
	}
	count, err := n.length()
	if err != nil {
		return err
	}
	if typ == tagEnd && count > 0 {
		return errNBT
	}
	if err := n.count(count); err != nil {
		return err
	}
	for range count {
		if err := n.skip(typ, depth); err != nil {
			return err
		}
	}
	return nil
}

func (n *nbtReader) length() (int64, error) {
	var b [4]byte
	if _, err := io.ReadFull(n.r, b[:]); err != nil {
		return 0, err
	}
	v := int32(binary.BigEndian.Uint32(b[:]))
	if v < 0 {
		return 0, errNBT
	}
	return int64(v), nil
}

func (n *nbtReader) str() (string, error) {
	var l [2]byte
	if _, err := io.ReadFull(n.r, l[:]); err != nil {
		return "", err
	}
	b := make([]byte, binary.BigEndian.Uint16(l[:]))
	if _, err := io.ReadFull(n.r, b); err != nil {
		return "", err
	}
	return decodeUTF(b)
}

// decodeUTF decodes a string as Java's DataInputStream.readUTF does: UTF-16
// units of one to three bytes each. Standard UTF-8 for characters that need four
// bytes is malformed, while overlong forms and lone surrogates are fine.
func decodeUTF(b []byte) (string, error) {
	units := make([]uint16, 0, len(b))
	next := func(i int) (uint16, bool) {
		if i >= len(b) || b[i]&0xc0 != 0x80 {
			return 0, false
		}
		return uint16(b[i] & 0x3f), true
	}
	for i := 0; i < len(b); {
		c := uint16(b[i])
		switch {
		case c < 0x80:
			units = append(units, c)
			i++
		case c>>5 == 0b110:
			c2, ok := next(i + 1)
			if !ok {
				return "", errString
			}
			units = append(units, c&0x1f<<6|c2)
			i += 2
		case c>>4 == 0b1110:
			c2, ok2 := next(i + 1)
			c3, ok3 := next(i + 2)
			if !ok2 || !ok3 {
				return "", errString
			}
			units = append(units, c&0x0f<<12|c2<<6|c3)
			i += 3
		default:
			return "", errString
		}
	}
	return string(utf16.Decode(units)), nil
}

func (n *nbtReader) discard(count int64) error {
	_, err := io.CopyN(io.Discard, n.r, count)
	return err
}
