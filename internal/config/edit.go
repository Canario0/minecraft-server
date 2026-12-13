package config

import (
	"bytes"
	"os"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/creachadair/tomledit"
	"github.com/creachadair/tomledit/parser"
	"github.com/creachadair/tomledit/transform"
)

type kind int

const (
	kString kind = iota // also durations, which are written as strings
	kInt
	kBool
)

var settings = map[string]kind{
	"server.memory":              kString,
	"server.stop_timeout":        kString,
	"backups.every":              kString,
	"backups.keep_automatic":     kInt,
	"backups.keep_before_change": kInt,
	"backups.warn_players":       kString,
	"backups.stop_server":        kBool,
	"backups.dir":                kString,
	"updates.mode":               kString,
	"updates.check_every":        kString,
	"updates.window":             kString,
	"updates.loader":             kBool,
	"logs.keep_days":             kInt,
	"ui.language":                kString,
	"ui.mouse":                   kBool,
}

// Set changes one setting (key like "server.memory") keeping comments and the
// rest of the file as they are. It fails with ErrChanged if the file is no
// longer the one base was computed from, and writes nothing if the result
// would not be a valid config.
func Set(path string, base Revision, key, value string) error {
	k, ok := settings[key]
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

	val, err := parser.ParseValue(literal(k, value))
	if err != nil {
		return problem("config.invalid", key+": "+err.Error())
	}
	name, _ := parser.ParseKey(key)
	table, leaf := name[:len(name)-1], name[len(name)-1:]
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
	if _, err := parse(out.Bytes()); err != nil {
		return err
	}
	return fsutil.WriteAtomic(path, out.Bytes(), st.Mode().Perm())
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
	return strconv.Quote(value)
}
