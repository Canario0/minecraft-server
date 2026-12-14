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

func TestStopForce(t *testing.T) {
	p := place(t)
	b := &fakeBackend{}
	alive := up("running", 0)
	alive.Players = &api.Players{Online: 3, Max: 20}
	b.status = func() api.Status {
		if slices.Contains(b.calls, "kill") {
			return up("stopped", 0)
		}
		return alive
	}
	serve(t, p, b)
	force := []string{"stop", "--force"}

	code, _, errOut := call(force...)
	if code != 1 || b.calls != nil || b.players || !strings.Contains(errOut, "--yes") {
		t.Errorf("without a terminal: %d %q %v", code, errOut, b.calls)
	}
	for _, text := range []string{"", "\n", "n\n", "what\n", "yesterday\n"} {
		code, out, _ := answering(text, force...)
		if code != 1 || b.calls != nil || !strings.Contains(out, "without saving") || !strings.Contains(out, "3 players are connected") {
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
	b.players = false
	code, out, errOut := call("stop", "--force", "--yes")
	if code != 0 || b.players || !slices.Equal(b.calls, []string{"kill"}) || errOut != "" || !strings.HasSuffix(out, "Minecraft has stopped\n") || !b.killed.Equal(alive.Started) {
		t.Errorf("--yes: %d %q %q %v", code, out, errOut, b.calls)
	}
}

// Java is alive in all of them.
func TestStopForceInEveryPhase(t *testing.T) {
	for _, phase := range []string{"starting", "running", "stopping"} {
		for _, args := range [][]string{{"stop", "--force"}, {"stop", "--force", "--yes"}} {
			b := &fakeBackend{}
			b.status = func() api.Status {
				if b.calls != nil {
					return up("stopped", 0)
				}
				return up(phase, 0)
			}
			serve(t, place(t), b)
			code, out, errOut := answering("y\n", args...)
			if code != 0 || !slices.Equal(b.calls, []string{"kill"}) || strings.Contains(out, "connected") {
				t.Errorf("%s %v: %d %q %q %v", phase, args, code, out, errOut, b.calls)
			}
		}
	}
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// The question is about the Minecraft that there was when it was asked.
func TestStopForceIsForWhatWasSeen(t *testing.T) {
	seen, other := up("running", time.Hour), up("running", time.Minute)
	now := seen
	b := &fakeBackend{status: func() api.Status { return now }, err: api.Fail(409, "daemon.other_run")}
	serve(t, place(t), b)
	var out, errOut bytes.Buffer
	a := newApp("9.9", &out, &errOut)
	a.terminal = func() bool { return true }
	a.in = readerFunc(func(p []byte) (int, error) { now = other; return copy(p, "y\n"), nil })
	code := a.run([]string{"stop", "--force"})
	if code != 1 || !b.killed.Equal(seen.Started) || !strings.Contains(errOut.String(), "not the one") {
		t.Errorf("%d %v %q %q", code, b.killed, &out, &errOut)
	}
}

func TestStopHelpWarns(t *testing.T) {
	place(t)
	for lang, want := range map[string][]string{"en": {"without saving", "Try mcsctl stop first"}, "es": {"sin guardar", "Prueba antes mcsctl stop"}} {
		t.Setenv("LC_ALL", lang)
		_, out, _ := call("stop", "--help")
		out = strings.Join(strings.Fields(out), " ")
		for _, w := range want {
			if strings.Count(strings.ToLower(out), strings.ToLower(w)) < 2 { // in general, and in the option
				t.Errorf("%s: no %q in %s", lang, w, out)
			}
		}
	}
}

// There is nothing to ask about.
func TestStopForceWithoutMinecraft(t *testing.T) {
	b := &fakeBackend{status: func() api.Status { return up("stopped", 0) }}
	serve(t, place(t), b)
	for _, args := range [][]string{{"stop", "--force"}, {"stop", "--force", "--yes"}} {
		code, out, errOut := answering("y\n", args...)
		if code != 1 || b.calls != nil || out != "" || errOut != "Error: the server is not running\n" {
			t.Errorf("%v: %d %q %q %v", args, code, out, errOut, b.calls)
		}
	}
}

// A restart that waits for Minecraft to stop goes on.
func TestStopForceDuringRestart(t *testing.T) {
	b := &fakeBackend{}
	b.status = func() api.Status {
		if b.calls != nil {
			return up("starting", 0)
		}
		return up("stopping", 0)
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
