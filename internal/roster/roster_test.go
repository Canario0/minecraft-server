// SPDX-License-Identifier: GPL-3.0-only

package roster

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var steve = Entry{UUID: "069a79f4-44e9-4726-a5be-fca90e38aaf5", Name: "Steve"}

func put(t *testing.T, dir, file, content string) string {
	t.Helper()
	path := filepath.Join(dir, file)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func written(t *testing.T, dir, file string) []map[string]any {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, file))
	if err != nil {
		t.Fatal(err)
	}
	var entries []map[string]any
	if err := json.Unmarshal(data, &entries); err != nil {
		t.Fatalf("%v: %s", err, data)
	}
	return entries
}

func TestRead(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, WhitelistFile, `[{"uuid":"u1","name":"Ana"},{"name":"not valid"}]`)
	put(t, dir, OpsFile, `[{"uuid":"u1","name":"Ana","level":3,"bypassesPlayerLimit":true},{"name":"\u001b[2J","level":4}]`)
	put(t, dir, BansFile, `[{"uuid":"u1","name":"Ana","reason":"grief"},{"level":1}]`)
	put(t, dir, KnownFile, `[{"name":"Zoe","uuid":"u2","expiresOn":"x"},{"name":"Ana","uuid":"u1"}]`)
	ana := Entry{UUID: "u1", Name: "Ana"}

	if got, err := Whitelist(dir); err != nil || !slices.Equal(got, []Entry{ana}) {
		t.Errorf("Whitelist = %v, %v", got, err)
	}
	if got, err := Ops(dir); err != nil || !slices.Equal(got, []Op{{ana, 3}}) {
		t.Errorf("Ops = %v, %v", got, err)
	}
	if got, err := Bans(dir); err != nil || !slices.Equal(got, []Ban{{ana, "grief"}}) {
		t.Errorf("Bans = %v, %v", got, err)
	}
	if got, err := Known(dir); err != nil || !slices.Equal(got, []Entry{{UUID: "u2", Name: "Zoe"}, ana}) {
		t.Errorf("Known = %v, %v", got, err)
	}
}

func TestMissingFileIsEmpty(t *testing.T) {
	dir := t.TempDir()
	if got, err := Ops(dir); err != nil || len(got) != 0 {
		t.Errorf("Ops = %v, %v", got, err)
	}
	if there, err := Remove(dir, OpsFile, "Steve"); err != nil || there {
		t.Errorf("Remove = %v, %v", there, err)
	}
	if _, err := os.Lstat(filepath.Join(dir, OpsFile)); !os.IsNotExist(err) {
		t.Errorf("removing from a missing file made it: %v", err)
	}
	if err := Add(dir, steve); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(dir, WhitelistFile))
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Errorf("new file: %v, %v", info, err)
	}
}

func TestReadRefuses(t *testing.T) {
	const content = `[{"name":"Steve","level":1}]`
	cases := map[string]func(t *testing.T, path string) (kept string){
		"link": func(t *testing.T, path string) string {
			target := put(t, t.TempDir(), "target.json", content)
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
			return target
		},
		"pipe": func(t *testing.T, path string) string {
			if err := syscall.Mkfifo(path, 0o600); err != nil {
				t.Fatal(err)
			}
			return ""
		},
		"over 4 MiB": func(t *testing.T, path string) string {
			return put(t, filepath.Dir(path), OpsFile, content+strings.Repeat(" ", 4<<20))
		},
		"not JSON": func(t *testing.T, path string) string {
			return put(t, filepath.Dir(path), OpsFile, content[1:])
		},
	}
	for name, make := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, OpsFile)
			kept := make(t, path)
			var before []byte
			if kept != "" {
				before, _ = os.ReadFile(kept)
			}
			was, err := os.Lstat(path)
			if err != nil {
				t.Fatal(err)
			}

			if _, err := Ops(dir); err == nil {
				t.Error("Ops gave no error")
			}
			if err := SetLevel(dir, steve, 4); err == nil {
				t.Error("SetLevel gave no error")
			}
			if _, err := Remove(dir, OpsFile, "Steve"); err == nil {
				t.Error("Remove gave no error")
			}

			if is, err := os.Lstat(path); err != nil || !os.SameFile(was, is) {
				t.Errorf("the file was replaced: %v", err)
			}
			if kept != "" {
				if after, err := os.ReadFile(kept); err != nil || !bytes.Equal(after, before) {
					t.Errorf("the file changed: %v", err)
				}
			}
		})
	}
}

