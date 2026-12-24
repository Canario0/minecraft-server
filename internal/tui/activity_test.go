// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"errors"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// doing puts an operation of somebody else in progress, for 72 seconds already.
func (s *service) doing(r *rig, op api.Operation) {
	op.Since = r.m.now().Add(-72 * time.Second)
	if op.ID == "" {
		op.ID = "x"
	}
	s.change(func() { s.st.Operation = &op })
}

// lastRow is the row just above the keys, and frameEnd the one where the box ends.
func (r *rig) lastRow() string {
	rows := strings.Split(r.text(), "\n")
	return strings.TrimSpace(rows[len(rows)-2])
}

func (r *rig) frameEnd() int { _, y := r.find("└"); return y }

func TestWhatGoesOnIsSaidOnEveryTab(t *testing.T) {
	t.Parallel()
	const half, all = 43 << 20, 100 << 20
	for _, tt := range []struct {
		op     api.Operation
		phase  supervisor.Phase
		en, es string
	}{
		{api.Operation{Name: "restore", Step: api.StepExtracting, Done: half, Total: all}, "stopped",
			"◐ Restoring · extracting 43 % · 1m 12s", "◐ Restaurando · extrayendo 43 % · 1m 12s"},
		{api.Operation{Name: "restore", Step: api.StepSyncing}, "stopped",
			"◐ Restoring · writing to the disk · 1m 12s", "◐ Restaurando · escribiendo en el disco · 1m 12s"},
		{api.Operation{Name: "restore", Step: api.StepChecking, Done: half, Total: all}, "running",
			"◐ Restoring · checking 43 % · 1m 12s", "◐ Restaurando · comprobando 43 % · 1m 12s"},
		{api.Operation{Name: "restore", Step: "one of tomorrow", Done: half, Total: all}, "running",
			"◐ Restoring · 1m 12s", "◐ Restaurando · 1m 12s"},
		{api.Operation{Name: "backup", Step: api.StepCopying, Done: half, Total: all}, "running",
			"◐ Backing up · copying 43 % · 1m 12s", "◐ Haciendo un backup · copiando 43 % · 1m 12s"},
		{api.Operation{Name: "update", Step: api.StepDownloading, Done: 25 << 20, Total: all}, "running",
			"◐ Updating · downloading 25 % · 1m 12s", "◐ Actualizando · descargando 25 % · 1m 12s"},
		{api.Operation{Name: "upgrade", Step: api.StepReplacing}, "stopped",
			"◐ Changing version · putting the new files in place · 1m 12s", "◐ Cambiando versión · colocando los ficheros nuevos · 1m 12s"},
		{api.Operation{Name: "upgrade", Step: api.StepStarting}, "starting",
			"◐ Changing version · starting Minecraft · 1m 12s", "◐ Cambiando versión · arrancando Minecraft · 1m 12s"},
		{api.Operation{Name: "mods", Step: api.StepReplacing}, "stopped",
			"◐ Changing mods · putting the new files in place · 1m 12s", "◐ Cambiando mods · colocando los ficheros nuevos · 1m 12s"},
		{api.Operation{Name: "players", Step: api.StepStopping}, "stopping",
			"◐ Changing players · saving the world · 1m 12s", "◐ Cambiando jugadores · guardando el mundo · 1m 12s"},
		{api.Operation{Name: "delete", Step: api.StepRemoving}, "stopped",
			"◐ Deleting the server · removing the files · 1m 12s", "◐ Borrando el servidor · quitando los ficheros · 1m 12s"},
		{api.Operation{Name: "start", Step: api.StepStarting}, "starting",
			"◐ Starting · 1m 12s · it can take a few minutes", "◐ Arrancando · 1m 12s · puede tardar unos minutos"},
		{api.Operation{Name: "stop", Step: api.StepStopping}, "stopping",
			"◐ Stopping · saving the world · 1m 12s", "◐ Parando · guardando el mundo · 1m 12s"},
		{api.Operation{Name: "restart", Step: api.StepStopping}, "stopping",
			"◐ Restarting · saving the world · 1m 12s", "◐ Reiniciando · guardando el mundo · 1m 12s"},
	} {
		for lang, want := range map[string]string{"en": tt.en, "es": tt.es} {
			s := newService()
			typical(s)
			r := newRig(t, s, lang, 80, 24)
			r.until("a status", r.m.online)
			for tab := summary; tab < screens; tab++ {
				r.act(func(m *model) tea.Cmd { return m.enter(tab) })
				s.change(func() { s.st.Operation, s.st.Phase, s.st.StopStep = nil, "running", "" })
				r.until("nothing goes on", func() bool { return !r.m.busy() && r.lastRow() == "" })
				before := r.frameEnd()
				s.change(func() { s.st.Phase, s.st.StopStep = string(tt.phase), string(supervisor.SavingWorld) })
				s.doing(r, tt.op)
				r.until(want, func() bool { return r.lastRow() == want })
				if end := r.frameEnd(); end != before {
					t.Errorf("%s, tab %d: the box ends at %d, not %d", want, tab, end, before)
				}
				if n := strings.Count(r.text(), "1m 12s"); n != 1 {
					t.Errorf("%s, tab %d: said %d times\n%s", want, tab, n, r.text())
				}
				r.fits(80, 24)
			}
			for _, size := range [][2]int{{60, 20}, {40, 15}} { // it may say less, but always for how long
				r.send(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
				for tab := summary; tab < screens; tab++ {
					r.act(func(m *model) tea.Cmd { return m.enter(tab) })
					if row := r.lastRow(); !strings.HasPrefix(row, "◐ ") || !strings.Contains(row, " · 1m 12s") {
						t.Errorf("%s, tab %d at %v: %q", want, tab, size, row)
					}
					r.fits(size[0], size[1])
				}
			}
		}
	}
}

// A stop typed in the game, or a start after a crash, has no operation.
func TestWhatGoesOnWithoutAnOperation(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.until("a status", r.m.online)
	since := r.m.now().Add(-5 * time.Second)
	s.change(func() { s.st.Phase, s.st.Since = "starting", since })
	r.until("the start", func() bool { return r.lastRow() == "◐ Starting · 5s · it can take a few minutes" })
	s.change(func() { s.st.Phase = "stopping" })
	r.until("the stop", func() bool { return r.lastRow() == "◐ Stopping · 5s" })
	s.change(func() { s.st.StopOverdue = true })
	r.until("the stop that does not end", func() bool { return r.lastRow() == "! Not closing · 5s" })
	// The operation began long before Minecraft did begin to stop.
	s.doing(r, api.Operation{Name: "update", Step: api.StepStopping})
	r.until("the operation", func() bool { return r.m.busy() })
	if row := r.lastRow(); row != "! Not closing · 5s" {
		t.Errorf("during an update: %q", row)
	}
	s.change(func() { s.st.Phase, s.st.StopOverdue, s.st.Operation = "running", false, nil })
	r.until("nothing", func() bool { return r.lastRow() == "" })
}

func TestWhatGoesOnSaysWhenItShouldEnd(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.until("a status", r.m.online)
	ends := r.m.now().Add(4 * time.Minute)
	s.doing(r, api.Operation{Name: "update", Step: api.StepDownloading, Done: 1, Total: 2, Ends: ends})
	want := "◐ Updating · downloading 50 % · 1m 12s · ends about " + ends.Local().Format("15:04")
	r.until(want, func() bool { return r.lastRow() == want })
}

// Where there is no room the row says less, but it is always one.
func TestWhatGoesOnInSmallWindows(t *testing.T) {
	t.Parallel()
	for w, want := range map[int]string{
		50: "◐ Restoring · extracting 43 % · 1m 12s",
		32: "◐ Extracting 43 % · 1m 12s",
		22: "◐ Extra… 43 % · 1m 12s",
	} {
		s := newService()
		r := newRig(t, s, "en", w, 16)
		r.until("a status", r.m.online)
		s.doing(r, api.Operation{Name: "restore", Step: api.StepExtracting, Done: 43, Total: 100})
		r.until(want, func() bool { return r.lastRow() == want })
		r.fits(w, 16)
	}
}

// A note goes above what goes on, which stays where it was.
func TestWhatGoesOnKeepsItsRow(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.until("a status", r.m.online)
	s.doing(r, api.Operation{Name: "backup"})
	r.act(func(m *model) tea.Cmd { m.fail(errors.New(strings.Repeat("a long failure ", 40))); return nil })
	r.until("both", func() bool { return r.lastRow() == "◐ Backing up · 1m 12s" && r.says("✗") })
	r.fits(80, 24)
}

func TestSpinnerWithoutColours(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.send(tea.ColorProfileMsg{Profile: colorprofile.ASCII})
	s.doing(r, api.Operation{Name: "backup"})
	r.until("the row", func() bool { return r.lastRow() == "◐ Backing up · 1m 12s" })
}

func TestSpinnerTurnsOnlyWhileSomethingGoesOn(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.m.t.beat = time.Millisecond
	r.until("a status", r.m.online)
	if r.m.beating || r.m.beat() != nil {
		t.Fatal("there is a timer with nothing in progress")
	}
	s.doing(r, api.Operation{Name: "backup", Step: api.StepCopying})
	seen := map[string]bool{}
	r.until("each of the turns", func() bool {
		rows := strings.Split(ansi.Strip(r.m.View().Content), "\n")
		if mark, _, ok := strings.Cut(strings.TrimSpace(rows[len(rows)-2]), " Backing up"); ok {
			seen[mark] = true
		}
		return len(seen) == 4
	})
	for _, mark := range []string{"◐", "◓", "◑", "◒"} {
		if !seen[mark] {
			t.Errorf("never %s: %v", mark, seen)
		}
	}
	r.until("the timer", func() bool { return r.m.beating })
	if r.m.beat() != nil {
		t.Error("a second timer")
	}
	still := func(why string) {
		t.Helper()
		r.until("no timer: "+why, func() bool { return !r.m.beating })
		turn := r.m.turn
		r.polled()
		r.polled()
		if r.m.turn != turn {
			t.Errorf("it turns: %s", why)
		}
	}
	s.change(func() { s.err = errors.New("no service") })
	still("the service does not answer")
	r.until("offline", func() bool { return !r.m.online() })
	if r.lastRow() != "" {
		t.Errorf("without the service it says %q", r.lastRow())
	}
	s.change(func() { s.err = nil })
	r.until("it turns again", func() bool { return r.m.beating })
	s.change(func() { s.st.Operation = nil })
	still("it has ended")
}

// The pop-up of what was asked for from here has the same rows in every step.
func TestRunShowsHowFarItIs(t *testing.T) {
	t.Parallel()
	for lang, words := range map[string]struct{ extracting, of, syncing, checking string }{
		"en": {"◐ Extracting", "1m 12s · 43 MB of 100 MB", "◐ Writing to the disk", "◐ Checking"},
		"es": {"◐ Extrayendo", "1m 12s · 43 MB de 100 MB", "◐ Escribiendo en el disco", "◐ Comprobando"},
	} {
		s := newService()
		r := newRig(t, s, lang, 80, 24)
		r.until("a status", r.m.online)
		run := &opRun{kind: "restore", id: "r-1"}
		r.act(func(m *model) tea.Cmd { m.run = run; return m.open(run) })
		size := func() int { _, top := r.find("╭"); return top }
		s.doing(r, api.Operation{ID: "r-1", Name: "restore", Step: api.StepExtracting, Done: 43 << 20, Total: 100 << 20})
		r.shows(words.extracting, "█░", "43 %", words.of)
		top := size()
		s.doing(r, api.Operation{ID: "r-1", Name: "restore", Step: api.StepSyncing})
		r.shows(words.syncing)
		if strings.Contains(r.text(), "%") || size() != top {
			t.Errorf("%s: writing to the disk, from row %d, not %d\n%s", lang, size(), top, r.text())
		}
		s.doing(r, api.Operation{ID: "r-1", Name: "restore", Step: api.StepChecking, Done: 100, Total: 100})
		r.shows(words.checking, "100 %")
	}
}

func TestRunShowsADownload(t *testing.T) {
	t.Parallel()
	s := newService()
	r := newRig(t, s, "en", 80, 24)
	r.until("a status", r.m.online)
	run := &opRun{kind: "update", id: "u-1"}
	r.act(func(m *model) tea.Cmd { m.run = run; return m.open(run) })
	top := func() int { _, y := r.find("╭"); return y }
	op := api.Operation{ID: "u-1", Name: "update", Step: api.StepDownloading, Done: 45 << 20, Total: 120 << 20}
	s.doing(r, op)
	r.shows("◐ Downloading", "37 %", "1m 12s · 45 MB of 120 MB")
	before := top()
	op.Ends = r.m.now().Add(4 * time.Minute)
	s.doing(r, op)
	r.shows("Ends about " + op.Ends.Local().Format("15:04"))
	if top() != before {
		t.Errorf("the pop-up moves from row %d to %d", before, top())
	}
}

// The answer comes before the status that no longer has the operation: its note takes the
// place of the row at once.
func TestTheBoxStaysWhenWhatGoesOnEnds(t *testing.T) {
	t.Parallel()
	for name, note := range map[string]string{"backup": "✓ Done.", "start": "✓ Minecraft is running"} {
		s := newService()
		typical(s)
		if name == "start" {
			s.st.Phase = "stopped"
		}
		s.waits[name] = make(chan struct{})
		r := newRig(t, s, "en", 80, 24)
		r.until("a status", r.m.online)
		before := r.frameEnd()
		if name == "start" {
			r.ask("start")
			s.change(func() { s.st.Phase = "starting" })
			s.doing(r, api.Operation{Name: "start", Step: api.StepStarting})
		} else {
			r.act(func(m *model) tea.Cmd { return m.backups.backUp(m, "") })
			s.doing(r, api.Operation{ID: r.m.run.id, Name: "backup", Step: api.StepChecking})
			r.act(func(m *model) tea.Cmd { m.close(); return nil })
		}
		r.until("it goes on", func() bool { return strings.Contains(r.lastRow(), "1m 12s") })
		close(s.waits[name]) // the status still has it
		r.until("the note", func() bool {
			if end := r.frameEnd(); end != before {
				t.Fatalf("%s: the box ends at %d, not %d\n%s", name, end, before, r.text())
			}
			return r.says(note)
		})
		if row := r.lastRow(); row != note {
			t.Errorf("%s: the row says %q", name, row)
		}
	}
}
