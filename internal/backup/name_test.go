// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"unicode/utf8"
)

func TestCleanName(t *testing.T) {
	sixty := strings.Repeat("ñ", 60)
	for in, want := range map[string]string{
		"":                            "",
		"   ":                         "",
		"Antes de la boda":            "Antes de la boda",
		"  two   spaces  ":            "two spaces",
		"a b　c":                       "a b c",
		sixty:                         sixty,
		" " + sixty + " ":             sixty,
		"世界 🏰":                        "世界 🏰",
		"👨‍👩‍👧 family":                "👨‍👩‍👧 family",
		"❤️":                          "❤️",
		`<b>"quotes" & 'more' %s \ /`: `<b>"quotes" & 'more' %s \ /`,
	} {
		if got, err := CleanName(in); err != nil || got != want {
			t.Errorf("%q: %q %v, want %q", in, got, err, want)
		}
	}
	for _, bad := range []string{
		sixty + "x", "a\nb", "a\n", "a\tb", "a\rb", "\x1b[31mred", "a\x00b", "a‮b", "a​b", "a b", "a\u0085b", "\xff", "a⠀b",
		"", "‍", "️",
	} {
		if got, err := CleanName(bad); key(err) != "backup.bad_name" || got != "" {
			t.Errorf("%q: %q %v", bad, got, err)
		}
	}
}

func readBack(t *testing.T, s Store, id string) string {
	t.Helper()
	data, err := os.ReadFile(s.ficha(id))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestRename(t *testing.T) {
	s := newStore(t)
	for _, kind := range []Kind{Automatic, Manual} {
		a := put(t, s, at(0, kind, "AAAAA"), 5)
		before, _ := os.Stat(s.Path(a.ID))
		got, err := s.Rename(a.ID, "  Antes de   la boda ")
		if err != nil || got.Name != "Antes de la boda" || got.ID != a.ID || got.Permanent != a.Permanent || got.Kind != kind {
			t.Fatalf("%+v %v", got, err)
		}
		if again, err := s.Get(a.ID); err != nil || again.Name != got.Name {
			t.Errorf("read again: %+v %v", again, err)
		}
		if after, _ := os.Stat(s.Path(a.ID)); !after.ModTime().Equal(before.ModTime()) || !os.SameFile(before, after) {
			t.Error("the archive was touched")
		}
		if fi, _ := os.Stat(s.ficha(a.ID)); fi.Mode().Perm() != 0o640 {
			t.Errorf("mode %v", fi.Mode())
		}
		if got, err = s.Rename(a.ID, ""); err != nil || got.Name != "" || strings.Contains(readBack(t, s, a.ID), `"name"`) {
			t.Errorf("removed: %+v %v\n%s", got, err, readBack(t, s, a.ID))
		}
	}
	p, err := s.Page(Query{})
	if err != nil || len(p.Items) != 1 {
		t.Errorf("%+v %v", p, err)
	}
}

func TestRenameRefuses(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(0, Automatic, "AAAAA"), 5)
	if _, err := s.Rename(a.ID, "one"); err != nil {
		t.Fatal(err)
	}
	was := readBack(t, s, a.ID)
	for _, tt := range [][3]string{
		{"../x", "x", "backup.bad_id"},
		{"20261216-120000-NONEX", "x", "backup.not_found"},
		{a.ID, "a\nb", "backup.bad_name"},
		{a.ID, strings.Repeat("x", 61), "backup.bad_name"},
	} {
		if _, err := s.Rename(tt[0], tt[1]); key(err) != tt[2] {
			t.Errorf("%q: %v", tt, err)
		}
	}
	s.WriteFicha = func(string, []byte) error { return syscall.ENOSPC }
	if _, err := s.Rename(a.ID, "two"); key(err) != "backup.disk_full" {
		t.Errorf("a full disk: %v", err)
	}
	s.WriteFicha = nil
	if os.Getuid() != 0 {
		os.Chmod(s.Dir, 0o550)
		if _, err := s.Rename(a.ID, "two"); key(err) != "backup.cannot_write" {
			t.Errorf("a folder that cannot be written: %v", err)
		}
		os.Chmod(s.Dir, 0o750)
	}
	if got := readBack(t, s, a.ID); got != was || len(names(t, s.Dir)) != 2 {
		t.Errorf("the record changed: %v\n%s", names(t, s.Dir), got)
	}
}

// The size in the record tells an archive that was cut, so a change of the record keeps it.
func TestChangingTheRecordKeepsItsSize(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(0, Automatic, "AAAAA"), 5)
	os.WriteFile(s.Path(a.ID), []byte("cut"), 0o640)
	if got, err := s.Rename(a.ID, "x"); err != nil || got.Size != 3 {
		t.Errorf("%+v %v", got, err)
	}
	if _, err := s.Keep(a.ID); err != nil {
		t.Fatal(err)
	}
	if err := s.Sized(a.ID); key(err) != "backup.corrupt" {
		t.Errorf("the archive passes for whole: %v", err)
	}
}

