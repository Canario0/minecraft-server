package instance

import (
	"bytes"
	"compress/gzip"
	"encoding/binary"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func gz(data []byte) []byte {
	var b bytes.Buffer
	w := gzip.NewWriter(&b)
	w.Write(data)
	w.Close()
	return b.Bytes()
}

func str(s string) []byte {
	return append(binary.BigEndian.AppendUint16(nil, uint16(len(s))), s...)
}

// tag encodes a named tag.
func tag(typ byte, name string, payload ...[]byte) []byte {
	return append(append([]byte{typ}, str(name)...), bytes.Join(payload, nil)...)
}

func compound(name string, children ...[]byte) []byte {
	return append(tag(10, name, children...), 0)
}

func u32(n int) []byte { return binary.BigEndian.AppendUint32(nil, uint32(n)) }

// levelNBT has a tag of every type around the version, including decoys with
// the same names at other levels.
func levelNBT(version string) []byte {
	return compound("",
		tag(8, "Name", str("decoy")),
		compound("Version", tag(8, "Name", str("decoy"))),
		compound("Data",
			tag(1, "byte", []byte{1}), tag(2, "short", []byte{1, 2}), tag(3, "int", u32(7)),
			tag(4, "long", make([]byte, 8)), tag(5, "float", make([]byte, 4)), tag(6, "double", make([]byte, 8)),
			tag(7, "bytes", u32(3), []byte{1, 2, 3}), tag(11, "ints", u32(2), make([]byte, 8)), tag(12, "longs", u32(2), make([]byte, 16)),
			tag(9, "empty", []byte{0}, u32(0)),
			tag(9, "strings", []byte{8}, u32(2), str("a"), str("b")),
			tag(9, "compounds", []byte{10}, u32(1), tag(8, "Name", str("decoy")), []byte{0}),
			tag(9, "lists", []byte{9}, u32(1), []byte{1}, u32(2), []byte{1, 2}),
			compound("Other", compound("Version", tag(8, "Name", str("decoy")))),
			compound("Version", tag(3, "Id", u32(5023)), tag(8, "Name", str(version)), tag(1, "Snapshot", []byte{0})),
			tag(8, "LevelName", str("Name")),
		),
	)
}

func writeWorld(t *testing.T, dir, level, version string) {
	t.Helper()
	write(t, filepath.Join(dir, level, "level.dat"), gz(levelNBT(version)))
}

func wantVersion(t *testing.T, dir, want string) {
	t.Helper()
	if got, err := WorldVersion(dir); err != nil || got != want {
		t.Fatalf("got %q, %v; want %q", got, err, want)
	}
}

// wantUnreadable also checks that the error cannot be taken for "no world".
func wantUnreadable(t *testing.T, dir string) {
	t.Helper()
	got, err := WorldVersion(dir)
	if err == nil || got != "" {
		t.Fatalf("got %q, %v; want an error", got, err)
	}
	if errors.Is(err, os.ErrNotExist) {
		t.Fatalf("error looks like a missing world: %v", err)
	}
}

func TestWorldVersion(t *testing.T) {
	dir := t.TempDir()
	wantVersion(t, dir, "")
	writeWorld(t, dir, "world", "26.3")
	wantVersion(t, dir, "26.3")
}

func TestWorldVersionUsesLevelName(t *testing.T) {
	for line, level := range map[string]string{
		"level-name=mi mundo":                  "mi mundo",
		`level-name=mi\ mundo`:                 "mi mundo",
		`level-name : café\:1`:                 "café:1",
		"level-name=café":                      "café",
		"level-name=caf\xe9":                   "café", // Latin-1, as Minecraft falls back to
		"#level-name=no\nlevel-name=a\\\n   b": "ab",
		"level-name=no\nlevel-name=last":       "last",
		"level-name=worlds/one":                "worlds/one",
		`level-name=😀`:                         "\U0001F600",
		"level-name=trailing ":                 "trailing ",
		"motd=x\r\nlevel-name=crlf\r\n":        "crlf",
	} {
		t.Run(level, func(t *testing.T) {
			dir := t.TempDir()
			writeWorld(t, dir, "world", "1.0")
			writeWorld(t, dir, level, "26.3")
			write(t, filepath.Join(dir, "server.properties"), []byte(line))
			wantVersion(t, dir, "26.3")
		})
	}
}

func TestWorldVersionBadLevelName(t *testing.T) {
	outside := t.TempDir()
	writeWorld(t, outside, "w", "26.3")
	for _, level := range []string{"..", "../x", "a/../../x", "a/../b", outside + "/w", "", ".", "./", `\u00zz`, `\ud83d`} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "server.properties"), []byte("level-name="+level+"\n"))
		if got, err := WorldVersion(dir); err == nil {
			t.Errorf("level-name %q: got %q and no error", level, got)
		}
	}
}

