// SPDX-License-Identifier: GPL-3.0-only

package instance

import (
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// odd is a server.properties as it can be found: Windows line ends, comments, a
// repeated key, text that is not ASCII and a value that goes on in the next line.
const odd = "#Minecraft server properties\r\n" +
	"#Mon Dec 15 10:00:00 CET 2026\r\n" +
	"max-players=20\r\n" +
	"motd=Café\r\n" +
	"! another comment\r\n" +
	"level-seed=12\\\r\n" +
	"   34\r\n" +
	"\r\n" +
	"max-players = 30\r\n" +
	"difficulty=easy" // no line end

func writeProperties(t *testing.T, content string, mode os.FileMode) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readProperties(t *testing.T, dir string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "server.properties"))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func setWithCompanions(dir string, base Revision, key, value string) error {
	changes := map[string]string{key: value}
	maps.Copy(changes, Companions(key, value))
	return SetProperties(dir, base, changes)
}

func set(t *testing.T, dir, key, value string) {
	t.Helper()
	_, rev, err := Properties(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := setWithCompanions(dir, rev, key, value); err != nil {
		t.Fatal(err)
	}
}

func TestSetPropertyKeepsTheRest(t *testing.T) {
	dir := writeProperties(t, odd, 0o640)
	props, rev, err := Properties(dir)
	if err != nil || rev == "" {
		t.Fatal(rev, err)
	}
	if props["max-players"] != "30" || props["motd"] != "Café" || props["level-seed"] != "1234" || props["difficulty"] != "easy" {
		t.Errorf("read %v", props)
	}

	set(t, dir, "max-players", "10")
	want := strings.Replace(odd, "max-players = 30", "max-players=10", 1)
	if got := readProperties(t, dir); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	if props, _, _ := Properties(dir); props["max-players"] != "10" {
		t.Errorf("max-players = %q", props["max-players"])
	}
	if info, _ := os.Stat(filepath.Join(dir, "server.properties")); info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", info.Mode())
	}

	// A key that goes on in the next line is one line.
	set(t, dir, "level-seed", "99")
	want = strings.Replace(want, "level-seed=12\\\r\n   34", "level-seed=99", 1)
	if got := readProperties(t, dir); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}

	// One that is not there goes at the end, in a line of its own.
	set(t, dir, "view-distance", "12")
	want += "\r\nview-distance=12\r\n"
	if got := readProperties(t, dir); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}

	// What is not ASCII is written as Minecraft does, and read back the same.
	set(t, dir, "motd", "Café ☕ = #1: 🎮")
	want = strings.Replace(want, "motd=Café", `motd=Caf\u00E9 \u2615 \= \#1\: \uD83C\uDFAE`, 1)
	if got := readProperties(t, dir); got != want {
		t.Errorf("got\n%q\nwant\n%q", got, want)
	}
	if props, _, _ := Properties(dir); props["motd"] != "Café ☕ = #1: 🎮" {
		t.Errorf("motd = %q", props["motd"])
	}
	set(t, dir, "motd", "§aGreen")
	if got := readProperties(t, dir); !strings.Contains(got, `motd=\u00A7aGreen`+"\r\n") {
		t.Errorf("%q", got)
	}
	set(t, dir, "motd", " starts with a space")
	if props, _, _ := Properties(dir); props["motd"] != " starts with a space" {
		t.Errorf("motd = %q", props["motd"])
	}
}

// A file in Latin-1, as Minecraft accepts, keeps its other bytes too.
func TestSetPropertyInLatin1(t *testing.T) {
	dir := writeProperties(t, "motd=Caf\xe9\nmax-players=5\n", 0o644)
	set(t, dir, "max-players", "6")
	if got := readProperties(t, dir); got != "motd=Caf\xe9\nmax-players=6\n" {
		t.Errorf("%q", got)
	}
}

