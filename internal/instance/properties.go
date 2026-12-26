// SPDX-License-Identifier: GPL-3.0-only

package instance

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/fsutil"
)

// Property returns a setting from server.properties, or "" if it is not there.
// Without a level-name Minecraft uses "world", and so does this.
func Property(dir, key string) (string, error) {
	path := filepath.Join(dir, "server.properties")
	data, err := fsutil.ReadLinked(path, maxFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", unreadable(path, err)
	}
	props, err := parseProperties(data)
	if err != nil {
		return "", unreadable(path, err)
	}
	v, ok := props[key]
	if !ok && key == "level-name" {
		return "world", nil
	}
	return v, nil
}

// parseProperties reads the format of java.util.Properties. The last value of a
// repeated key wins.
func parseProperties(data []byte) (map[string]string, error) {
	text, _ := decode(data)
	props := map[string]string{}
	for _, line := range logicalLines(text) {
		key, value, err := splitLine(line.text)
		if err != nil {
			return nil, err
		}
		props[key] = value
	}
	return props, nil
}

// decode returns the characters of data and where each one begins in it, with
// one more place for the end.
func decode(data []byte) (text []rune, offsets []int) {
	if utf8.Valid(data) {
		for i, r := range string(data) {
			text, offsets = append(text, r), append(offsets, i)
		}
	} else { // Minecraft falls back to Latin-1
		for i, b := range data {
			text, offsets = append(text, rune(b)), append(offsets, i)
		}
	}
	return text, append(offsets, len(data))
}

// splitLine returns the key and the value of a logical line.
func splitLine(line []rune) (key, value string, err error) {
	end, escaped := 0, false
	for end < len(line) && (escaped || !strings.ContainsRune(" \t\f=:", line[end])) {
		escaped = line[end] == '\\' && !escaped
		end++
	}
	rest := trimBlank(line[end:])
	if len(rest) > 0 && (rest[0] == '=' || rest[0] == ':') {
		rest = trimBlank(rest[1:])
	}
	if key, err = unescape(line[:end]); err != nil {
		return "", "", err
	}
	value, err = unescape(rest)
	return key, value, err
}

// logicalLine is a setting, which can take more than one line of the file.
type logicalLine struct {
	text       []rune // without the backslashes that join lines and the blanks that begin them
	start, end int    // where its lines are in the whole text, without the end of the last one
}

// logicalLines drops comments and blank lines and joins the lines that end in
// an odd number of backslashes with the next one.
func logicalLines(text []rune) []logicalLine {
	var lines []logicalLine
	var cur logicalLine
	begun, joining := false, false
	for pos := 0; pos < len(text); {
		end := pos
		for end < len(text) && text[end] != '\n' && text[end] != '\r' {
			end++
		}
		line := trimBlank(text[pos:end])
		next := end + 1
		if end+1 < len(text) && text[end] == '\r' && text[end+1] == '\n' {
			next++
		}
		start := pos
		pos = min(next, len(text))

		if len(cur.text) == 0 && (len(line) == 0 && !joining || len(line) > 0 && (line[0] == '#' || line[0] == '!')) {
			continue
		}
		if !begun {
			cur.start, begun = start, true
		}
		cur.end = end
		slashes := 0
		for slashes < len(line) && line[len(line)-1-slashes] == '\\' {
			slashes++
		}
		joining = slashes%2 == 1
		if joining {
			line = line[:len(line)-1]
		}
		cur.text = append(cur.text, line...)
		if !joining {
			if len(cur.text) > 0 {
				lines = append(lines, cur)
			}
			cur, begun = logicalLine{}, false
		}
	}
	if len(cur.text) > 0 {
		lines = append(lines, cur)
	}
	return lines
}

func trimBlank(s []rune) []rune {
	for len(s) > 0 && strings.ContainsRune(" \t\f", s[0]) {
		s = s[1:]
	}
	return s
}

func unescape(s []rune) (string, error) {
	var out []uint16 // \u escapes are UTF-16 units: an emoji takes two
	for i := 0; i < len(s); i++ {
		if s[i] != '\\' || i+1 == len(s) {
			out = utf16.AppendRune(out, s[i])
			continue
		}
		i++
		switch s[i] {
		case 't':
			out = append(out, '\t')
		case 'n':
			out = append(out, '\n')
		case 'r':
			out = append(out, '\r')
		case 'f':
			out = append(out, '\f')
		case 'u':
			hex := string(s[i+1 : min(i+5, len(s))])
			n, err := strconv.ParseUint(hex, 16, 16)
			if err != nil || len(hex) != 4 {
				return "", errors.New(`malformed \u escape`)
			}
			out = append(out, uint16(n))
			i += 4
		default:
			out = utf16.AppendRune(out, s[i])
		}
	}
	for i := 0; i < len(out); i++ {
		if !utf16.IsSurrogate(rune(out[i])) {
			continue
		}
		if i+1 == len(out) || utf16.DecodeRune(rune(out[i]), rune(out[i+1])) == utf8.RuneError {
			return "", errors.New(`unpaired surrogate in \u escapes`)
		}
		i++
	}
	return string(utf16.Decode(out)), nil
}

