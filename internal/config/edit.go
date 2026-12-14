package config

import (
	"bytes"
	"os"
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
}

// settings lists every known key; anything else in the file is rejected.
var settings = map[string]setting{
	"server.memory":              {kind: kString},
	"server.stop_timeout":        {kind: kDuration},
	"server.warn_players":        {kind: kDuration}, // 0 disables the warning
	"backups.every":              {kind: kDuration},
	"backups.keep_automatic":     {kind: kInt},
	"backups.keep_before_change": {kind: kInt},
	"backups.warn_players":       {kind: kDuration},
	"backups.stop_server":        {kind: kBool},
	"backups.dir":                {kind: kString},
	"updates.mode":               {kind: kString},
	"updates.check_every":        {kind: kDuration},
	"updates.window":             {kind: kString},
	"updates.loader":             {kind: kBool},
	"logs.keep_days":             {kind: kInt}, // 0 disables log cleanup
	"ui.language":                {kind: kString},
	"ui.mouse":                   {kind: kBool},
}

// Set changes one setting (key like "server.memory"). Comments, key order and
// untouched values are kept; the formatter may normalise whitespace (for
// example the spacing before trailing comments). It fails with ErrChanged if the file is no
// longer the one base was computed from, and writes nothing if the result
// would not be a valid config.
func Set(path string, base Revision, key, value string) error {
	def, ok := settings[key]
	if !ok {
		return problem("config.unknown_setting", key)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	// Check then rename: an editor saving in between is overwritten.
	if revision(data) != base {
		return ErrChanged
	}
	st, err := os.Stat(path)
	if err != nil {
		return err
	}
	doc, err := tomledit.Parse(bytes.NewReader(data))
	if err != nil {
		return problem("config.invalid", err.Error())
	}

	val, err := parser.ParseValue(literal(def.kind, value))
	if err != nil {
		return problem("config.invalid", key+": "+err.Error())
	}
	name, _ := parser.ParseKey(key)
	table, leaf := name[:len(name)-1], name[len(name)-1:]
	if e := doc.First(table...); e != nil && e.KeyValue != nil {
		return problem("config.inline_table", strings.Join(table, "."))
	}
	if e := doc.First(name...); e != nil && e.KeyValue != nil {
		val.Trailer = e.Value.Trailer
		e.Value = val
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
		return err
	}
	if err := verify(out.Bytes(), name, val.String()); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, out.Bytes(), st.Mode().Perm())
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
