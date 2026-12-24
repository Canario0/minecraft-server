// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"bytes"
	"io"
	"os/exec"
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
	if code != 0 || b.players || !slices.Equal(b.calls, []string{"kill"}) || errOut != "" || out != "Forcing Minecraft to stop\nMinecraft has been ended without saving the world\n" || !b.killed.Equal(alive.Started) {
		t.Errorf("--yes: %d %q %q %v", code, out, errOut, b.calls)
	}
}

// What it says before is what it asks for, and what it says after is what happened.
func TestStopForceSaysWhatHappened(t *testing.T) {
	for lang, tt := range map[string]struct{ before, forced, saved, unseen, crashed string }{
		"en": {"Forcing Minecraft to stop\n", "Minecraft has been ended without saving the world\n", "Minecraft has stopped without being forced\n",
			"It is not known whether Minecraft has been forced to end or had ended by itself, so it may not have saved the world. To see how it is: mcsctl status\n",
			"Minecraft had crashed before being forced, so it may not have saved the last part. It stays stopped\n"},
		"es": {"Forzando la parada de Minecraft\n", "Minecraft se ha cerrado sin guardar el mundo\n", "Minecraft se ha parado sin tener que forzarlo\n",
			"No se sabe si Minecraft se ha cerrado a la fuerza o ya había terminado solo, así que puede que no haya guardado el mundo. Para ver cómo está: mcsctl status\n",
			"Minecraft se había caído antes de forzarlo, así que puede que no guardara lo último. Se queda parado\n"},
	} {
		for _, outcome := range []string{api.Forced, api.Ended, api.Unseen, api.Crashed} {
			var out syncBuffer
			b := &fakeBackend{outcome: outcome}
			ended, stopping := false, up("stopping", 0)
			b.status = func() api.Status {
				if ended && outcome != api.Unseen { // it does not wait for that one
					return up("stopped", 0)
				}
				return stopping
			}
			b.kill = func(api.KillOptions) error { // it can take as long as a stop
				if got := out.String(); got != tt.before {
					t.Errorf("%s: while it waits it says %q", lang, got)
				}
				ended = true
				return nil
			}
			p := place(t)
			serve(t, p, b)
			t.Setenv("LC_ALL", lang)
			code := newApp("9.9", &out, io.Discard).run([]string{"stop", "--force", "--yes"})
			want, wantCode := tt.before+tt.forced, 0
			switch {
			case outcome == api.Ended:
				want = tt.before + tt.saved
			case outcome == api.Unseen:
				want, wantCode = tt.before+tt.unseen, 1
			case outcome == api.Crashed:
				want = tt.before + tt.crashed
			}
			if got := out.String(); code != wantCode || got != want {
				t.Errorf("%s, %q: %d %q, want %q", lang, outcome, code, got, want)
			}
		}
	}
}

// The answer was for one Minecraft. If another has been launched when the request gets
// there, it says so and asks again, and only a new yes ends it.
func TestStopForceAsksAgainWhenTheRequestIsLate(t *testing.T) {
	old, fresh := up("running", time.Hour), up("running", time.Minute)
	for name, tt := range map[string]struct {
		answers []string
		code    int
		forcing int
	}{
		"yes":    {[]string{"y\n", "y\n"}, 0, 2},
		"no":     {[]string{"y\n", "n\n"}, 1, 1},
		"nobody": {[]string{"y\n", ""}, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			now, over := old, false
			var killed []time.Time
			b := &fakeBackend{}
			b.status = func() api.Status {
				if over {
					return up("stopped", 0)
				}
				return now
			}
			b.kill = func(o api.KillOptions) error {
				killed = append(killed, o.Started)
				if !o.Started.Equal(fresh.Started) {
					now = fresh // it has been launched just before
					return api.Fail(409, "daemon.other_run")
				}
				over = true
				return nil
			}
			serve(t, place(t), b)
			var out, errOut bytes.Buffer
			a := newApp("9.9", &out, &errOut)
			a.terminal = func() bool { return true }
			asked := 0
			a.in = readerFunc(func(p []byte) (int, error) {
				if asked == len(tt.answers) {
					t.Error("another question")
					return 0, io.EOF
				}
				answer := tt.answers[asked]
				asked++
				if answer == "" {
					return 0, io.EOF
				}
				return copy(p, answer), nil
			})
			code := a.run([]string{"stop", "--force"})
			text := out.String()
			again := strings.Index(text, "Minecraft has started again meanwhile")
			if code != tt.code || asked != len(tt.answers) || again < 0 || strings.Count(text, "[y/N]") != 2 {
				t.Errorf("%d, %d answers: %q %q", code, asked, text, &errOut)
			}
			if len(killed) != tt.forcing || !killed[0].Equal(old.Started) || over != (tt.code == 0) {
				t.Errorf("killed %v, over %v", killed, over)
			}
			// Once for each Minecraft that the person agreed to end.
			if n := strings.Count(text, "Forcing"); n != tt.forcing || strings.Index(text, "Forcing") > again {
				t.Errorf("it says that it forces %d times: %q", n, text)
			}
		})
	}
}