// Revision identifies the exact content of server.properties (sha256, hex). It is
// empty when there is no such file.
type Revision string

// ErrChanged means that server.properties is no longer the one that was read.
var ErrChanged = errors.New("server.properties changed on disk")

// RevisionOf is the Revision of a server.properties with data.
func RevisionOf(data []byte) Revision {
	sum := sha256.Sum256(data)
	return Revision(hex.EncodeToString(sum[:]))
}

// Properties returns the settings in server.properties and its revision. Without
// the file there are none, and its revision is empty.
func Properties(dir string) (map[string]string, Revision, error) {
	data, rev, err := PropertiesFile(dir)
	if err != nil {
		return nil, "", err
	}
	props, err := parseProperties(data)
	if err != nil {
		return nil, "", unreadable(filepath.Join(dir, "server.properties"), err)
	}
	return props, rev, nil
}

// PropertiesFile returns the content of server.properties and its revision. Without
// the file both are empty.
func PropertiesFile(dir string) ([]byte, Revision, error) {
	path := filepath.Join(dir, "server.properties")
	data, err := fsutil.ReadLinked(path, maxFile)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "", nil
	}
	if err != nil {
		return nil, "", unreadable(path, err)
	}
	return data, RevisionOf(data), nil
}

// ParseProperties reads the settings in the content of a server.properties.
func ParseProperties(data []byte) (map[string]string, error) {
	props, err := parseProperties(data)
	if err != nil {
		return nil, problem("instance.bad_properties", err.Error())
	}
	return props, nil
}

// SetProperties changes settings of server.properties, if it is still the one of
// base, and otherwise fails with ErrChanged. Only the line of each setting changes,
// the last one if it is repeated; one that is not there is added at the end. The
// rest of the file stays as it was, byte for byte. Without the file it is first
// created as always, so that the server never starts without a whitelist.
func SetProperties(dir string, base Revision, changes map[string]string) error {
	return edit(dir, base, func(data []byte) ([]byte, error) {
		for _, k := range slices.Sorted(maps.Keys(changes)) {
			data = setLine(data, k, changes[k])
		}
		return data, nil
	})
}

// CompanionDefaults are the settings that Companions can change besides the one it
// is asked for, with the value that Minecraft takes when the file does not have them.
var CompanionDefaults = map[string]string{"enforce-whitelist": "false"}

// Companions returns what goes with key: a whitelist that is
// turned on is also enforced, as when the server was created.
func Companions(key, value string) map[string]string {
	if key == "white-list" && value == "true" {
		return map[string]string{"enforce-whitelist": "true"}
	}
	return nil
}

// ReplaceProperties puts content in place of server.properties, if it is still the
// one of base, and otherwise fails with ErrChanged. Content that Minecraft could
// not read is refused.
func ReplaceProperties(dir string, base Revision, content []byte) error {
	if _, err := ParseProperties(content); err != nil {
		return err
	}
	return edit(dir, base, func([]byte) ([]byte, error) { return content, nil })
}

// PrepareContent is PrepareProperties for ReplaceProperties.
func PrepareContent(dir string, base Revision, content []byte) (fsutil.Write, error) {
	if _, err := ParseProperties(content); err != nil {
		return fsutil.Write{}, err
	}
	return prepare(dir, base, func([]byte) ([]byte, error) { return content, nil })
}

// WithProperty returns data, the content of a server.properties, with key=value.
func WithProperty(data []byte, key, value string) []byte { return setLine(data, key, value) }

// PropertiesPath is where the server.properties of the server in dir is.
func PropertiesPath(dir string) string { return filepath.Join(dir, "server.properties") }

// PrepareProperties returns what SetProperties would write, without writing it: with
// the content that there is now and its mode, so that it can be written along with
// other files. It fails as SetProperties does.
func PrepareProperties(dir string, base Revision, changes map[string]string) (fsutil.Write, error) {
	return prepare(dir, base, func(data []byte) ([]byte, error) {
		for _, k := range slices.Sorted(maps.Keys(changes)) {
			data = setLine(data, k, changes[k])
		}
		return data, nil
	})
}