func TestWorldVersionCorrupt(t *testing.T) {
	good := levelNBT("26.3")
	packed := gz(good)
	badSum := bytes.Clone(packed)
	badSum[len(badSum)-5] ^= 1
	// Otherwise good worlds, so that only the extra tag can be at fault.
	with := func(extra []byte) []byte {
		return gz(compound("", extra, compound("Data", compound("Version", tag(8, "Name", str("26.3"))))))
	}
	nested := func(levels int) []byte {
		return append(bytes.Repeat(tag(10, "a"), levels), make([]byte, levels)...)
	}
	ok := t.TempDir()
	write(t, filepath.Join(ok, "world", "level.dat"), with(nested(maxLevelDepth-1)))
	wantVersion(t, ok, "26.3")

	// count list elements or tags that the game accounts for at cost bytes each:
	// one more than its limit allows.
	over := func(cost int) int { return 104857600/cost + 1 }
	list := func(typ byte, count int, element []byte) []byte {
		return with(tag(9, "x", []byte{typ}, u32(count), bytes.Repeat(element, count)))
	}
	flagged := bytes.Clone(packed)
	flagged[3] = 0x20
	version := func(children ...[]byte) []byte {
		return gz(compound("", compound("Data", compound("Version", children...))))
	}

	for name, data := range map[string][]byte{
		"empty":                    {},
		"truncated":                packed[:len(packed)/2],
		"no gzip trailer":          packed[:len(packed)-8],
		"bad checksum":             badSum,
		"not compressed":           good,
		"truncated NBT":            gz(good[:len(good)-3]),
		"data after NBT":           gz(append(bytes.Clone(good), 1)),
		"root not compound":        gz(tag(8, "", str("x"))),
		"unknown tag":              with(tag(13, "x")),
		"negative length":          with(tag(7, "x", u32(-1))),
		"endless empties":          with(tag(9, "x", []byte{0}, u32(1<<30))),
		"too deep":                 with(nested(maxLevelDepth)),
		"too big":                  with(tag(7, "x", u32(maxLevelSize), make([]byte, maxLevelSize))),
		"too many empty lists":     list(9, over(36+4), make([]byte, 5)),
		"too many empty compounds": list(10, over(48+4), []byte{0}),
		"too many empty strings":   list(8, over(36+4), []byte{0, 0}),
		"too many numbers":         list(1, over(9+4), []byte{0}),
		"too many tags":            with(compound("x", bytes.Repeat(compound("y"), over(28+2+36+48)))),
		"list of nothing":          list(0, 1, nil),
		"negative list":            with(tag(9, "x", []byte{1}, u32(-1))),
		"root has a name":          gz(compound("x", compound("Data", compound("Version", tag(8, "Name", str("26.3")))))),
		"two gzip members":         append(gz(good[:9]), gz(good[9:])...),
		"data after gzip":          append(bytes.Clone(packed), 0),
		"unknown gzip flag":        flagged,
		"4-byte UTF-8":             with(tag(8, "LevelName", str("mundo \U0001F600"))),
		"4-byte UTF-8 in a name":   with(tag(1, "\U0001F600", []byte{1})),
		"4-byte UTF-8 in a list":   list(8, 1, str("\U0001F600")),
		"stray continuation":       with(tag(8, "x", str("a\x80"))),
		"Latin-1":                  with(tag(8, "x", str("caf\xe9 x"))),
		"cut 2-byte sequence":      with(tag(8, "x", str("a\xc3"))),
		"cut 3-byte sequence":      with(tag(8, "x", str("\xe2\x98"))),
		"bad third byte":           with(tag(8, "x", str("\xe2\x98a"))),
		"byte FF":                  with(tag(8, "x", str("\xff"))),
		// The game decodes C1 A1 as "a", so it would see a second Data.
		"two Datas, one overlong": with(compound("D\xc1\xa1ta", compound("Version", tag(8, "Name", str("26.2"))))),
		"no Data":                 gz(compound("")),
		"no Version":              gz(compound("", compound("Data"))),
		"no Name":                 version(),
		"empty Name":              version(tag(8, "Name", str(""))),
		"Name not a string":       version(tag(3, "Name", u32(1))),
		"two Names":               version(tag(8, "Name", str("26.3")), tag(8, "Name", str("26.4"))),
		"control sequence":        version(tag(8, "Name", str("\x1b[2J"))),
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "world", "level.dat"), data)
			wantUnreadable(t, dir)
			if _, err := WorldVersion(dir); errors.Is(err, errTooBig) != (name == "too big" || strings.HasPrefix(name, "too many")) {
				t.Errorf("wrong reason: %v", err)
			}
		})
	}
}