// An answer is to a question that has been read. What the terminal had before it is not.
func TestStopForceIgnoresWhatWasTypedBefore(t *testing.T) {
	now := up("running", time.Hour)
	b := &fakeBackend{status: func() api.Status { return now }}
	p := place(t)
	var s *screen
	kills := 0
	b.kill = func(api.KillOptions) error {
		kills++
		now = up("running", time.Minute)
		if io.WriteString(s.keys, "y\ny\n"); !s.typed(len("y\ny\n")) {
			t.Error("the terminal does not take what was typed")
		}
		return api.Fail(409, "daemon.other_run")
	}
	serve(t, p, b)
	s = show(t, exec.Command(mcsctl, "stop", "--force"))
	s.shows("[y/N]")
	io.WriteString(s.keys, "y\n")
	s.shows("Minecraft has started again meanwhile")
	for end := time.Now().Add(patience); strings.Count(s.out.String(), "[y/N]") < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("it does not ask again: %q", s.out.String())
		}
	}
	select {
	case <-s.done:
		t.Fatalf("it has been answered: %d kills, %q", kills, s.out.String())
	case <-time.After(300 * time.Millisecond):
	}
	io.WriteString(s.keys, "n\n")
	<-s.done
	if kills != 1 {
		t.Errorf("%d kills: %q", kills, s.out.String())
	}
}