// A later mcsctl may write more in the record than this one knows.
func TestChangingTheRecordKeepsWhatItDoesNotKnow(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(0, Automatic, "AAAAA"), 5)
	was := strings.Replace(readBack(t, s, a.ID), "{", `{"future": {"n": 12345678901234567890, "t": "<é>"},`, 1)
	if err := os.WriteFile(s.ficha(a.ID), []byte(was), 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Rename(a.ID, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Keep(a.ID); err != nil {
		t.Fatal(err)
	}
	var want, got map[string]json.RawMessage
	if err := errors.Join(json.Unmarshal([]byte(was), &want), json.Unmarshal([]byte(readBack(t, s, a.ID)), &got)); err != nil {
		t.Fatal(err)
	}
	want["name"], want["permanent"] = json.RawMessage(`"x"`), json.RawMessage("true")
	read := func(raw json.RawMessage) (v any) {
		d := json.NewDecoder(bytes.NewReader(raw))
		d.UseNumber()
		d.Decode(&v)
		return v
	}
	if len(got) != len(want) {
		t.Errorf("%d fields, not %d", len(got), len(want))
	}
	for field, raw := range want {
		if !reflect.DeepEqual(read(got[field]), read(raw)) {
			t.Errorf("%s: %s, not %s", field, got[field], raw)
		}
	}
	if info, err := s.Get(a.ID); err != nil || info.Name != "x" || !info.Permanent {
		t.Errorf("%+v %v", info, err)
	}
}

// A record that a person wrote may be read in another way once it is written again: then it
// stays as it is.
func TestARecordThatWouldChangeStays(t *testing.T) {
	for name, tt := range map[string]struct{ old, new string }{
		"permanent twice":    {`"permanent":false`, `"permanent":false,"Permanent":true`},
		"the size twice":     {`"size":5`, `"size":7,"Size":5`},
		"the loader twice":   {`"loader":""`, `"loader":"paper","LOADER":"fabric"`},
		"too big afterwards": {`"loader":""`, `"loader":"","future":[1` + strings.Repeat(",1", 300_000) + `]`},
	} {
		s := newStore(t)
		a := put(t, s, at(0, Automatic, "AAAAA"), 5)
		was := strings.Replace(readBack(t, s, a.ID), tt.old, tt.new, 1)
		if !strings.Contains(was, tt.new) {
			t.Fatalf("%s: no %s in %s", name, tt.old, was)
		}
		if err := os.WriteFile(s.ficha(a.ID), []byte(was), 0o640); err != nil {
			t.Fatal(err)
		}
		before, err := s.Get(a.ID)
		if err != nil {
			t.Fatal(name, err)
		}
		if _, err := s.Rename(a.ID, "x"); key(err) != "backup.corrupt" {
			t.Errorf("%s: %v", name, err)
		}
		if after, err := s.Get(a.ID); err != nil || !reflect.DeepEqual(after, before) || readBack(t, s, a.ID) != was {
			t.Errorf("%s: it was %+v, and is %+v %v", name, before, after, err)
		}
	}
}

func TestNameInTheRecord(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(0, Manual, "AAAAA"), 5)
	if got, err := s.Get(a.ID); err != nil || got.Name != "" {
		t.Errorf("of an older version: %+v %v", got, err)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(readBack(t, s, a.ID)), &record); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name any
		want string
	}{
		{"\x1b[31mred\x1b[0m\nline  two", "redline two"},
		{strings.Repeat("世", 90), strings.Repeat("世", 60)},
		{strings.Repeat("a ", 60), strings.TrimSpace(strings.Repeat("a ", 30))},
		{7, ""}, {[]string{"a"}, ""}, {map[string]any{"a": 1}, ""}, {nil, ""}, {"‮", ""}, {"‍", ""}, {" ok ", "ok"},
	} {
		record["name"] = tt.name
		data, _ := json.Marshal(record)
		writeFile(filepath.Join(s.Dir, a.ID+".json"), string(data))
		p, err := s.Page(Query{})
		if err != nil || len(p.Items) != 1 || p.Items[0].Name != tt.want || p.Items[0].Kind != Manual {
			t.Errorf("%v: %+v %v, want %q", tt.name, p.Items, err, tt.want)
		}
	}
	record["name"] = strings.Repeat("é", 90)
	data, _ := json.Marshal(record)
	writeFile(filepath.Join(s.Dir, a.ID+".json"), string(data))
	if got, _ := s.Get(a.ID); utf8.RuneCountInString(got.Name) != NameMost {
		t.Errorf("%q", got.Name)
	}
	if got, err := s.Rename(a.ID, "good"); err != nil || got.Name != "good" {
		t.Errorf("a bad name cannot be replaced: %+v %v", got, err)
	}
}

func TestCreateWithAName(t *testing.T) {
	s := newStore(t)
	info := someInfo
	info.ID, info.Name = "", "Antes de la boda"
	got, err := s.Create(t.Context(), Source{Dir: server(t)}, info, CreateOptions{})
	if err != nil || got.Name != info.Name {
		t.Fatalf("%+v %v", got, err)
	}
	if again, err := s.Get(got.ID); err != nil || again.Name != info.Name {
		t.Errorf("%+v %v", again, err)
	}
	f, err := os.Open(s.Path(got.ID))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	zr, err := gzip.NewReader(f)
	if err != nil {
		t.Fatal(err)
	}
	for tr := tar.NewReader(zr); ; {
		h, err := tr.Next()
		if err != nil {
			t.Fatalf("no manifest: %v", err)
		}
		if h.Name == ArchiveManifest {
			if data, _ := io.ReadAll(tr); strings.Contains(string(data), `"name"`) {
				t.Errorf("the name is in the archive:\n%s", data)
			}
			return
		}
	}
}
