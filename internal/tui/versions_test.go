// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"errors"
	"regexp"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"

	"github.com/Canario0/minecraft-server/internal/api"
)

// atVersions is a rig on the version step, with n versions of each loader.
func atVersions(t *testing.T, n int, lang string, w, h int) (*rig, *service) {
	t.Helper()
	s := newSetupService()
	withVersions(s, n)
	r := newRig(t, s, lang, w, h)
	r.until("step 1", func() bool { return r.m.ob != nil && r.m.ob.base != nil })
	r.keys("enter")
	r.until("the versions", func() bool { return r.m.ob.step == 1 && r.m.ob.list() != nil })
	return r, s
}

// shownVersions are the rows of the list that are seen, as 1.<series>.<n>.
var aVersion = regexp.MustCompile(`\b1\.\d+(\.\d+|-rc-1)\b`)

func shownVersions(r *rig) (all []string) {
	for _, row := range strings.Split(r.plain(), "\n") {
		if strings.Contains(row, "│") && (strings.Contains(row, "○") || strings.Contains(row, "●")) {
			all = append(all, aVersion.FindString(row))
		}
	}
	return all
}

// The step shows one list: the newest versions, the newest stable one chosen and with
// the focus, under the name of its series. There is nothing to write, nor "Other…".
func TestVersionList(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		r, s := atVersions(t, 5000, lang, 80, 24)
		shown := shownVersions(r)
		if len(shown) != 5 || shown[0] != "1.999.4" || shown[4] != "1.999.0" { // and the name of the next series
			t.Errorf("%s: %q\n%s", lang, shown, r.text())
		}
		if f := r.m.ob.focused(r.m); f.kind != fieldList || f.option != 0 || r.m.ob.version() != "1.999.4" {
			t.Errorf("%s: on %+v, %q chosen", lang, f, r.m.ob.version())
		}
		r.shows("1.999", "1.998", map[string]string{"en": "Include test versions", "es": "Incluir versiones de prueba"}[lang])
		for _, gone := range []string{"Other", "Otra", "Write a version", "Escribe una versión", "›"} {
			if r.says(gone) {
				t.Errorf("%s: %q\n%s", lang, gone, r.text())
			}
		}
		if n := s.called("versions fabric false"); n != 0 {
			t.Errorf("%s: all of them asked for %d times before they were needed", lang, n)
		}
	}
}

// Going down goes on into the older ones, which are asked for once, as the end of what
// is known comes near. Moving never chooses: Enter does, and goes on.
func TestVersionListGoesOn(t *testing.T) {
	t.Parallel()
	r, s := atVersions(t, 5000, "en", 80, 24)
	r.keys("down")
	for range 7 {
		r.keys("down")
	}
	r.until("all of them", func() bool { return s.called("versions fabric false") == 1 })
	r.until("the older ones", func() bool { return r.m.ob.list().all != nil })
	for range 30 {
		r.keys("down")
	}
	if got := r.m.ob.focused(r.m); got.option != 38 {
		t.Errorf("on %+v", got)
	}
	if shown := shownVersions(r); len(shown) > 6 || !strings.Contains(strings.Join(shown, " "), "1.992.1") {
		t.Errorf("%q\n%s", shown, r.text())
	}
	r.shows("1.992") // the series of the focus
	if r.m.ob.version() != "1.999.4" {
		t.Errorf("moving chose %q", r.m.ob.version())
	}
	if n := s.called("versions fabric false"); n != 1 {
		t.Errorf("asked %d times", n)
	}
	r.keys("enter")
	r.until("the plan", func() bool { return r.m.ob.step == 2 })
	if got := r.m.ob.version(); got != "1.992.1" {
		t.Errorf("went on with %q", got)
	}
}

