// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"archive/zip"
	"bytes"
	"compress/flate"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash/crc32"
	"maps"
	"math/rand/v2"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

// plain is what a jar without blocks nor items says of them.
var plain = new(false)

func sum(data []byte) string {
	s := sha512.Sum512(data)
	return hex.EncodeToString(s[:])
}

func TestScan(t *testing.T) {
	dir := t.TempDir()
	write := func(name string, data []byte) mods.Jar {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), data, 0o644); err != nil {
			t.Fatal(err)
		}
		return mods.Jar{File: name, SHA512: sum(data), Size: int64(len(data))}
	}

	lithium := write("lithium.jar", modrinthtest.FabricJar("lithium", "0.14.0", "fabricloader", "minecraft"))
	lithium.Meta = mods.Meta{Loader: "fabric", ID: "lithium", Name: "lithium", Version: "0.14.0", Games: "*", AddsContent: plain,
		Requires: map[string]string{"fabricloader": "*", "minecraft": "*"}}

	provides := write("api.jar", modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(
		`{"id":"fabric-api","name":"Fabric API","version":"0.92.0","provides":["fabric"],"depends":{"fabricloader":">=0.15"},"entrypoints":{"main":["a.B"]}}`)}))
	provides.Meta = mods.Meta{Loader: "fabric", ID: "fabric-api", Name: "Fabric API", Version: "0.92.0", Provides: []string{"fabric"},
		Requires: map[string]string{"fabricloader": ">=0.15"}, AddsContent: plain}

	plugin := write("EasyAuth.jar", modrinthtest.PluginJar("EasyAuth", "3.0", "LuckPerms"))
	plugin.Meta = mods.Meta{Loader: "paper", ID: "EasyAuth", Name: "EasyAuth", Version: "3.0", Requires: map[string]string{"LuckPerms": "*"}, AddsContent: plain}

	paper := write("Shop.jar", modrinthtest.Zip(map[string][]byte{"paper-plugin.yml": []byte(`name: Shop
version: 1.0
main: a.Shop
dependencies:
  bootstrap:
    Boot: {}
  server:
    Vault:
      load: BEFORE
      required: false
    LuckPerms:
      load: BEFORE
`)}))
	paper.Meta = mods.Meta{Loader: "paper", ID: "Shop", Name: "Shop", Version: "1.0", Requires: map[string]string{"LuckPerms": "*"}, AddsContent: plain}

	disabled := write("x.jar.disabled", modrinthtest.FabricJar("x", "1"))
	disabled.Disabled = true
	disabled.Meta = mods.Meta{Loader: "fabric", ID: "x", Name: "x", Version: "1", AddsContent: plain}

	notZip := write("broken.jar", []byte("not a zip"))

	huge := write("huge.jar", modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(
		`{"id":"huge","pad":"` + strings.Repeat("a", 2<<20) + `"}`)}))

	big := filepath.Join(dir, "big.jar")
	if err := os.WriteFile(big, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Truncate(big, mods.MaxJarSize+1); err != nil {
		t.Fatal(err)
	}

	if err := os.Mkdir(filepath.Join(dir, "folder.jar"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "lithium.jar"), filepath.Join(dir, "link.jar")); err != nil {
		t.Fatal(err)
	}
	write("readme.txt", []byte("hi"))

	got, _, err := mods.Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	want := []mods.Jar{plugin, paper, provides, {File: "big.jar", Size: mods.MaxJarSize + 1}, notZip, huge, lithium, disabled}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Scan =\n%+v\nwant\n%+v", got, want)
	}

	if b := disabled.Base(); b != "x.jar" {
		t.Errorf("Base = %q", b)
	}
	if l := provides.Label(); l != "Fabric API" {
		t.Errorf("Label = %q", l)
	}
	if l := notZip.Label(); l != "broken.jar" {
		t.Errorf("Label without meta = %q", l)
	}
}

