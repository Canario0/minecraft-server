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

func named(name string) func(Entry) bool { return func(e Entry) bool { return Same(e.Name, name) } }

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
	if got, err := Bans(dir); err != nil || !slices.Equal(got, []Ban{{Entry: ana, Reason: "grief"}}) {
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
	if there, err := Remove(dir, OpsFile, "Steve", named("Steve")); err != nil || there {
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
	ana, zoe := Entry{UUID: "u1", Name: "Ana"}, Entry{UUID: "u2", Name: "Zoe"}
	if err := Add(dir, ana, steve, zoe, ana); err != nil {
		t.Fatal(err)
	}
	if got, err := Whitelist(dir); err != nil || !slices.Equal(got, []Entry{steve, ana, zoe}) {
		t.Errorf("several at once: %v, %v", got, err)
	}
	if err := Add(dir, Entry{UUID: "u3", Name: "Eva"}, Entry{UUID: "u4", Name: "a b"}); err == nil {
		t.Error("a bad name was added")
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
			if _, err := Remove(dir, OpsFile, "Steve", named("Steve")); err == nil {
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
	put(t, dir, OpsFile, `[{"uuid":"069A79F4-44E9-4726-A5BE-FCA90E38AAF5","name":"Before","level":1,"bypassesPlayerLimit":true,"other":1},`+
		`{"uuid":"u2","name":"steve","level":4},{"name":"not valid","x":[2]}]`)
	if err := SetLevel(dir, steve, 3); err != nil {
		t.Fatal(err)
	}
	want := []map[string]any{
		{"uuid": strings.ToUpper(steve.UUID), "name": "Before", "level": 3.0, "bypassesPlayerLimit": true, "other": 1.0},
		{"uuid": "u2", "name": "steve", "level": 4.0},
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
	if there, err := Remove(dir, WhitelistFile, "Steve", named("Steve")); err != nil || !there {
		t.Fatalf("Remove = %v, %v", there, err)
	}
	want := []map[string]any{{"name": "Ana", "other": 1.0}, {"name": "not valid"}}
	if got := written(t, dir, WhitelistFile); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if there, err := Remove(dir, WhitelistFile, "Steve", named("Steve")); err != nil || there {
		t.Errorf("Remove again = %v, %v", there, err)
	}
}

func TestRemovingTheLastLeavesAnEmptyList(t *testing.T) {
	dir := t.TempDir()
	path := put(t, dir, WhitelistFile, `[{"name":"Steve"}]`)
	if _, err := Remove(dir, WhitelistFile, "Steve", named("Steve")); err != nil {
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
	put(t, dir, OpsFile, `[{"uuid":"u1","name":"Steve","level":1}]`)
	put(t, dir, WhitelistFile, `[{"uuid":"u1","name":"Steve"}]`)
	lower, is := Entry{UUID: "u1", Name: "steve"}, Entry{UUID: "u1", Name: "Steve"}
	if err := SetLevel(dir, lower, 4); err != nil {
		t.Fatal(err)
	}
	if got, err := Ops(dir); err != nil || !slices.Equal(got, []Op{{is, 4}}) {
		t.Errorf("Ops = %v, %v", got, err)
	}
	if err := Add(dir, lower); err != nil {
		t.Fatal(err)
	}
	if got, err := Whitelist(dir); err != nil || !slices.Equal(got, []Entry{is}) {
		t.Errorf("Whitelist = %v, %v", got, err)
	}
	if there, err := Remove(dir, WhitelistFile, "STEVE", named("STEVE")); err != nil || !there {
		t.Errorf("Remove = %v, %v", there, err)
	}
}

func TestInvalidNamesAreNotWritten(t *testing.T) {
	dir := t.TempDir()
	bad := Entry{Name: "no way"}
	if Add(dir, bad) == nil || SetLevel(dir, bad, 1) == nil || AddBan(dir, bad, "") == nil {
		t.Error("an invalid name was accepted")
	}
	if _, err := Remove(dir, WhitelistFile, bad.Name, named(bad.Name)); err == nil {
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
	if err := AddBan(dir, Entry{UUID: steve.UUID, Name: "steve"}, "other"); err != nil {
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

func TestAccountsThatHaveNotExpired(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, KnownFile, `[{"uuid":"1","name":"Now","expiresOn":"2099-01-01 00:00:00 +0000"},{"uuid":"2","name":"Past","expiresOn":"2020-01-01 00:00:00 +0000"},
		{"uuid":"3","name":"Bad","expiresOn":"2099"},{"uuid":"4","name":"None"},{"name":"Ghost","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	if got, err := Accounts(dir); err != nil || !slices.Equal(got, []Entry{{UUID: "1", Name: "Now"}}) {
		t.Errorf("Accounts = %v, %v", got, err)
	}
	if got, err := Known(dir); err != nil || len(got) != 5 {
		t.Errorf("Known = %v, %v", got, err)
	}
}

func TestAddIsOfTheAccount(t *testing.T) {
	dir := t.TempDir()
	before := put(t, dir, WhitelistFile, `[{"uuid":"u1","name":"Before"},{"uuid":"u2","name":"Ana"}]`)
	if err := Add(dir, Entry{"u1", "After"}); err != nil {
		t.Fatal(err)
	}
	if data, _ := os.ReadFile(before); strings.Contains(string(data), "After") {
		t.Errorf("listed twice: %s", data)
	}
	if err := Add(dir, Entry{"u3", "Ana"}); err != nil {
		t.Fatal(err)
	}
	if got, err := Whitelist(dir); err != nil || !slices.Equal(got, []Entry{{"u1", "Before"}, {"u2", "Ana"}, {"u3", "Ana"}}) {
		t.Errorf("Whitelist = %v, %v", got, err)
	}
}

func TestBansWithAnEnd(t *testing.T) {
	for expires, want := range map[string]struct{ expired, replaced bool }{
		"2020-01-01 00:00:00 +0000": {true, true}, "2099-01-01 00:00:00 +0000": {false, true},
		"forever": {}, "": {}, "tomorrow": {},
	} {
		dir := t.TempDir()
		put(t, dir, BansFile, `[{"uuid":"u1","name":"Before","reason":"old","expires":"`+expires+`"},{"uuid":"u2","name":"Ana","reason":"x"}]`)
		bans, err := Bans(dir)
		if err != nil || len(bans) != 2 || bans[0].Expired() != want.expired {
			t.Errorf("%q: %+v, %v", expires, bans, err)
		}
		if err := AddBan(dir, Entry{"u1", "After"}, "new"); err != nil {
			t.Fatal(err)
		}
		bans, err = Bans(dir)
		if err != nil || len(bans) != 2 || (bans[1] == Ban{Entry{"u1", "After"}, "new", "forever"}) != want.replaced {
			t.Errorf("%q: after a ban: %+v, %v", expires, bans, err)
		}
	}
}

func TestADateThatIsNoText(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, BansFile, `[{"uuid":"1","name":"Ana","expires":5},{"uuid":"2","name":"Eva","expires":{"x":1}}]`)
	put(t, dir, KnownFile, `[{"uuid":"1","name":"Ana","expiresOn":5},{"uuid":"2","name":"Eva","expiresOn":"2099-01-01 00:00:00 +0000"}]`)
	if got, err := Bans(dir); err != nil || len(got) != 2 || got[0].Expired() || !got[0].Ends().IsZero() {
		t.Errorf("Bans = %+v, %v", got, err)
	}
	if got, err := Accounts(dir); err != nil || !slices.Equal(got, []Entry{{"2", "Eva"}}) {
		t.Errorf("Accounts = %v, %v", got, err)
	}
}

// The UUID with which a server without accounts let each one in.
func TestOfflineUUID(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]string{
		"Notch": "b50ad385-829d-3141-a216-7e7d7539ba7f",
		"Alex":  "36532b5e-c442-3dbb-a24c-c7e55d0f979a",
	} {
		if got := OfflineUUID(name); got != want {
			t.Errorf("%s: %s, want %s", name, got, want)
		}
	}
}

func TestRawOfNoFileIsAnEmptyList(t *testing.T) {
	dir := t.TempDir()
	for _, content := range []string{"", "null"} {
		if content != "" {
			put(t, dir, WhitelistFile, content)
		}
		if got, err := Raw(dir, WhitelistFile); err != nil || string(got) != "[]" {
			t.Errorf("Raw of %q = %s, %v", content, got, err)
		}
	}
}

func TestRawAndReplace(t *testing.T) {
	dir := t.TempDir()
	const content = `[{"uuid":"u1","name":"Ana","note":1}]`
	path := put(t, dir, WhitelistFile, content)
	if err := os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	if got, err := Raw(dir, WhitelistFile); err != nil || string(got) != content {
		t.Errorf("Raw = %s, %v", got, err)
	}
	if err := Replace(dir, WhitelistFile, json.RawMessage(`[]`)); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "[]" {
		t.Errorf("replaced with %s, %v", data, err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %v, %v", info.Mode(), err)
	}
	for _, content := range []string{`{}`, `["Ana"]`, `[`} {
		put(t, dir, WhitelistFile, content)
		if got, err := Raw(dir, WhitelistFile); err == nil || !strings.Contains(err.Error(), path) {
			t.Errorf("Raw of %s = %s, %v", content, got, err)
		}
	}
}

func TestEditAList(t *testing.T) {
	list := json.RawMessage(`[{"uuid":"u1","name":"Ana","note":1}]`)
	ana := Entry{UUID: "U1", Name: "Ana"}
	if got, err := AddTo(list, ana); err != nil || string(got) != string(list) {
		t.Errorf("adding who is there = %s, %v", got, err)
	}
	if _, err := AddTo(list, Entry{UUID: "u2", Name: "not valid"}); err == nil {
		t.Error("an invalid name was added")
	}
	both, err := AddTo(list, steve)
	if err != nil {
		t.Fatal(err)
	}
	got, found, err := RemoveFrom(both, named("Steve"))
	if err != nil || !found || strings.Contains(string(got), "Steve") || !strings.Contains(string(got), `"note": 1`) {
		t.Errorf("RemoveFrom = %s, %v, %v", got, found, err)
	}
	if got, found, err := RemoveFrom(list, named("Steve")); err != nil || found || string(got) != string(list) {
		t.Errorf("removing who is not there = %s, %v, %v", got, found, err)
	}
	if got, _, err := RemoveFrom(list, named("Ana")); err != nil || string(got) != "[]" {
		t.Errorf("removing the last one = %s, %v", got, err)
	}
}