func TestSetLevelKeepsTheRest(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, OpsFile, `[{"uuid":"u1","name":"Steve","level":1,"bypassesPlayerLimit":true,"other":1},{"name":"not valid","x":[2]}]`)
	if err := SetLevel(dir, steve, 3); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"uuid": "u1", "name": "Steve", "level": 3.0, "bypassesPlayerLimit": true, "other": 1.0},
		{"name": "not valid", "x": []any{2.0}},
	}
	if got := written(t, dir, OpsFile); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestSetLevelAddsWithBypassFalse(t *testing.T) {
	dir := t.TempDir()
	if err := SetLevel(dir, steve, 2); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{{"uuid": steve.UUID, "name": "Steve", "level": 2.0, "bypassesPlayerLimit": false}}
	if got := written(t, dir, OpsFile); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
}

func TestRemoveKeepsTheOthers(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, WhitelistFile, `[{"name":"Ana","other":1},{"name":"Steve"},{"name":"not valid"}]`)
	if there, err := Remove(dir, WhitelistFile, "Steve"); err != nil || !there {
		t.Fatalf("Remove = %v, %v", there, err)
	}
	want := []map[string]any{{"name": "Ana", "other": 1.0}, {"name": "not valid"}}
	if got := written(t, dir, WhitelistFile); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if there, err := Remove(dir, WhitelistFile, "Steve"); err != nil || there {
		t.Errorf("Remove again = %v, %v", there, err)
	}
}

func TestRemovingTheLastLeavesAnEmptyList(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, WhitelistFile, `[{"name":"Steve"}]`)
	if _, err := Remove(dir, WhitelistFile, "Steve"); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != "[]" {
		t.Errorf("got %q, %v", data, err)
	}
}

func TestNamesIgnoreCase(t *testing.T) {
	if !Same("Steve", "sTEVE") || Same("Steve", "Alex") {
		t.Error("Same")
	}
	dir := t.TempDir()
	put(t, dir, OpsFile, `[{"name":"Steve","level":1}]`)
	put(t, dir, WhitelistFile, `[{"name":"Steve"}]`)
	lower := Entry{Name: "steve"}
	if err := SetLevel(dir, lower, 4); err != nil {
		t.Fatal(err)
	}
	if got, err := Ops(dir); err != nil || !slices.Equal(got, []Op{{Entry{Name: "Steve"}, 4}}) {
		t.Errorf("Ops = %v, %v", got, err)
	}
	if err := Add(dir, lower); err != nil {
		t.Fatal(err)
	}
	if got, err := Whitelist(dir); err != nil || !slices.Equal(got, []Entry{{Name: "Steve"}}) {
		t.Errorf("Whitelist = %v, %v", got, err)
	}
	if there, err := Remove(dir, WhitelistFile, "STEVE"); err != nil || !there {
		t.Errorf("Remove = %v, %v", there, err)
	}
}

func TestInvalidNamesAreNotWritten(t *testing.T) {
	dir := t.TempDir()
	bad := Entry{Name: "no way"}
	if Add(dir, bad) == nil || SetLevel(dir, bad, 1) == nil || AddBan(dir, bad, "") == nil {
		t.Error("an invalid name was accepted")
	}
	if _, err := Remove(dir, WhitelistFile, bad.Name); err == nil {
		t.Error("Remove accepted an invalid name")
	}
	if files, err := os.ReadDir(dir); err != nil || len(files) != 0 {
		t.Errorf("files = %v, %v", files, err)
	}
}

func TestAddBan(t *testing.T) {
	dir := t.TempDir()
	start := time.Now().Truncate(time.Second)
	if err := AddBan(dir, steve, "grief"); err != nil {
		t.Fatal(err)
	}
	got := written(t, dir, BansFile)
	if len(got) != 1 {
		t.Fatalf("got %v", got)
	}
	created, _ := got[0]["created"].(string)
	at, err := time.Parse("2006-01-02 15:04:05 -0700", created)
	if err != nil || at.Before(start) || at.After(time.Now()) {
		t.Errorf("created = %q, %v", created, err)
	}
	delete(got[0], "created")
	want := map[string]any{"uuid": steve.UUID, "name": "Steve", "source": "mcsctl", "expires": "forever", "reason": "grief"}
	if !reflect.DeepEqual(got[0], want) {
		t.Errorf("got %v", got[0])
	}

	before, _ := os.ReadFile(filepath.Join(dir, BansFile))
	if err := AddBan(dir, Entry{Name: "steve"}, "other"); err != nil {
		t.Fatal(err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, BansFile)); !bytes.Equal(before, after) {
		t.Errorf("the ban changed: %s", after)
	}
}

func TestModeIsKept(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, WhitelistFile, `[]`)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := Add(dir, steve); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mode: %v, %v", info, err)
	}
}