// What a jar says of itself is kept short, and still matches what others say of it.
func TestScanClipsWhatAJarSays(t *testing.T) {
	dir, long := t.TempDir(), strings.Repeat("a", 100<<10)
	for file, data := range map[string][]byte{"a.jar": modrinthtest.PluginJar(long, long), "b.jar": modrinthtest.PluginJar("b", "1", long)} {
		if err := os.WriteFile(filepath.Join(dir, file), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	jars, _, err := mods.Scan(dir)
	if err != nil || len(jars) != 2 {
		t.Fatalf("%d jars, %v", len(jars), err)
	}
	a, b := jars[0].Meta, jars[1].Meta
	for _, s := range append([]string{a.ID, a.Name, a.Version}, slices.Collect(maps.Keys(b.Requires))...) {
		if len(s) == 0 || len(s) > 200 {
			t.Errorf("%d bytes", len(s))
		}
	}
	if _, ok := b.Requires[a.ID]; len(b.Requires) != 1 || !ok {
		t.Errorf("b does not depend on a")
	}
}

// A list with too many others is dropped whole, as a part would hide the rest: without its
// own names nothing of the jar can be trusted, without the others only that field is lost.
func TestScanRefusesTooManyIDs(t *testing.T) {
	list := func(n int) string { return strings.TrimSuffix(strings.Repeat(`"a",`, n), ",") }
	depends := func(n int) string {
		var ids []string
		for i := range n {
			ids = append(ids, fmt.Sprintf(`"m%d":"*"`, i))
		}
		return strings.Join(ids, ",")
	}
	for name, tt := range map[string]struct {
		json                       string
		provides, requires, breaks int
		unsure                     bool
	}{
		"some":          {`{"id":"x","provides":[` + list(300) + `],"depends":{` + depends(300) + `},"breaks":{` + depends(300) + `}}`, 300, 300, 300, false},
		"many provides": {`{"id":"x","provides":[` + list(301) + `]}`, 0, 0, 0, false},
		"many depends":  {`{"id":"x","provides":["a"],"depends":{` + depends(301) + `},"breaks":{"b":"*"}}`, 1, 0, 1, true},
		"many breaks":   {`{"id":"x","provides":["a"],"depends":{"b":"*"},"breaks":{` + depends(301) + `}}`, 1, 1, 0, true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "x.jar"), modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(tt.json)}), 0o644); err != nil {
			t.Fatal(err)
		}
		jars, _, err := mods.Scan(dir)
		if err != nil || len(jars) != 1 || jars[0].SHA512 == "" {
			t.Fatalf("%s: %d jars, %v", name, len(jars), err)
		}
		m := jars[0].Meta
		if tt.provides == 0 {
			if !reflect.DeepEqual(m, mods.Meta{}) {
				t.Errorf("%s: %+v, want nothing", name, m)
			}
			continue
		}
		if m.ID != "x" || len(m.Provides) != tt.provides || len(m.Requires) != tt.requires || len(m.Breaks) != tt.breaks || m.Partial || m.Unsure != tt.unsure {
			t.Errorf("%s: id %q, %d provides, %d requires, %d breaks, partial %v, unsure %v", name, m.ID, len(m.Provides), len(m.Requires), len(m.Breaks), m.Partial, m.Unsure)
		}
	}
}