// PgUp and PgDn move a page, Home and End to the first and the last: End waits for
// the older ones, if they are not there yet.
func TestVersionListKeys(t *testing.T) {
	t.Parallel()
	for _, size := range [][2]int{{80, 24}, {40, 10}} {
		r, s := atVersions(t, 5000, "en", size[0], size[1])
		r.keys("pgdown")
		page := r.m.ob.focused(r.m).option
		if page < 2 || page > 6 {
			t.Errorf("%v: a page is %d", size, page)
		}
		r.keys("pgup")
		if got := r.m.ob.focused(r.m).option; got != 0 {
			t.Errorf("%v: back on %d", size, got)
		}
		r.keys("end")
		r.until("the last", func() bool { return r.m.ob.focused(r.m).option == 4999 })
		r.shows("1.0.0")
		if n := s.called("versions fabric false"); n != 1 {
			t.Errorf("%v: asked %d times", size, n)
		}
		r.keys("down") // from the last version, the box below
		if f := r.m.ob.focused(r.m); f.kind != fieldTests {
			t.Errorf("%v: on %+v", size, f)
		}
		r.keys("up")
		if f := r.m.ob.focused(r.m); f.kind != fieldList || f.option != 4999 {
			t.Errorf("%v: back on %+v", size, f)
		}
		r.keys("home")
		if f := r.m.ob.focused(r.m); f.option != 0 {
			t.Errorf("%v: Home goes to %+v", size, f)
		}
		r.shows("1.999.4")
		r.fits(size[0], size[1])
	}
}

// While the older ones are asked for, a row says so; if they cannot be had, a row says
// why, and Enter on it asks again.
func TestVersionListLoadsAndFails(t *testing.T) {
	t.Parallel()
	r, s := atVersions(t, 50, "en", 80, 24)
	hold := make(chan struct{})
	fail := true
	s.change(func() {
		s.versions = func(string, bool) (api.SetupVersions, error) {
			select {
			case <-hold:
			case <-t.Context().Done():
			}
			s.mu.Lock()
			defer s.mu.Unlock()
			if fail {
				return api.SetupVersions{}, errors.New("the network is down")
			}
			return api.SetupVersions{Loader: "fabric", Versions: manyVersions(50, false)}, nil
		}
	})
	for range 9 {
		r.keys("down")
	}
	r.shows("Loading older versions…")
	close(hold)
	r.shows("✗ The network is down", "Try again")
	r.keys("down") // to the row that asks again
	s.change(func() { fail = false })
	r.keys("enter")
	r.until("asked again", func() bool { return s.called("versions fabric false") == 2 })
	r.until("the older ones", func() bool { return r.m.ob.list().all != nil })
	r.hides("The network is down")
	for range 3 {
		r.keys("down")
	}
	r.shows("1.7.2")
	if r.m.ob.version() != "1.9.4" {
		t.Errorf("asking again chose %q", r.m.ob.version())
	}
}

// With the test versions the same list has them too, marked; the version that was
// chosen stays chosen.
func TestVersionListWithTests(t *testing.T) {
	t.Parallel()
	r, _ := atVersions(t, 5000, "es", 80, 24)
	r.keys("down", "enter") // 1.999.3
	r.until("step 3", func() bool { return r.m.ob.step == 2 })
	r.keys("esc")
	r.until("step 2", func() bool { return r.m.ob.step == 1 })
	r.keys("end")
	r.until("the oldest", func() bool { return r.m.ob.focused(r.m).option == 4999 })
	r.keys("down") // the box, after all of them
	if f := r.m.ob.focused(r.m); f.kind != fieldTests {
		t.Fatalf("on %+v", f)
	}
	r.keys("space")
	r.until("the test versions", func() bool { return r.m.ob.list() != nil })
	r.keys("home")
	r.shows("1.1000-rc-1", "de prueba")
	if r.m.ob.version() != "1.999.3" {
		t.Errorf("%q is chosen", r.m.ob.version())
	}
}

// The list draws only the rows that are seen: with a thousand times as many versions it
// takes the same work.
func TestVersionListIsWindowed(t *testing.T) {
	work := func(n int) float64 {
		r, _ := atVersions(t, n, "en", 80, 24)
		r.keys("end")
		r.until("all of them", func() bool { return r.m.ob.list().all != nil && r.m.ob.focused(r.m).option == n-1 })
		r.keys("up", "up")
		return testing.AllocsPerRun(20, func() { r.m.page() })
	}
	few, many := work(50), work(50000)
	if many > few*1.1+5 {
		t.Errorf("%v allocations with 50, %v with 50000", few, many)
	}
}