// edit replaces server.properties with what change makes of it, keeping its mode.
func edit(dir string, base Revision, change func([]byte) ([]byte, error)) error {
	w, err := prepare(dir, base, change)
	if err != nil {
		return err
	}
	if err := fsutil.WriteAtomic(w.Path, w.Data, w.Mode); err != nil && !errors.Is(err, fsutil.ErrNotDurable) {
		return unwritable(w.Path, err)
	}
	return nil
}

// prepare is what edit writes, and what there is.
func prepare(dir string, base Revision, change func([]byte) ([]byte, error)) (fsutil.Write, error) {
	path := filepath.Join(dir, "server.properties")
	data, err := fsutil.ReadLinked(path, maxFile)
	if errors.Is(err, os.ErrNotExist) && base == "" {
		if err := ApplyBaseline(dir, false, false); errors.Is(err, os.ErrExist) {
			return fsutil.Write{}, ErrChanged
		} else if err != nil {
			return fsutil.Write{}, err
		}
		if data, err = fsutil.ReadLinked(path, maxFile); err != nil {
			return fsutil.Write{}, unreadable(path, err)
		}
		base = RevisionOf(data)
	}
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fsutil.Write{}, ErrChanged
	case err != nil:
		return fsutil.Write{}, unreadable(path, err)
	case RevisionOf(data) != base:
		// Check then rename: an editor saving in between is overwritten.
		return fsutil.Write{}, ErrChanged
	}
	info, err := os.Stat(path)
	if err != nil {
		return fsutil.Write{}, unreadable(path, err)
	}
	out, err := change(slices.Clone(data))
	if err != nil {
		return fsutil.Write{}, err
	}
	return fsutil.Write{Path: path, Data: out, Old: data, Mode: info.Mode().Perm()}, nil
}

// setLine writes key=value in the place of the last line of key in data, or at the
// end if there is none.
func setLine(data []byte, key, value string) []byte {
	line := escape(key, true) + "=" + escape(value, false)
	text, offsets := decode(data)
	lines := logicalLines(text)
	for i := len(lines) - 1; i >= 0; i-- {
		if k, _, err := splitLine(lines[i].text); err == nil && k == key {
			start, end := offsets[lines[i].start], offsets[lines[i].end]
			return slices.Concat(data[:start], []byte(line), data[end:])
		}
	}
	newline := "\n"
	if bytes.Contains(data, []byte("\r\n")) {
		newline = "\r\n"
	}
	out := slices.Clone(data)
	if len(out) > 0 && out[len(out)-1] != '\n' && out[len(out)-1] != '\r' {
		out = append(out, newline...)
	}
	// A backslash at the end of the file joins the next line: an empty one takes it, or two
	// if the file ends in \r, which makes one end of line with the first \n.
	for range 2 {
		text, offsets = decode(slices.Concat(out, []byte(line)))
		if lines = logicalLines(text); offsets[lines[len(lines)-1].start] == len(out) {
			break
		}
		out = append(out, newline...)
	}
	return append(out, line+newline...)
}

// escape writes s as java.util.Properties does, all in ASCII.
func escape(s string, key bool) string {
	var b strings.Builder
	for i, u := range utf16.Encode([]rune(s)) {
		switch {
		case u == ' ' && (key || i == 0):
			b.WriteString(`\ `)
		case u == '\t':
			b.WriteString(`\t`)
		case u == '\n':
			b.WriteString(`\n`)
		case u == '\r':
			b.WriteString(`\r`)
		case u == '\f':
			b.WriteString(`\f`)
		case strings.ContainsRune(`\=:#!`, rune(u)):
			b.WriteByte('\\')
			b.WriteByte(byte(u))
		case u < 0x20 || u > 0x7e:
			fmt.Fprintf(&b, `\u%04X`, u)
		default:
			b.WriteByte(byte(u))
		}
	}
	return b.String()
}

// DecodeProperties returns the content of a server.properties as text, to edit it,
// and whether the file is in Latin-1, which Minecraft also accepts.
func DecodeProperties(data []byte) (text string, latin1 bool) {
	if utf8.Valid(data) {
		return string(data), false
	}
	runes, _ := decode(data)
	return string(runes), true
}

// EncodeProperties is the inverse of DecodeProperties. In Latin-1, what it does not
// have is written as a \u escape, as Minecraft does.
func EncodeProperties(text string, latin1 bool) []byte {
	if !latin1 {
		return []byte(text)
	}
	var out []byte
	for _, r := range text {
		if r <= 0xff {
			out = append(out, byte(r))
			continue
		}
		for _, u := range utf16.Encode([]rune{r}) {
			out = fmt.Appendf(out, `\u%04X`, u)
		}
	}
	return out
}