func TestScanKeepsTheFirstJars(t *testing.T) {
	dir := t.TempDir()
	for i := range mods.MaxJars {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("j%03d.jar", mods.MaxJars-i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if got, cut, err := mods.Scan(dir); err != nil || cut || len(got) != mods.MaxJars {
		t.Fatalf("with %d jars Scan kept %d, cut %v, %v", mods.MaxJars, len(got), cut, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "j000.jar"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	got, cut, err := mods.Scan(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != mods.MaxJars || !cut {
		t.Fatalf("Scan kept %d jars, cut %v", len(got), cut)
	}
	if got[0].File != "j000.jar" || got[len(got)-1].File != "j499.jar" {
		t.Errorf("Scan kept from %s to %s", got[0].File, got[len(got)-1].File)
	}
}

func TestScanMissingFolder(t *testing.T) {
	got, _, err := mods.Scan(filepath.Join(t.TempDir(), "mods"))
	if got != nil || err != nil {
		t.Errorf("Scan = %v, %v; want nil, nil", got, err)
	}
}

// lyingJar has a fabric.mod.json and 65536 more entries with long names, but its end
// record says it has 1 entry, which archive/zip takes as it compares counts modulo 65536.
func lyingJar(t *testing.T) []byte {
	files := map[string][]byte{"fabric.mod.json": []byte(`{"id":"many","version":"1"}`)}
	for i := range 1 << 16 {
		files[fmt.Sprintf("%0200d", i)] = nil
	}
	data := modrinthtest.Zip(files)
	// With that many entries the writer put zip64 records (56 + 20 bytes) before the 22-byte end record.
	cut := len(data) - 98
	z64 := data[cut:]
	end := make([]byte, 22)
	binary.LittleEndian.PutUint32(end, 0x06054b50)
	binary.LittleEndian.PutUint16(end[8:], 1)
	binary.LittleEndian.PutUint16(end[10:], 1)
	binary.LittleEndian.PutUint32(end[12:], uint32(binary.LittleEndian.Uint64(z64[40:])))
	binary.LittleEndian.PutUint32(end[16:], uint32(binary.LittleEndian.Uint64(z64[48:])))
	data = append(data[:cut:cut], end...)
	if z, err := zip.NewReader(bytes.NewReader(data), int64(len(data))); err != nil || len(z.File) != 1<<16+1 {
		t.Fatalf("the lying jar is not read whole by archive/zip: %v", err)
	}
	return data
}

func TestScanBoundsTheZipDirectory(t *testing.T) {
	dir := t.TempDir()
	data := lyingJar(t)
	if err := os.WriteFile(filepath.Join(dir, "many.jar"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	got, _, err := mods.Scan(dir)
	want := []mods.Jar{{File: "many.jar", SHA512: sum(data), Size: int64(len(data))}}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("Scan = %+v, %v; want the hash and no meta", got, err)
	}
}

// scanned is what a jar with files says of itself.
func scanned(t *testing.T, files map[string][]byte) mods.Meta {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.jar"), modrinthtest.Zip(files), 0o644); err != nil {
		t.Fatal(err)
	}
	jars, _, err := mods.Scan(dir)
	if err != nil || len(jars) != 1 || jars[0].SHA512 == "" {
		t.Fatalf("Scan = %+v, %v", jars, err)
	}
	return jars[0].Meta
}

func TestScanReadsRanges(t *testing.T) {
	long := strings.Repeat("1", 201)
	got := scanned(t, map[string][]byte{"fabric.mod.json": []byte(`{"id":"x","depends":{
		"minecraft":[">=26.3 <26.4","26.1.x"],"one":"~1.2-","long":"` + long + `","longlist":["1","` + long + `"],
		"object":{"a":1},"none":[],"null":null,"number":3,"bar":"1 || 2"},"breaks":{"old":"<2"}}`)})
	want := mods.Meta{Loader: "fabric", ID: "x", Games: ">=26.3 <26.4 || 26.1.x", AddsContent: plain, Breaks: map[string]string{"old": "<2"},
		Requires: map[string]string{"minecraft": ">=26.3 <26.4 || 26.1.x", "one": "~1.2-", "long": "?", "longlist": "?",
			"object": "?", "none": "?", "null": "?", "number": "?", "bar": "?"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("Meta =\n%+v\nwant\n%+v", got, want)
	}
	if _, known := mods.Satisfies("1", "?"); known {
		t.Error("a range that could not be read is known")
	}
}

// A field that is not as expected is lost alone.
func TestScanKeepsTheRestOfAnOddJar(t *testing.T) {
	for name, tt := range map[string]struct {
		file, text string
		want       mods.Meta
	}{
		"breaks": {"fabric.mod.json", `{"id":"x","breaks":["a"]}`, mods.Meta{Loader: "fabric", ID: "x", Unsure: true, AddsContent: plain}},
		"jars":   {"fabric.mod.json", `{"id":"x","jars":"a"}`, mods.Meta{Loader: "fabric", ID: "x", Partial: true}},
		"games":  {"fabric.mod.json", `{"id":"x","depends":{"minecraft":3}}`, mods.Meta{Loader: "fabric", ID: "x", Requires: map[string]string{"minecraft": "?"}, AddsContent: plain}},
		"none":   {"readme.txt", "hi", mods.Meta{Plain: true}},
		"odd":    {"fabric.mod.json", "{", mods.Meta{}},
		"empty":  {"plugin.yml", "", mods.Meta{Loader: "paper", AddsContent: plain}},
		"api":    {"plugin.yml", "name: x\napi-version: [1, 2]", mods.Meta{Loader: "paper", ID: "x", Name: "x", AddsContent: plain}},
	} {
		if got := scanned(t, map[string][]byte{tt.file: []byte(tt.text)}); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tt.want)
		}
	}
}

func TestScanReadsTheGameOfAPlugin(t *testing.T) {
	for _, file := range []string{"plugin.yml", "paper-plugin.yml"} {
		for text, want := range map[string]string{"1.20": "1.20", "'26.3'": "26.3", "": "", strings.Repeat("a", 201): ""} {
			if got := scanned(t, map[string][]byte{file: []byte("name: x\napi-version: " + text)}); got.ID != "x" || got.Games != want {
				t.Errorf("%s with %q: id %q, games %q, want %q", file, text, got.ID, got.Games, want)
			}
		}
	}
}

// In series: it measures the memory of the process.
func TestScanOfAHostilePluginTakesLittleMemory(t *testing.T) {
	for name, yml := range map[string]string{
		"aliases":       "name: x\ndepend: [&a \"" + strings.Repeat("a ", 2500) + "\"" + strings.Repeat(",*a", 100_000) + "]\n",
		"repeated keys": "name: x\n" + strings.Repeat("a: 1\n", 3000),
		"keys of lists": "name: x\ndepend: [{" + strings.Repeat("? [] : 1,", 1900) + "}]\n",
		"keys of maps":  "name: x\ndepend: [{" + strings.Repeat("? {} : 1,", 1900) + "}]\n",
		"alias keys":    "name: &a x\ndepend: [{" + strings.Repeat("*a : 1,", 1900) + "}]\n",
		"binary":        "name: x\ndepend: [&a !!binary \"" + strings.Repeat("YWFh", 10_000) + "\"" + strings.Repeat(",*a", 9000) + "]\n",
		"provides":      "name: x\nprovides: [&a !!binary \"" + strings.Repeat("YWFh", 10_000) + "\"" + strings.Repeat(",*a", 9000) + "]\n",
		"long tag":      "name: x\ndepend: [&a !" + strings.Repeat("a", 40_000) + " [y]" + strings.Repeat(",*a", 9000) + "]\n",
		"itself":        "name: x\ndepend: &a [" + strings.Repeat("*a,", 100) + "]\n",
	} {
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		scanned(t, map[string][]byte{"plugin.yml": []byte(yml)})
		runtime.ReadMemStats(&after)
		if n := (after.TotalAlloc - before.TotalAlloc) >> 20; n > 200 {
			t.Errorf("%s: %d MB for a file of %d KB", name, n, len(yml)>>10)
		}
	}
}

func TestScanKnowsWhatAddsContent(t *testing.T) {
	mod := []byte(`{"id":"x","jars":[{"file":"in.jar"}]}`)
	inner := func(files ...string) []byte {
		all := map[string][]byte{"fabric.mod.json": []byte(`{"id":"in"}`)}
		for _, f := range files {
			all[f] = nil
		}
		return modrinthtest.Zip(all)
	}
	for name, tt := range map[string]struct {
		files map[string][]byte
		want  *bool
	}{
		"blocks":                        {map[string][]byte{"assets/x/blockstates/a.json": nil, "in.jar": inner()}, new(true)},
		"items":                         {map[string][]byte{"assets/x/items/a.json": nil, "in.jar": inner()}, new(true)},
		"items of before":               {map[string][]byte{"assets/x/models/item/a.json": nil, "in.jar": inner()}, new(true)},
		"in a bundled jar":              {map[string][]byte{"in.jar": inner("assets/in/items/a.json")}, new(true)},
		"other files":                   {map[string][]byte{"assets/x/lang/items/a.json": nil, "data/x/items/a.json": nil, "assets/x/models/block/a.json": nil, "assets/x/items/": nil, "assets/x/items": nil, "assets/x/lang/item/a.json": nil, "in.jar": inner()}, new(false)},
		"bundled unreadable":            {map[string][]byte{"in.jar": []byte("no")}, nil},
		"blocks and bundled unreadable": {map[string][]byte{"assets/x/blockstates/a.json": nil, "in.jar": []byte("no")}, new(true)},
	} {
		tt.files["fabric.mod.json"] = mod
		if got := scanned(t, tt.files).AddsContent; !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: wrong answer (known %v)", name, got != nil)
		}
	}
	if got := scanned(t, map[string][]byte{"assets/x/items/a.json": nil}); !reflect.DeepEqual(got, mods.Meta{Plain: true}) {
		t.Errorf("a jar that says nothing: %+v", got)
	}
}

// nesting is a mod with the jars in it.
func nesting(id, more string, jars ...[]byte) []byte {
	files := map[string][]byte{}
	var list []string
	for i, data := range jars {
		name := fmt.Sprintf("META-INF/jars/%d.jar", i)
		files[name] = data
		list = append(list, `{"file":"`+name+`"}`)
	}
	files["fabric.mod.json"] = []byte(`{"id":"` + id + `","version":"1"` + more + `,"jars":[` + strings.Join(list, ",") + `]}`)
	return modrinthtest.Zip(files)
}

func scanJar(t *testing.T, data []byte) mods.Meta {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "x.jar"), data, 0o644); err != nil {
		t.Fatal(err)
	}
	jars, _, err := mods.Scan(dir)
	if err != nil || len(jars) != 1 {
		t.Fatalf("Scan = %+v, %v", jars, err)
	}
	return jars[0].Meta
}

func TestScanFlattensBundledJars(t *testing.T) {
	got := scanJar(t, nesting("x", "", nesting("a", `,"provides":["alias"]`, nesting("b", "")), nesting("c", "")))
	want := []mods.Meta{{ID: "a", Version: "1", Provides: []string{"alias"}}, {ID: "b", Version: "1"}, {ID: "c", Version: "1"}}
	if got.Partial || !reflect.DeepEqual(got.Bundled, want) {
		t.Errorf("Bundled = %+v, partial %v, want %+v", got.Bundled, got.Partial, want)
	}
}

// What goes over a limit loses the bundled jars, and only them.
func TestScanBoundsBundledJars(t *testing.T) {
	deep := func(n int) []byte {
		data := nesting("last", "")
		for range n - 1 {
			data = nesting("in", "", data)
		}
		return nesting("x", "", data)
	}
	many := func(n int) []byte {
		return nesting("x", "", slices.Repeat([][]byte{modrinthtest.FabricJar("in", "1")}, n)...)
	}
	var big bytes.Buffer // a jar of 40 MiB, which takes little inside another
	w := zip.NewWriter(&big)
	for name, data := range map[string][]byte{"fabric.mod.json": []byte(`{"id":"in"}`), "zeros": make([]byte, 40<<20)} {
		f, err := w.CreateHeader(&zip.FileHeader{Name: name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write(data); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	library := make([]byte, 40<<20) // it hardly compresses, as real ones
	rand.NewChaCha8([32]byte{}).Read(library)
	long := []byte(`{"id":"in","pad":"` + strings.Repeat("a", 1<<20-30) + `"}`)
	for name, tt := range map[string]struct {
		data []byte
		want int // 0: dropped
	}{
		"as deep as allowed":   {deep(3), 3},
		"too deep":             {deep(4), 0},
		"as many as allowed":   {many(300), 300},
		"too many":             {many(301), 0},
		"too many names":       {nesting("x", "", nesting("in", `,"provides":[`+strings.TrimSuffix(strings.Repeat(`"a",`, 300), ",")+`]`)), 0},
		"big":                  {nesting("x", "", big.Bytes()), 1},
		"big library":          {nesting("x", "", modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(`{"id":"in"}`), "library": library})), 1},
		"bomb":                 {nesting("x", "", big.Bytes(), big.Bytes()), 0},
		"bomb of descriptions": {nesting("x", "", slices.Repeat([][]byte{modrinthtest.Zip(map[string][]byte{"fabric.mod.json": long})}, 70)...), 0},
		"huge directory":       {nesting("x", "", lyingJar(t)), 0},
		"not a zip":            {nesting("x", "", modrinthtest.FabricJar("in", "1"), []byte("no")), 0},
		"padded":               {padded(t, 65<<20), 0},
	} {
		t.Run(name, func(t *testing.T) {
			got := scanJar(t, tt.data)
			if got.ID != "x" || len(got.Bundled) != tt.want || got.Partial != (tt.want == 0) {
				t.Errorf("id %q, %d bundled, partial %v", got.ID, len(got.Bundled), got.Partial)
			}
		})
	}
}

// padded is a mod with a jar that takes size bytes in it and few out of it.
func padded(t *testing.T, size int) []byte {
	t.Helper()
	inner := modrinthtest.FabricJar("in", "1")
	var packed, whole bytes.Buffer
	packed.Write(bytes.Repeat([]byte{0, 0, 0, 0xff, 0xff}, size/5)) // blocks of deflate that give nothing
	d, err := flate.NewWriter(&packed, flate.DefaultCompression)
	if err == nil {
		_, err = d.Write(inner)
	}
	if err == nil {
		err = d.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(&whole)
	f, err := w.CreateRaw(&zip.FileHeader{Name: "in.jar", Method: zip.Deflate, CRC32: crc32.ChecksumIEEE(inner),
		CompressedSize64: uint64(packed.Len()), UncompressedSize64: uint64(len(inner))})
	if err == nil {
		_, err = f.Write(packed.Bytes())
	}
	if err == nil {
		f, err = w.Create("fabric.mod.json")
	}
	if err == nil {
		_, err = f.Write([]byte(`{"id":"x","jars":[{"file":"in.jar"}]}`))
	}
	if err == nil {
		err = w.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	return whole.Bytes()
}

// What Fabric leaves out of a server is not bundled, and hides nothing.
func TestScanSkipsWhatFabricLeavesOut(t *testing.T) {
	in := modrinthtest.FabricJar("in", "1")
	got := scanned(t, map[string][]byte{
		"fabric.mod.json": []byte(`{"id":"x","jars":[{"file":"in.jar"},{"file":"in.jar"},{"file":"absent.jar"},
			{"file":"library.jar"},{"file":"client.jar"},{"file":"mod.zip"}]}`),
		"in.jar":      in,
		"library.jar": modrinthtest.Zip(map[string][]byte{"a.class": nil}),
		"client.jar":  nesting("client", `,"environment":"client"`, modrinthtest.FabricJar("deep", "1")),
		"mod.zip":     modrinthtest.FabricJar("zip", "1"),
	})
	if want := []mods.Meta{{ID: "in", Version: "1"}}; got.Partial || !reflect.DeepEqual(got.Bundled, want) {
		t.Errorf("Bundled = %+v, partial %v, want %+v", got.Bundled, got.Partial, want)
	}
}

func TestScanReadsTheEnvironment(t *testing.T) {
	for environment, want := range map[string]bool{`"client"`: true, `"CLIENT"`: true, `"server"`: false, `"*"`: false, `3`: false} {
		got := scanned(t, map[string][]byte{"fabric.mod.json": []byte(`{"id":"x","environment":` + environment + `,"jars":[{"file":"in.jar"}]}`),
			"in.jar": modrinthtest.FabricJar("in", "1")})
		if got.ID != "x" || got.ClientOnly != want || want == (len(got.Bundled) > 0) {
			t.Errorf("%s: %+v", environment, got)
		}
	}
}

func TestScanReadsWhatAPluginProvides(t *testing.T) {
	for name, tt := range map[string]struct {
		file, text string
		want       mods.Meta
	}{
		"plugin": {"plugin.yml", "name: My Lib\nprovides: [Vault, Old Lib]\ndepend: [Other Lib]",
			mods.Meta{Loader: "paper", ID: "My_Lib", Name: "My Lib", Provides: []string{"Vault", "Old_Lib"}, Requires: map[string]string{"Other_Lib": "*"}, AddsContent: plain}},
		"paper": {"paper-plugin.yml", "name: Lib\nprovides: [Vault]",
			mods.Meta{Loader: "paper", ID: "Lib", Name: "Lib", Provides: []string{"Vault"}, AddsContent: plain}},
		"odd": {"plugin.yml", "name: Lib\nprovides: {a: b}", mods.Meta{Loader: "paper", ID: "Lib", Name: "Lib", Partial: true, AddsContent: plain}},
	} {
		if got := scanned(t, map[string][]byte{tt.file: []byte(tt.text)}); !reflect.DeepEqual(got, tt.want) {
			t.Errorf("%s: %+v, want %+v", name, got, tt.want)
		}
	}
}

func TestMissing(t *testing.T) {
	needs := func(ids ...string) mods.Meta {
		m := mods.Meta{ID: "x", Requires: map[string]string{}}
		for _, id := range ids {
			m.Requires[id] = "*"
		}
		return m
	}
	api := mods.Meta{ID: "fabric-api", Provides: []string{"fabric"}, Bundled: []mods.Meta{{ID: "fabric-api-base", Provides: []string{"old-base"}}}}
	own := needs("lib")
	own.Bundled = []mods.Meta{{ID: "lib"}}
	client := needs("lib")
	client.ClientOnly = true
	partial := needs("lib")
	partial.Partial = true
	unsure := needs("lib")
	unsure.Unsure = true
	for name, tt := range map[string]struct {
		m       mods.Meta
		running []mods.Meta
		ids     []string
		known   bool
	}{
		"the loader's":         {needs("minecraft", "java", "fabricloader", "mixinextras"), nil, nil, true},
		"parts of another":     {needs("fabric", "fabric-api", "fabric-api-base", "old-base"), []mods.Meta{api}, nil, true},
		"parts of nobody":      {needs("fabric-api-base", "fabric"), nil, []string{"fabric", "fabric-api-base"}, true},
		"its own part":         {own, nil, nil, true},
		"its parts unknown":    {partial, nil, []string{"lib"}, false},
		"its needs unknown":    {unsure, []mods.Meta{{ID: "lib"}}, nil, false},
		"needs unknown":        {needs("lib"), []mods.Meta{{ID: "a", Unsure: true}}, []string{"lib"}, true},
		"no mod":               {needs("lib"), []mods.Meta{{Plain: true}}, []string{"lib"}, true},
		"parts unknown":        {needs("lib"), []mods.Meta{{ID: "a", Partial: true}}, []string{"lib"}, false},
		"of a client's mod":    {client, nil, nil, true},
		"a client's parts":     {needs("lib"), []mods.Meta{{ID: "lib", ClientOnly: true, Partial: true}}, []string{"lib"}, true},
		"a jar without a name": {needs("lib"), []mods.Meta{{}}, []string{"lib"}, false},
	} {
		if ids, known := mods.Missing(tt.m, tt.running); !slices.Equal(ids, tt.ids) || known != tt.known {
			t.Errorf("%s: Missing = %v, %v; want %v, %v", name, ids, known, tt.ids, tt.known)
		}
	}
}