func TestWorldVersionJavaStrings(t *testing.T) {
	for name, s := range map[string]string{
		"surrogate pair": "mundo \xed\xa0\xbd\xed\xb8\x80",
		"lone surrogate": "\xed\xa0\xbd",
		"C0 80":          "a\xc0\x80b",
		"plain NUL":      "a\x00b",
		"accents":        "caf\u00e9 \u2603",
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, filepath.Join(dir, "world", "level.dat"), gz(compound("",
				tag(8, s, str(s)),
				compound("Data", tag(8, "LevelName", str(s)), compound("Version", tag(8, "Name", str("26.3")))),
			)))
			wantVersion(t, dir, "26.3")
		})
	}
}

// After an upgrade level.dat_old still holds the previous version.
func TestWorldVersionIgnoresOldLevelDat(t *testing.T) {
	dir := t.TempDir()
	writeWorld(t, dir, "world", "26.3")
	write(t, filepath.Join(dir, "world", "level.dat_old"), gz(levelNBT("26.2")))
	wantVersion(t, dir, "26.3")
}

func TestWorldWithoutLevelDat(t *testing.T) {
	for _, f := range []string{"level.dat_old", "region/r.0.0.mca", "data/x.dat"} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "world", f), []byte("x"))
		wantUnreadable(t, dir)
	}

	// What a first start that died before creating anything leaves behind.
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "world"), 0o755); err != nil {
		t.Fatal(err)
	}
	wantVersion(t, dir, "")
	write(t, filepath.Join(dir, "world", "session.lock"), []byte("☃"))
	wantVersion(t, dir, "")
}

func TestWorldBehindLinks(t *testing.T) {
	disk := t.TempDir()
	writeWorld(t, disk, "w", "26.3")
	dir := t.TempDir()
	link := filepath.Join(dir, "world")
	if err := os.Symlink(filepath.Join(disk, "w"), link); err != nil {
		t.Fatal(err)
	}
	wantVersion(t, dir, "26.3")

	// The disk is not mounted.
	os.Remove(link)
	os.Symlink(filepath.Join(disk, "gone"), link)
	wantUnreadable(t, dir)
	write(t, filepath.Join(dir, "server.properties"), []byte("level-name=world/inner"))
	wantUnreadable(t, dir)
}

func TestWorldIsAFile(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "world"), []byte("x"))
	wantUnreadable(t, dir)
}

func TestWorldNoPermission(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores permissions")
	}
	dir := t.TempDir()
	writeWorld(t, dir, "world", "26.3")
	world := filepath.Join(dir, "world")
	os.Chmod(world, 0)
	t.Cleanup(func() { os.Chmod(world, 0o755) })
	wantUnreadable(t, dir)
}

func TestMissingServerDir(t *testing.T) {
	if got, err := WorldVersion(filepath.Join(t.TempDir(), "gone")); err == nil {
		t.Fatalf("got %q and no error", got)
	}
}

func TestProperty(t *testing.T) {
	dir := t.TempDir()
	get := func(key, want string) {
		t.Helper()
		if got, err := Property(dir, key); err != nil || got != want {
			t.Errorf("%s: got %q, %v; want %q", key, got, err, want)
		}
	}
	get("level-name", "world")
	get("server-port", "")

	write(t, filepath.Join(dir, "server.properties"), []byte(strings.Join([]string{
		"# comment \\", "! other", "", "server-port=25566", "  spaced   value here",
		`escapes=\t\n\q\\`, "colon:v=w", "bare", `multi=a,\`, "    b", `eof=x\`,
	}, "\n")))
	get("server-port", "25566")
	get("spaced", "value here")
	get("escapes", "\t\nq\\")
	get("colon", "v=w")
	get("bare", "")
	get("multi", "a,b")
	get("eof", "x")
	get("level-name", "world")

	os.Remove(filepath.Join(dir, "server.properties"))
	os.Mkdir(filepath.Join(dir, "server.properties"), 0o755)
	if _, err := Property(dir, "level-name"); err == nil {
		t.Error("unreadable server.properties: expected an error")
	}
}