// Java is alive in all of them.
func TestStopForceInEveryPhase(t *testing.T) {
	for _, phase := range []string{"starting", "running", "stopping"} {
		for _, args := range [][]string{{"stop", "--force"}, {"stop", "--force", "--yes"}} {
			b, alive := &fakeBackend{}, up(phase, 0)
			b.status = func() api.Status {
				if b.calls != nil {
					return up("stopped", 0)
				}
				return alive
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

// An answer is only about the Minecraft that there was when it was asked. If it is another
// one, it has to be asked again, and only a new yes ends it.
func TestStopForceAsksAgain(t *testing.T) {
	old, fresh := up("running", time.Hour), up("running", time.Minute)
	old.Players, fresh.Players = &api.Players{Online: 1, Max: 20}, &api.Players{Online: 3, Max: 20}
	waiting := up("starting", 0) // it has crashed, and there is no Java
	waiting.Started = time.Time{}
	const started, ended = "Minecraft has started again meanwhile", "Minecraft has ended meanwhile, and it is going to start again"
	for name, tt := range map[string]struct {
		seen, then api.Status
		answers    []string
		code       int
		says, errs string
		ends       bool // what there is then
	}{
		"yes":                  {waiting, fresh, []string{"y\n", "y\n"}, 0, started, "", true},
		"yes to one that runs": {old, fresh, []string{"y\n", "y\n"}, 0, started, "", true},
		"no":                   {waiting, fresh, []string{"y\n", "n\n"}, 1, started, "left as it was", false},
		"nobody answers":       {old, fresh, []string{"y\n", ""}, 1, started, "left as it was", false},
		"it waits to start":    {old, waiting, []string{"y\n", "y\n"}, 0, ended, "", true},
		"it has stopped":       {old, up("stopped", 0), []string{"y\n"}, 1, "", "the server is not running", false},
	} {
		t.Run(name, func(t *testing.T) {
			now, over := tt.seen, false
			b := &fakeBackend{}
			b.status = func() api.Status {
				if over {
					return up("stopped", 0)
				}
				return now
			}
			b.kill = func(o api.KillOptions) error {
				if !o.Started.Equal(now.Started) {
					return api.Fail(409, "daemon.other_run")
				}
				over = true
				return nil
			}
			serve(t, place(t), b)
			var out, errOut bytes.Buffer
			a := newApp("9.9", &out, &errOut)
			a.terminal = func() bool { return true }
			asked := 0
			a.in = readerFunc(func(p []byte) (int, error) {
				if asked == len(tt.answers) {
					t.Error("another question")
					return 0, io.EOF
				}
				answer := tt.answers[asked]
				if asked++; asked == 1 {
					now = tt.then // a minute later
				}
				if answer == "" {
					return 0, io.EOF
				}
				return copy(p, answer), nil
			})
			code := a.run([]string{"stop", "--force"})
			if code != tt.code || over != tt.ends || asked != len(tt.answers) || !strings.Contains(errOut.String(), tt.errs) || tt.errs == "" && errOut.Len() > 0 {
				t.Errorf("%d, ended %v, %d questions, %q %q", code, over, asked, &out, &errOut)
			}
			// Nothing is forced before the second answer, and it is said once, when it is.
			if n := strings.Count(out.String(), "Forcing"); n != map[bool]int{false: 0, true: 1}[tt.ends] || tt.says != "" && strings.Index(out.String(), "Forcing") >= 0 && strings.Index(out.String(), "Forcing") < strings.Index(out.String(), tt.says) {
				t.Errorf("it says that it forces %d times: %q", n, &out)
			}
			_, again, _ := strings.Cut(out.String(), "[y/N]")
			if !strings.Contains(again, tt.says) || tt.says != "" && !strings.Contains(again, "[y/N]") || strings.Contains(again, "3 players are connected") != (tt.says == started) {
				t.Errorf("after the first answer it says %q", again)
			}
		})
	}
}

// Without a terminal there is nobody to ask, before nor after.
func TestStopForceLosesItsTerminal(t *testing.T) {
	old, fresh := up("running", time.Hour), up("running", time.Minute)
	now := old
	b := &fakeBackend{status: func() api.Status { return now }}
	kills := 0
	b.kill = func(o api.KillOptions) error {
		if kills++; !o.Started.Equal(now.Started) {
			return api.Fail(409, "daemon.other_run")
		}
		t.Error("it has ended the other one")
		return api.Fail(500, "api.internal")
	}
	serve(t, place(t), b)
	if code, _, errOut := answering("", "stop", "--force"); code != 1 || kills != 0 || !strings.Contains(errOut, "left as it was") {
		t.Errorf("no answer: %d %q", code, errOut)
	}
	var out, errOut bytes.Buffer
	a := newApp("9.9", &out, &errOut)
	a.terminal = func() bool { return now.Started.Equal(old.Started) }
	a.in = readerFunc(func(p []byte) (int, error) { now = fresh; return copy(p, "y\n"), nil })
	if code := a.run([]string{"stop", "--force"}); code != 1 || kills != 0 || !strings.Contains(errOut.String(), "--yes") {
		t.Errorf("%d, %d requests, %q %q", code, kills, &out, &errOut)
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
func TestStopForceThatFails(t *testing.T) {
	b := &fakeBackend{status: func() api.Status { return up("running", 0) }, err: api.Fail(500, "daemon.internal")}
	serve(t, place(t), b)
	code, out, errOut := call("stop", "--force", "--yes")
	if code != 1 || !slices.Equal(b.calls, []string{"kill"}) || errOut == "" || strings.Contains(out, "has been ended") {
		t.Errorf("%d %q %q %v", code, out, errOut, b.calls)
	}
}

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

// With Minecraft stopped, only the service knows whether an operation is going to start it.
func TestStopForceDuringAnOperation(t *testing.T) {
	p := place(t)
	during := up("stopped", 0)
	during.Operation = &api.Operation{ID: "1", Name: "update", Step: "replacing"}
	b := &fakeBackend{outcome: api.Ended, status: func() api.Status { return during }}
	serve(t, p, b)
	code, out, errOut := call("stop", "--force", "--yes")
	if code != 0 || !slices.Equal(b.calls, []string{"kill"}) || errOut != "" || out != "Forcing Minecraft to stop\nMinecraft has stopped without being forced\n" {
		t.Errorf("%d %q %q %v", code, out, errOut, b.calls)
	}
	b.calls, during.Operation = nil, nil
	if code, _, errOut := call("stop", "--force", "--yes"); code != 1 || b.calls != nil || !strings.Contains(errOut, "not running") {
		t.Errorf("without an operation: %d %q %v", code, errOut, b.calls)
	}
}

// A setup during which somebody forced a stop leaves a server that does not run.
func TestSetupThatStaysStopped(t *testing.T) {
	b := &fakeBackend{steps: []api.Progress{{Step: msg("loader.step.game")}, {Warning: msg("daemon.stays_forced")}}}
	serve(t, place(t), b)
	code, out, errOut := call("setup", "--accept-eula")
	if code != 0 || strings.Contains(out, "is ready") || !strings.Contains(out, "The server is installed\n") || !strings.Contains(errOut, "stays stopped") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
}