// The list fits, and is used, at 40x10 in both languages, with and without colour.
func TestVersionListSmall(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		r, _ := atVersions(t, 5000, lang, 40, 10)
		r.fits(40, 10)
		if shown := shownVersions(r); len(shown) < 2 {
			t.Errorf("%s: %q\n%s", lang, shown, r.plain())
		}
		r.keys("down", "down", "down")
		r.fits(40, 10)
		if shown := shownVersions(r); !strings.Contains(strings.Join(shown, " "), "1.999.1") {
			t.Errorf("%s: %q\n%s", lang, shown, r.plain())
		}
		r.send(tea.WindowSizeMsg{Width: 80, Height: 24})
		r.fits(80, 24)
	}
}

// An old version that was chosen stays chosen when the test versions are shown too,
// though it is not among the newest that come first: the rest is asked for, and nothing
// else is chosen meanwhile.
func TestVersionListTestsKeepTheOldChoice(t *testing.T) {
	t.Parallel()
	r, s := atVersions(t, 50, "en", 80, 24)
	r.keys("down", "down", "down", "down", "down", "down", "down", "down")
	r.until("all of them", func() bool { return r.m.ob.list().all != nil })
	for range 13 {
		r.keys("down")
	}
	r.keys("enter")
	r.until("step 3", func() bool { return r.m.ob.step == 2 })
	r.keys("esc")
	r.until("step 2", func() bool { return r.m.ob.step == 1 })
	if v := r.m.ob.version(); v != "1.5.3" {
		t.Fatalf("%q is chosen", v)
	}
	r.keys("end")
	r.until("the oldest", func() bool { return r.m.ob.focused(r.m).option == 49 })
	r.keys("down", "space") // the box
	if v := r.m.ob.version(); v != "1.5.3" {
		t.Errorf("%q is chosen while the list is asked for", v)
	}
	r.until("all of them", func() bool { l := r.m.ob.list(); return l != nil && l.all != nil })
	if v, c := r.m.ob.version(), r.m.ob.entry(r.m.ob.choice).version; v != "1.5.3" || c != "1.5.3" {
		t.Errorf("%q is chosen, %q is marked", v, c)
	}
	if n := s.called("versions fabric true"); n != 1 {
		t.Errorf("all of them asked for %d times", n)
	}
	r.keys("up") // the list, where the choice is
	r.shows("● 1.5.3")
	r.hides("is chosen")
}

// A test version that was chosen is not in the list without them: the newest that is
// not a test is chosen instead, and the step says so.
func TestVersionListTestGivesWay(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"en", "es"} {
		r, _ := atVersions(t, 50, lang, 80, 24)
		r.keys("end")
		r.until("the oldest", func() bool { return r.m.ob.focused(r.m).option == 49 })
		r.keys("down", "space") // with the test versions
		r.until("the test versions", func() bool { l := r.m.ob.list(); return l != nil && r.m.ob.tests && len(l.versions()) > 0 })
		r.keys("home", "space") // 1.10-rc-1
		if v := r.m.ob.version(); v != "1.10-rc-1" {
			t.Fatalf("%s: %q is chosen", lang, v)
		}
		r.keys("end")
		r.until("the oldest", func() bool {
			return r.m.ob.list().all != nil && r.m.ob.focused(r.m).option == r.m.ob.count()-1
		})
		r.keys("down", "space") // without them
		r.until("the list", func() bool { return r.m.ob.list() != nil && !r.m.ob.tests && r.m.ob.version() == "1.9.4" })
		r.shows(map[string]string{
			"en": "1.10-rc-1 is a test version; 1.9.4 is chosen.",
			"es": "1.10-rc-1 es una versión de prueba; queda elegida 1.9.4.",
		}[lang])
		r.fits(80, 24)
	}
}
