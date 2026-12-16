package config

import (
	"bytes"
	"maps"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/creachadair/tomledit"
	"github.com/creachadair/tomledit/parser"
	"github.com/creachadair/tomledit/transform"
	"github.com/pelletier/go-toml/v2"
)

type kind int

const (
	kString   kind = iota
	kDuration      // written as a string with a unit
	kInt
	kBool
)

type setting struct {
	kind kind
	min  int // for integers
	// future is for a setting of something that mcsctl does not do yet. A file
	// may have it, but it cannot be changed.
	future bool
}

// settings lists every known key; anything else in the file is rejected.
var settings = map[string]setting{
	"server.memory":              {kind: kString},
	"server.stop_timeout":        {kind: kDuration},
	"server.warn_players":        {kind: kDuration}, // 0 disables the warning
	"backups.every":              {kind: kDuration, future: true},
	"backups.keep_automatic":     {kind: kInt, future: true},
	"backups.keep_before_change": {kind: kInt, future: true},
	"backups.warn_players":       {kind: kDuration, future: true},
	"backups.stop_server":        {kind: kBool, future: true},
	"backups.dir":                {kind: kString, future: true},
	"updates.mode":               {kind: kString, future: true},
	"updates.check_every":        {kind: kDuration, future: true},
	"updates.window":             {kind: kString, future: true},
	"updates.loader":             {kind: kBool, future: true},
	"logs.keep_days":             {kind: kInt, future: true}, // 0 disables log cleanup
	"ui.language":                {kind: kString},
	"ui.mouse":                   {kind: kBool},
}

// known returns the setting called key, if it can be changed.
func known(key string) (setting, error) {
	def, ok := settings[key]
	switch {
	case !ok:
		return def, problem("config.unknown_setting", key)
	case def.future:
		return def, problem("config.not_yet", key)
	}
	return def, nil
}

// Check reports whether Set would accept value for key, without a file.
func Check(key, value string) error {
	def, err := known(key)
	if err != nil {
		return err
	}
	name, _ := parser.ParseKey(key)
	data := "[" + name[:len(name)-1].String() + "]\n" + name[len(name)-1] + " = " + literal(def.kind, value) + "\n"
	return verify([]byte(data), name, literal(def.kind, value))
}

// Replace puts content in place of the file at path, if it is still the one of
// base, and otherwise fails with ErrChanged. Content that is not a valid config is
// refused. The file keeps its mode.
func Replace(path string, base Revision, content []byte) error {
	if len(content) > MaxFile { // it could not be read again
		return tooBig(path)
	}
	if _, err := parse(content); err != nil {
		return err
	}
	data, err := readFile(path)
	if err != nil {
		return err
	}
	if revision(data) != base {
		return ErrChanged
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, content, st.Mode().Perm())
}

// Set changes one setting (key like "server.memory"). Comments, key order and
// untouched values are kept. Usually only the line of the setting changes; when
// it is added, or its value takes more than one line, the formatter may also
// normalise whitespace (for example the spacing before trailing comments). It
// fails with ErrChanged if the file is no longer the one base was computed from,
// and writes nothing if the result would not be a valid config.
//
// Only the settings of what mcsctl already does can be changed.
func Set(path string, base Revision, key, value string) error {
	if _, err := known(key); err != nil {
		return err
	}
	return set(path, base, key, value)
}

// set is Set for any known setting.
func set(path string, base Revision, key, value string) error {
	w, err := prepare(path, base, map[string]string{key: value})
	if err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, w.Data, w.Mode)
}

// Prepare returns what Set would write for each of changes, all in the same file,
// without writing it: with the content that there is now and its mode, so that it
// can be written along with other files. It fails as Set does.
func Prepare(path string, base Revision, changes map[string]string) (fsutil.Write, error) {
	for _, key := range slices.Sorted(maps.Keys(changes)) {
		if _, err := known(key); err != nil {
			return fsutil.Write{}, err
		}
	}
	return prepare(path, base, changes)
}

func prepare(path string, base Revision, changes map[string]string) (fsutil.Write, error) {
	data, err := readFile(path)
	if err != nil {
		return fsutil.Write{}, err
	}
	// Check then rename: an editor saving in between is overwritten.
	if revision(data) != base {
		return fsutil.Write{}, ErrChanged
	}
	st, err := os.Stat(path)
	if err != nil {
		return fsutil.Write{}, err
	}
	out := data
	for _, key := range slices.Sorted(maps.Keys(changes)) {
		if out, err = setIn(out, key, changes[key]); err != nil {
			return fsutil.Write{}, err
		}
	}
	return fsutil.Write{Path: path, Data: out, Old: data, Mode: st.Mode().Perm()}, nil
}