func TestSetPropertyConflict(t *testing.T) {
	dir := writeProperties(t, "max-players=20\n", 0o644)
	_, rev, err := Properties(dir)
	if err != nil {
		t.Fatal(err)
	}
	edited := "max-players=25\n"
	if err := os.WriteFile(filepath.Join(dir, "server.properties"), []byte(edited), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := setWithCompanions(dir, rev, "max-players", "10"); !errors.Is(err, ErrChanged) {
		t.Fatalf("got %v", err)
	}
	if got := readProperties(t, dir); got != edited {
		t.Errorf("%q", got)
	}
}

func TestWhitelistGoesWithEnforce(t *testing.T) {
	dir := writeProperties(t, "white-list=false\nenforce-whitelist=false\nmotd=x\n", 0o644)
	set(t, dir, "white-list", "true")
	if got := readProperties(t, dir); got != "white-list=true\nenforce-whitelist=true\nmotd=x\n" {
		t.Errorf("on: %q", got)
	}
	set(t, dir, "white-list", "false")
	if got := readProperties(t, dir); got != "white-list=false\nenforce-whitelist=true\nmotd=x\n" {
		t.Errorf("off: %q", got)
	}
}

// Without the file the server would start without a whitelist, so it is created
// as always before the change.
func TestSetPropertyWithoutTheFile(t *testing.T) {
	dir := t.TempDir()
	props, rev, err := Properties(dir)
	if err != nil || rev != "" || len(props) != 0 {
		t.Fatal(props, rev, err)
	}
	if err := setWithCompanions(dir, "", "max-players", "7"); err != nil {
		t.Fatal(err)
	}
	props, _, _ = Properties(dir)
	if props["max-players"] != "7" || props["white-list"] != "true" || props["enforce-whitelist"] != "true" {
		t.Errorf("%v", props)
	}
}

func TestReplaceProperties(t *testing.T) {
	dir := writeProperties(t, odd, 0o640)
	_, rev, _ := Properties(dir)
	if err := ReplaceProperties(dir, rev, []byte("motd=\\u12\n")); err == nil {
		t.Error("a malformed escape was saved")
	}
	if err := ReplaceProperties(dir, "other", []byte("motd=new\n")); !errors.Is(err, ErrChanged) {
		t.Errorf("got %v", err)
	}
	if got := readProperties(t, dir); got != odd {
		t.Errorf("changed: %q", got)
	}
	if err := ReplaceProperties(dir, rev, []byte("motd=new\n")); err != nil {
		t.Fatal(err)
	}
	if got := readProperties(t, dir); got != "motd=new\n" {
		t.Errorf("%q", got)
	}
	if info, _ := os.Stat(filepath.Join(dir, "server.properties")); info.Mode().Perm() != 0o640 {
		t.Errorf("mode %v", info.Mode())
	}
}

// A file in Latin-1 is shown as text, and goes back byte for byte.
func TestPropertiesTextInLatin1(t *testing.T) {
	latin1 := []byte("#Caf\xe9\nmotd=Caf\xe9 \xa7aRed\n")
	text, isLatin1 := DecodeProperties(latin1)
	if text != "#Café\nmotd=Café §aRed\n" || !isLatin1 {
		t.Errorf("%q %v", text, isLatin1)
	}
	if got := EncodeProperties(text, isLatin1); string(got) != string(latin1) {
		t.Errorf("%q", got)
	}
	// What Latin-1 does not have is written as Minecraft does.
	if got := EncodeProperties(text+"motd=☕🎮\n", true); string(got) != string(latin1)+`motd=\u2615\uD83C\uDFAE`+"\n" {
		t.Errorf("%q", got)
	}
	if props, _ := ParseProperties(EncodeProperties("motd=☕🎮\n", true)); props["motd"] != "☕🎮" {
		t.Errorf("%q", props["motd"])
	}
	utf8 := "motd=Café §a\n"
	if text, isLatin1 := DecodeProperties([]byte(utf8)); text != utf8 || isLatin1 {
		t.Errorf("%q %v", text, isLatin1)
	}
	if got := EncodeProperties(utf8, false); string(got) != utf8 {
		t.Errorf("%q", got)
	}
}

// PrepareProperties makes what SetProperties would write, without writing it.
func TestPrepareProperties(t *testing.T) {
	dir := writeProperties(t, "max-players=20\nmotd=Hi\n", 0o640)
	_, rev, err := Properties(dir)
	if err != nil {
		t.Fatal(err)
	}
	w, err := PrepareProperties(dir, rev, map[string]string{"max-players": "10", "difficulty": "hard"})
	if err != nil {
		t.Fatal(err)
	}
	if got := readProperties(t, dir); got != "max-players=20\nmotd=Hi\n" {
		t.Errorf("written: %q", got)
	}
	if string(w.Data) != "max-players=10\nmotd=Hi\ndifficulty=hard\n" || string(w.Old) != "max-players=20\nmotd=Hi\n" ||
		w.Mode != 0o640 || w.Path != filepath.Join(dir, "server.properties") {
		t.Errorf("%+v", w)
	}
	if _, err := PrepareProperties(dir, "old", map[string]string{"motd": "x"}); !errors.Is(err, ErrChanged) {
		t.Errorf("%v", err)
	}
}

// The rules of java.util.Properties, with which Minecraft reads the file.
func TestParseProperties(t *testing.T) {
	for text, want := range map[string]map[string]string{
		"":                             {},
		"a=1\rb=2\r\nc=3\n\n \t\nd=4":  {"a": "1", "b": "2", "c": "3", "d": "4"},
		"# a=1\n  #b=1\n! c=1\n!\n#\n": {},
		"a=1\\\n  # x\nb=2":            {"a": "1# x", "b": "2"},
		"a=1\\\n\nb=2":                 {"a": "1", "b": "2"},
		"a\\\n  b=1":                   {"ab": "1"},
		"a=1\\\r\n\t2\\\r3":            {"a": "123"},
		`a=x\\` + "\nb=1":              {"a": `x\`, "b": "1"},
		`a=x\\\` + "\ny":               {"a": `x\y`},
		"a\nb \nc :\nd= \t1 ":          {"a": "", "b": "", "c": "", "d": "1 "},
		"a b\nc\td\ne : f\ng==h":       {"a": "b", "c": "d", "e": "f", "g": "=h"},
		`a\=b\:c\ d=1`:                 {"a=b:c d": "1"},
		`a\\=b=c`:                      {`a\`: "b=c"},
		`a=\t\n\r\f\q\u00e1`:           {"a": "\t\n\r\fqá"},
		"a=1\na=2":                     {"a": "2"},
	} {
		if got, err := ParseProperties([]byte(text)); err != nil || !maps.Equal(got, want) {
			t.Errorf("%q: %q %v, want %q", text, got, err, want)
		}
	}
	for _, text := range []string{`a=\u12`, `a=\u00zz`, `a=\u+123`, `a=\ud83d`, `a=\ud83dx`, `a=\ud83d\u0041`, `a=\ude00`, `\u12=a`} {
		if got, err := ParseProperties([]byte(text)); err == nil {
			t.Errorf("%q: %q and no error", text, got)
		}
	}
}

func TestOnlyAWhitelistTurnedOnHasCompanions(t *testing.T) {
	for _, tt := range []struct{ key, value string }{{"white-list", "false"}, {"online-mode", "true"}} {
		if got := Companions(tt.key, tt.value); got != nil {
			t.Errorf("%v: %v", tt, got)
		}
	}
	if got := Companions("white-list", "true"); got["enforce-whitelist"] != "true" {
		t.Errorf("%v", got)
	}
}
