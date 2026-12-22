// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestPackageNotes(t *testing.T) {
	place(t)
	for _, tt := range []struct {
		lang string
		args []string
		want string
	}{
		{"C", []string{"java", "25"}, "✓ Java 25\n"},
		{"C", []string{"user_created"}, "✓ User minecraft created, without root access\n"},
		{"es_ES.UTF-8", []string{"user_created"}, "✓ Usuario minecraft creado, sin acceso root\n"},
		{"C", []string{"permission"}, "To use mcsctl without sudo, give yourself permission:\n  sudo usermod -aG minecraft $USER\n"},
		{"es_ES.UTF-8", []string{"permission"}, "date permiso:\n  sudo usermod -aG minecraft $USER\n"},
		{"es_ES.UTF-8", []string{"relogin"}, "cierra la sesión"},
		{"C", []string{"next"}, "type mcsctl to create your server"},
		{"es_ES.UTF-8", []string{"next"}, "escribe mcsctl para crear tu servidor"},
		{"C", []string{"taken", "0.2.0"}, "mcsctl 0.2.0 is running"},
		{"C", []string{"not_taken", "0.2.0"}, "mcsctl status"},
		{"C", []string{"reload_failed", "0.2.0"}, "sudo systemctl reload mcsctl"},
		{"C", []string{"unit_changed"}, "sudo systemctl restart mcsctl"},
		{"C", []string{"not_started"}, "journalctl -u mcsctl"},
		{"es_ES.UTF-8", []string{"systemd_failed", "daemon-reload"}, "systemctl daemon-reload"},
	} {
		t.Setenv("LC_ALL", tt.lang)
		code, out, errOut := call(append([]string{"package-note"}, tt.args...)...)
		if code != 0 || !strings.Contains(out, tt.want) || errOut != "" {
			t.Errorf("%s %v: %d %q %q, want %q", tt.lang, tt.args, code, out, errOut, tt.want)
		}
	}
}

func TestPackageNotesFollowTheSettings(t *testing.T) {
	p := place(t)
	must(t, os.WriteFile(p.Config, []byte("[ui]\nlanguage = \"es\"\n"), 0o644))
	if _, out, _ := call("package-note", "next"); !strings.Contains(out, "escribe mcsctl") {
		t.Errorf("%q", out)
	}
	must(t, os.WriteFile(filepath.Join(p.Config), []byte("[ui]\nlanguage = \"en\"\n"), 0o644))
	t.Setenv("LC_ALL", "es_ES.UTF-8")
	if _, out, _ := call("package-note", "next"); !strings.Contains(out, "type mcsctl") {
		t.Errorf("%q", out)
	}
}

// The scripts of the package run as root, and the folder of the settings is open to the
// account of the service: what it leaves there must not stop an install.
func TestPackageNotesWithSettingsThatAreNotAFile(t *testing.T) {
	p := place(t)
	must(t, syscall.Mkfifo(p.Config, 0o644))
	done := make(chan string, 1)
	go func() { _, out, _ := call("package-note", "next"); done <- out }()
	select {
	case out := <-done:
		if !strings.Contains(out, "type mcsctl") {
			t.Errorf("%q", out)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it waits for the named pipe")
	}
}

func TestPackageNotesRefuseWhatTheyDoNotKnow(t *testing.T) {
	place(t)
	for _, args := range [][]string{{}, {"nonsense"}, {"java"}, {"java", "25", "26"}, {"next", "x"}} {
		code, out, errOut := call(append([]string{"package-note"}, args...)...)
		if code == 0 || out != "" || errOut == "" {
			t.Errorf("%v: %d %q %q", args, code, out, errOut)
		}
	}
	if _, out, _ := call("--help"); strings.Contains(out, "package-note") {
		t.Errorf("the help shows it:\n%s", out)
	}
}