// setIn returns data with key set to value.
func setIn(data []byte, key, value string) ([]byte, error) {
	def, ok := settings[key]
	if !ok {
		return nil, problem("config.unknown_setting", key)
	}
	doc, err := tomledit.Parse(bytes.NewReader(data))
	if err != nil {
		return nil, problem("config.invalid", err.Error())
	}

	val, err := parser.ParseValue(literal(def.kind, value))
	if err != nil {
		return nil, problem("config.invalid", key+": "+err.Error())
	}
	name, _ := parser.ParseKey(key)
	table, leaf := name[:len(name)-1], name[len(name)-1:]
	if e := doc.First(table...); e != nil && e.KeyValue != nil {
		return nil, problem("config.inline_table", strings.Join(table, "."))
	}
	line := 0 // of the setting in data, if it is there
	if e := doc.First(name...); e != nil && e.KeyValue != nil {
		val.Trailer = e.Value.Trailer
		e.Value = val
		line = e.KeyValue.Line
	} else {
		t := transform.FindTable(doc, table...)
		if t == nil {
			doc.Sections = append(doc.Sections, &tomledit.Section{
				Heading: &parser.Heading{Name: parser.Key(table)},
			})
			t = transform.FindTable(doc, table...)
		}
		transform.InsertMapping(t.Section, &parser.KeyValue{Name: parser.Key(leaf), Value: val}, true)
	}

	var out bytes.Buffer
	if err := tomledit.Format(&out, doc); err != nil {
		return nil, err
	}
	if err := verify(out.Bytes(), name, val.String()); err != nil {
		return nil, err
	}
	result := out.Bytes()
	// The formatter changes blanks here and there. Better the file as it was, with
	// only the line of the setting changed, as long as it means the same.
	if only := spliced(data, line, val.String(), val.Trailer); only != nil && sameContent(only, result) {
		result = only
	}
	return result, nil
}

// spliced returns data with a new value in the setting at line (1-based), or nil
// if the line does not look as expected. The key, the blanks and the comment of the
// line are kept. The result must be checked: the line is not parsed.
func spliced(data []byte, line int, literal, comment string) []byte {
	lines := bytes.SplitAfter(data, []byte("\n"))
	if line < 1 || line > len(lines) {
		return nil
	}
	old := string(lines[line-1])
	text := strings.TrimRight(old, "\r\n")
	eq := strings.IndexByte(text, '=')
	if eq < 0 || strings.ContainsAny(text[:eq], `"'`) {
		return nil
	}
	start := eq + 1
	for start < len(text) && (text[start] == ' ' || text[start] == '\t') {
		start++
	}
	end := len(text)
	if comment = strings.TrimRight(comment, "\r"); comment != "" {
		if end = strings.LastIndex(text, comment); end < start {
			return nil
		}
		for end > start && (text[end-1] == ' ' || text[end-1] == '\t') {
			end--
		}
	}
	lines[line-1] = []byte(text[:start] + literal + text[end:] + old[len(text):])
	return bytes.Join(lines, nil)
}

// sameContent reports whether a and b are valid TOML with the same values.
func sameContent(a, b []byte) bool {
	var x, y map[string]any
	return toml.Unmarshal(a, &x) == nil && toml.Unmarshal(b, &y) == nil && reflect.DeepEqual(x, y)
}

// verify checks that the edited file is valid and holds the requested value, so
// that Set cannot report success for an edit that has no effect.
func verify(data []byte, key parser.Key, literal string) error {
	if _, err := parse(data); err != nil {
		return err
	}
	var raw, want map[string]any
	if err := toml.Unmarshal(data, &raw); err != nil {
		return err
	}
	if err := toml.Unmarshal([]byte("v = "+literal), &want); err != nil {
		return err
	}
	var got any = raw
	for _, part := range key {
		m, ok := got.(map[string]any)
		if !ok {
			return problem("config.not_applied", key.String())
		}
		got = m[part]
	}
	if got != want["v"] {
		return problem("config.not_applied", key.String())
	}
	return nil
}

// literal renders value as a TOML value of the given kind. A value that does
// not fit its kind is quoted, so that validation rejects it naming the setting.
func literal(k kind, value string) string {
	switch k {
	case kInt:
		if _, err := strconv.Atoi(value); err == nil {
			return value
		}
	case kBool:
		if b, err := strconv.ParseBool(value); err == nil {
			return strconv.FormatBool(b)
		}
	}
	return tomlString(value)
}
