// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/paths"
	"github.com/Canario0/minecraft-server/internal/roster"
)

// compact is data without the spaces that writing it may change.
func compact(t *testing.T, data []byte) string {
	t.Helper()
	var b bytes.Buffer
	must(t, json.Compact(&b, data))
	return b.String()
}

func TestMaintenanceFile(t *testing.T) {
	d := &daemon{p: paths.Paths{ServerDir: t.TempDir()}}
	path := filepath.Join(d.p.ServerDir, ".mcsctl", "maintenance.json")

	if m, err := d.maintenance(); m != nil || err != nil {
		t.Fatalf("without the file: %v, %v", m, err)
	}
	must(t, d.forgetMaintenance())

	saved := &maintenance{
		Phase:     "closed",
		Whitelist: json.RawMessage(`[{"uuid":"u1","name":"Ana","note":{"since":2020}}]`),
		On:        true,
		Temporary: []roster.Entry{{UUID: "u2", Name: "Bea"}},
		User:      "ana",
		Reason:    "new disk",
		At:        time.Date(2026, 12, 25, 12, 30, 0, 0, time.UTC),
	}
	must(t, d.saveMaintenance(saved))
	if info, err := os.Lstat(path); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("saved as %v, %v", info, err)
	}
	got, err := d.maintenance()
	must(t, err)
	if list := compact(t, got.Whitelist); list != string(saved.Whitelist) {
		t.Errorf("whitelist = %s", list)
	}
	got.Whitelist = saved.Whitelist
	if !reflect.DeepEqual(got, saved) {
		t.Errorf("read %+v, saved %+v", got, saved)
	}
	must(t, d.forgetMaintenance())
	if m, err := d.maintenance(); m != nil || err != nil {
		t.Errorf("after forgetting it: %v, %v", m, err)
	}

	elsewhere := filepath.Join(t.TempDir(), "other.json")
	must(t, os.WriteFile(elsewhere, []byte(`{"whitelist":[]}`), 0o600))
	for name, write := range map[string]func() error{
		"link":         func() error { return os.Symlink(elsewhere, path) },
		"pipe":         func() error { return syscall.Mkfifo(path, 0o600) },
		"too big":      func() error { return os.WriteFile(path, []byte(`{"whitelist":[]}`+strings.Repeat(" ", 4<<20)), 0o600) },
		"broken":       func() error { return os.WriteFile(path, []byte(`{"whitelist":[`), 0o600) },
		"no whitelist": func() error { return os.WriteFile(path, []byte(`{"whitelist":null}`), 0o600) },
		"names only":   func() error { return os.WriteFile(path, []byte(`{"whitelist":["Ana"]}`), 0o600) },
		"numbers":      func() error { return os.WriteFile(path, []byte(`{"whitelist":[1]}`), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			must(t, write())
			defer os.Remove(path)
			before, err := os.Lstat(path)
			must(t, err)
			if m, err := d.maintenance(); m != nil || err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("maintenance() = %v, %v", m, err)
			}
			after, err := os.Lstat(path)
			must(t, err)
			if !os.SameFile(before, after) || !before.ModTime().Equal(after.ModTime()) {
				t.Error("the file was changed")
			}
		})
	}

	t.Run("folder is a link", func(t *testing.T) {
		d := &daemon{p: paths.Paths{ServerDir: t.TempDir()}}
		target := t.TempDir()
		other := filepath.Join(target, "maintenance.json")
		must(t, os.WriteFile(other, []byte(`{"whitelist":[]}`), 0o600))
		must(t, os.Symlink(target, d.restoreWork()))
		if _, err := d.maintenance(); err == nil {
			t.Error("read through it")
		}
		if err := d.saveMaintenance(saved); err == nil {
			t.Error("written through it")
		}
		if err := d.forgetMaintenance(); err == nil {
			t.Error("removed through it")
		}
		if data, err := os.ReadFile(other); err != nil || string(data) != `{"whitelist":[]}` {
			t.Errorf("behind it: %s, %v", data, err)
		}
	})

	t.Run("too big to be read back", func(t *testing.T) {
		big := *saved
		big.Reason = strings.Repeat("x", 4<<20)
		if err := d.saveMaintenance(&big); err == nil {
			t.Error("saved")
		}
		if _, err := os.Lstat(path); !os.IsNotExist(err) {
			t.Errorf("left a file: %v", err)
		}
	})
}

// A plugin can write the file too.
func TestMaintenanceWithHugeTexts(t *testing.T) {
	t.Parallel()
	m, r := maintained{on: true}.boot(t)
	r.close()
	saved, err := r.d.maintenance()
	must(t, err)
	huge := strings.Repeat("x", 1<<20)
	saved.Reason, saved.User, saved.By = huge, huge, huge
	must(t, r.d.saveMaintenance(saved))
	st := r.status()
	if data, err := json.Marshal(st); err != nil || len(data) > 16<<10 || st.Maintenance == nil {
		t.Errorf("the status has %d bytes, %v", len(data), err)
	}
	r.open()
	m.wantOpen(true)
}

func TestMergedKeepsWhoWasAddedInTheGame(t *testing.T) {
	m := &maintenance{
		Whitelist: json.RawMessage(`[{"uuid":"u1","name":"Ana","note":1},{"name":"Dan"}]`),
		Temporary: []roster.Entry{{UUID: "u2", Name: "Bea"}},
	}
	// Saved, temporary, added, the same name with another account, one without account,
	// which Minecraft does not read, and names that mcsctl would not type.
	got, err := m.merged(json.RawMessage(`[
		{"uuid":"U1","name":"Ana"},
		{"uuid":"u2","name":"Bea"},
		{"uuid":"u3","name":"Cai","since":{"year":2020}},
		{"uuid":"u4","name":"Ana"},
		{"name":"Dan"},
		{"uuid":"u5","name":".Bedrock Name"},
		{"uuid":"u6","name":""},
		{"uuid":"u3","name":"Cai"}
	]`))
	must(t, err)
	want := `[{"name":"Ana","note":1,"uuid":"u1"},{"name":"Dan"},{"name":"Cai","since":{"year":2020},"uuid":"u3"},` +
		`{"name":"Ana","uuid":"u4"},{"name":".Bedrock Name","uuid":"u5"},{"name":"","uuid":"u6"}]`
	var list []map[string]any
	must(t, json.Unmarshal(got, &list))
	sorted, err := json.Marshal(list)
	must(t, err)
	if string(sorted) != want {
		t.Errorf("merged = %s", sorted)
	}

	m.Whitelist = json.RawMessage(`[]`)
	if got, err := m.merged(json.RawMessage(`[{"uuid":"u2","name":"Bea"}]`)); err != nil || string(got) != `[]` {
		t.Errorf("merged of nobody = %s, %v", got, err)
	}
}
