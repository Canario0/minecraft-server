package mods_test

import (
	"archive/zip"
	"bytes"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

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
	lithium.Meta = mods.Meta{ID: "lithium", Name: "lithium", Version: "0.14.0", Depends: []string{"fabricloader", "minecraft"}}

	provides := write("api.jar", modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(
		`{"id":"fabric-api","name":"Fabric API","version":"0.92.0","provides":["fabric"],"depends":{"fabricloader":">=0.15"},"entrypoints":{"main":["a.B"]}}`)}))
	provides.Meta = mods.Meta{ID: "fabric-api", Name: "Fabric API", Version: "0.92.0", Depends: []string{"fabricloader"}, Provides: []string{"fabric"}}

	plugin := write("EasyAuth.jar", modrinthtest.PluginJar("EasyAuth", "3.0", "LuckPerms"))
	plugin.Meta = mods.Meta{ID: "EasyAuth", Name: "EasyAuth", Version: "3.0", Depends: []string{"LuckPerms"}}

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
	paper.Meta = mods.Meta{ID: "Shop", Name: "Shop", Version: "1.0", Depends: []string{"LuckPerms"}}

	disabled := write("x.jar.disabled", modrinthtest.FabricJar("x", "1"))
	disabled.Disabled = true
	disabled.Meta = mods.Meta{ID: "x", Name: "x", Version: "1"}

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
	for _, s := range append([]string{a.ID, a.Name, a.Version}, b.Depends...) {
		if len(s) == 0 || len(s) > 200 {
			t.Errorf("%d bytes", len(s))
		}
	}
	if len(b.Depends) != 1 || b.Depends[0] != a.ID {
		t.Errorf("b does not depend on a")
	}
}

// A jar that names too many others says nothing readable: a part would hide the rest.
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
		json string
		read bool
	}{
		"some":          {`{"id":"x","provides":[` + list(300) + `],"depends":{` + depends(300) + `}}`, true},
		"many provides": {`{"id":"x","provides":[` + list(301) + `]}`, false},
		"many depends":  {`{"id":"x","depends":{` + depends(301) + `}}`, false},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "x.jar"), modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(tt.json)}), 0o644); err != nil {
			t.Fatal(err)
		}
		jars, _, err := mods.Scan(dir)
		if err != nil || len(jars) != 1 || jars[0].SHA512 == "" {
			t.Fatalf("%s: %d jars, %v", name, len(jars), err)
		}
		if m := jars[0].Meta; tt.read != (m.ID == "x" && len(m.Provides) == 300 && len(m.Depends) == 300) || !tt.read && !reflect.DeepEqual(m, mods.Meta{}) {
			t.Errorf("%s: id %q, %d provides, %d depends", name, m.ID, len(m.Provides), len(m.Depends))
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
