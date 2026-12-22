// SPDX-License-Identifier: GPL-3.0-only

//go:build linux

package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

func TestJavaUpdatedWarns(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	proc := t.TempDir() // a fake /proc
	m.o.proc = proc
	m.install()
	r := m.boot()
	r.until("running")
	pid := r.d.sup.Snapshot().PID
	maps := filepath.Join(proc, strconv.Itoa(pid), "maps")
	must(t, os.MkdirAll(filepath.Dir(maps), 0o755))
	updated := func() bool { return slices.Contains(warningKeys(r.status()), "daemon.java_updated") }

	if updated() {
		t.Error("a warning without maps")
	}
	const jvm = "/usr/lib/jvm/java-25-openjdk-amd64/lib/server/libjvm.so"
	before := "7f0a1c000000-7f0a1d000000 r-xp 00000000 08:01 1234    " + jvm + "\n" +
		"7f0a1e000000-7f0a1e021000 rw-s 00000000 00:1d 99      /tmp/hsperfdata_minecraft/42 (deleted)\n" +
		"7f0a1f000000-7f0a1f001000 r--p 00000000 08:01 77      /usr/lib/jvm/java-25-openjdk-amd64/lib/libjvm.so.bak\n"
	must(t, os.WriteFile(maps, []byte(before), 0o644))
	if updated() {
		t.Error("a warning with the same Java and other files deleted")
	}

	after := before + "7f0a20000000-7f0a21000000 r-xp 00000000 08:01 1234    " + jvm + " (deleted)\n"
	must(t, os.WriteFile(maps, []byte(after), 0o644))
	st := r.status()
	i := slices.Index(warningKeys(st), "daemon.java_updated")
	if i < 0 {
		t.Fatalf("no warning: %+v", st.Warnings)
	}
	if text := i18n.New("en").M(st.Warnings[i]); !strings.Contains(text, "mcsctl restart") {
		t.Errorf("it does not say how to restart: %q", text)
	}

	must(t, r.Stop(t.Context(), api.StopOptions{}))
	if updated() {
		t.Error("a warning with Minecraft stopped")
	}
}
