package cli

import (
	"bytes"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// answering runs mcsctl for somebody who writes that in a terminal.
func answering(text string, args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	a := newApp("9.9", &out, &errOut)
	a.in, a.terminal = strings.NewReader(text), func() bool { return true }
	code = a.run(args)
	return code, out.String(), errOut.String()
}

func overdue() api.Status {
	st := up("stopping", time.Minute)
	st.StopOverdue = true
	return st
}

// Only for a stop that takes too long: it neither asks nor does anything before.
func TestStopForceTooSoon(t *testing.T) {
	for _, phase := range []string{"running", "starting", "stopping"} {
		b := &fakeBackend{status: func() api.Status { return up(phase, 0) }}
		serve(t, place(t), b)
		for _, args := range [][]string{{"stop", "--force"}, {"stop", "--force", "--yes"}} {
			code, out, errOut := answering("y\n", args...)
			if code != 1 || b.calls != nil || out != "" || !strings.HasSuffix(errOut, ": mcsctl stop\n") {
				t.Errorf("%s %v: %d %q %q %v", phase, args, code, out, errOut, b.calls)
			}
		}
	}
}

func TestStopForce(t *testing.T) {
	p := place(t)
	b := &fakeBackend{}
	late := overdue()
	b.status = func() api.Status {
		if slices.Contains(b.calls, "kill") {
			return up("stopped", 0)
		}
		return late
	}
	serve(t, p, b)
	force := []string{"stop", "--force"}

	code, _, errOut := call(force...)
	if code != 1 || b.calls != nil || !strings.Contains(errOut, "--yes") {
		t.Errorf("without a terminal: %d %q %v", code, errOut, b.calls)
	}
	for _, text := range []string{"", "\n", "n\n", "what\n", "yesterday\n"} {
		code, out, _ := answering(text, force...)
		if code != 1 || b.calls != nil || !strings.Contains(out, "is not saved") {
			t.Errorf("%q: %d %q %v", text, code, out, b.calls)
		}
	}
	for lang, texts := range map[string][]string{"en": {"y\n", "YES\n", "y"}, "es": {"y\n", "yes\n", "s\n", "Sí\n", "si\n"}} {
		t.Setenv("LC_ALL", lang)
		for _, text := range texts {
			b.calls = nil
			code, out, errOut := answering(text, force...)
			if code != 0 || !slices.Equal(b.calls, []string{"kill"}) || errOut != "" || !strings.Contains(out, "[y/N]") {
				t.Errorf("%s %q: %d %q %q %v", lang, text, code, out, errOut, b.calls)
			}
		}
	}
	t.Setenv("LC_ALL", "C")
	b.calls = nil
	code, out, errOut := call("stop", "--force", "--yes")
	if code != 0 || !slices.Equal(b.calls, []string{"kill"}) || errOut != "" || !strings.HasSuffix(out, "Minecraft has stopped\n") || !b.since.Equal(late.Since) {
		t.Errorf("--yes: %d %q %q %v", code, out, errOut, b.calls)
	}
}

// There is nothing to ask about.
func TestStopForceWithoutMinecraft(t *testing.T) {
	b := &fakeBackend{status: func() api.Status { return up("stopped", 0) }}
	serve(t, place(t), b)
	code, out, errOut := answering("y\n", "stop", "--force")
	if code != 1 || b.calls != nil || out != "" || errOut != "Error: the server is not running\n" {
		t.Errorf("%d %q %q %v", code, out, errOut, b.calls)
	}
}

// A restart that waits for Minecraft to stop goes on.
func TestStopForceDuringRestart(t *testing.T) {
	b := &fakeBackend{}
	b.status = func() api.Status {
		if b.calls != nil {
			return up("starting", 0)
		}
		return overdue()
	}
	serve(t, place(t), b)
	code, out, errOut := call("stop", "--force", "--yes")
	if code != 0 || errOut != "" || strings.Contains(out, "has stopped") || !strings.Contains(out, "starting again") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
}

func TestStopThatTimesOutOffersForce(t *testing.T) {
	b := &fakeBackend{err: supervisor.ErrStopTimeout}
	serve(t, place(t), b)
	for lang, want := range map[string]string{"en": "without saving", "es": "sin guardar"} {
		t.Setenv("LC_ALL", lang)
		b.calls = nil
		code, _, errOut := answering("y\ny\n", "stop")
		if code != 1 || !strings.Contains(errOut, "mcsctl stop --force") || !strings.Contains(errOut, want) || !slices.Equal(b.calls, []string{"stop"}) {
			t.Errorf("%s: %d %q %v", lang, code, errOut, b.calls)
		}
	}
}
