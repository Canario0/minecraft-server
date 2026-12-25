// SPDX-License-Identifier: GPL-3.0-only

package daemon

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
	for name, make := range map[string]func() error{
		"link":         func() error { return os.Symlink(elsewhere, path) },
		"pipe":         func() error { return syscall.Mkfifo(path, 0o600) },
		"too big":      func() error { return os.WriteFile(path, []byte(`{"whitelist":[]}`+strings.Repeat(" ", 4<<20)), 0o600) },
		"broken":       func() error { return os.WriteFile(path, []byte(`{"whitelist":[`), 0o600) },
		"no whitelist": func() error { return os.WriteFile(path, []byte(`{"whitelist":null}`), 0o600) },
	} {
		t.Run(name, func(t *testing.T) {
			must(t, make())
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

func TestMergedKeepsWhoWasAddedInTheGame(t *testing.T) {
	var (
		saved   = roster.Entry{UUID: "u1", Name: "Ana"}
		admin   = roster.Entry{UUID: "u2", Name: "Bea"}
		added   = roster.Entry{UUID: "u3", Name: "Cai"}
		another = roster.Entry{UUID: "u4", Name: "Ana"}
		nobody  = roster.Entry{Name: "Dan"} // Minecraft does not read an entry without account
	)
	m := &maintenance{
		Whitelist: json.RawMessage(`[{"uuid":"u1","name":"Ana","note":1},{"name":"Dan"}]`),
		Temporary: []roster.Entry{admin},
	}
	got, err := m.merged([]roster.Entry{saved, admin, added, another, nobody})
	must(t, err)
	want := `[{"name":"Ana","note":1,"uuid":"u1"},{"name":"Dan"},{"name":"Cai","uuid":"u3"},{"name":"Ana","uuid":"u4"}]`
	var list []map[string]any
	must(t, json.Unmarshal(got, &list))
	sorted, err := json.Marshal(list)
	must(t, err)
	if string(sorted) != want {
		t.Errorf("merged = %s", sorted)
	}

	m.Whitelist = json.RawMessage(`[]`)
	if got, err := m.merged([]roster.Entry{admin}); err != nil || !slices.Equal(got, []byte(`[]`)) {
		t.Errorf("merged of nobody = %s, %v", got, err)
	}
}
