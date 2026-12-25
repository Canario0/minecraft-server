// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/state"
)

// sodium is a mod that is not installed, with a stable version and a newer beta.
func sodium() api.ModCard {
	return api.ModCard{ModHit: api.ModHit{Project: "AANobbMI", Slug: "sodium", Title: "Sodium", Author: "jellysquid3", Downloads: 12_345_678,
		Description: "A modern rendering engine"}, Versions: []api.ModVersion{
		{ID: "s4", Number: "0.7.0-beta.1", Beta: true, Needs: []string{"Fabric API", "Indium"}},
		{ID: "s3", Number: "0.6.13", Needs: []string{"Fabric API"}},
	}}
}

// lithium is the card of the Lithium of someMods, with a newer version.
func lithium() api.ModCard {
	return api.ModCard{ModHit: api.ModHit{Project: "gvQqBUqZ", Title: "Lithium", Author: "CaffeineMC"}, File: "lithium-0.21.2.jar",
		Versions: []api.ModVersion{{ID: "l3", Number: "0.21.3"}, {ID: "l2", Number: "0.21.2", Installed: true}}}
}

// searchService has the mods of modsService, and finds total hits, 20 a page, whose
// titles come from title.
func searchService(total int, title func(i int) string) *service {
	s := modsService()
	f := s.catalogOf()
	f.search = func(q api.ModQuery) api.ModResults {
		r := api.ModResults{Total: total, Offset: q.Offset}
		for i := q.Offset; i < min(total, q.Offset+20); i++ {
			r.Hits = append(r.Hits, api.ModHit{Project: fmt.Sprintf("p%02d", i), Title: title(i), Author: "author", Downloads: int64(1000 * i),
				Description: "what it does"})
		}
		if q.Offset == 0 && total > 0 {
			r.Hits[0] = sodium().ModHit
		}
		return r
	}
	f.cards[sodium().Project] = sodium()
	return s
}

func titled(i int) string { return fmt.Sprintf("Mod %02d", i) }

func (r *rig) search() *modSearch {
	r.t.Helper()
	d, ok := r.m.popup.dialog.(*modSearch)
	if !ok {
		r.t.Fatalf("no search\n%s", r.text())
	}
	return d
}

// openSearch presses «Add…» in the tab of the mods.
func (r *rig) openSearch() {
	r.t.Helper()
	add := r.m.p.T("tui.marks.add")
	for r.m.mods.button == 0 || r.m.mods.buttons(r.m)[r.m.mods.button-1].label != add {
		r.keys("tab")
	}
	r.pass(time.Second)
	r.keys("enter")
	r.until("the search", func() bool {
		_, ok := r.m.popup.dialog.(*modSearch)
		return r.m.popup != nil && ok
	})
}

// searchFor writes text in the search and presses Enter, and waits for the answer.
func (r *rig) searchFor(text string) {
	r.t.Helper()
	r.types(text)
	r.pass(time.Second)
	r.keys("enter")
	r.until("the answer", func() bool { return !r.search().asking })
}

// openCard goes to the hit with the focus, or the first, and opens its card.
func (r *rig) openCard() *modCard {
	r.t.Helper()
	if r.m.popup.focus != onList {
		r.keys("down")
	}
	r.pass(time.Second)
	r.keys("enter")
	var d *modCard
	r.until("the card", func() bool {
		d, _ = r.m.popup.dialog.(*modCard)
		return d != nil && !d.asking
	})
	r.pass(time.Second)
	return d
}

// Writing asks nothing: only Enter searches.
func TestSearchOnEnterOnly(t *testing.T) {
	t.Parallel()
	s := searchService(3, titled)
	r := inMods(t, s, "en", 80, 24)
	r.openSearch()
	r.done(func() { r.types("sod") })
	if got := s.searches(); len(got) != 0 {
		t.Fatalf("writing searches: %+v", got)
	}
	r.pass(time.Second)
	r.keys("enter")
	r.shows("Sodium", "jellysquid3", "12M", "Mod 02", "A modern rendering engine")
	if got := s.searches(); len(got) != 1 || got[0].Text != "sod" || got[0].Offset != 0 {
		t.Errorf("searches %+v", got)
	}
	r.shows("mcsctl mods add ./file.jar")
}

// PgDn asks for the next page, as long as there is one.
func TestSearchPages(t *testing.T) {
	t.Parallel()
	s := searchService(45, titled)
	r := inMods(t, s, "es", 80, 24)
	r.openSearch()
	r.searchFor("mod")
	r.shows("1–20 de 45")
	for _, offset := range []int{20, 40} {
		r.keys("pgdown")
		r.until("the next page", func() bool { return r.search().found.Offset == offset && !r.search().asking })
	}
	r.shows("Mod 44", "41–45 de 45")
	r.done(func() { r.keys("pgdown") })
	var offsets []int
	for _, q := range s.searches() {
		offsets = append(offsets, q.Offset)
	}
	if !slices.Equal(offsets, []int{0, 20, 40}) {
		t.Errorf("searches at %v", offsets)
	}
	r.keys("pgup")
	r.until("the page before", func() bool { return r.search().found.Offset == 20 && !r.search().asking })
}

// The card shows the stable versions; b shows the betas too, with nothing asked again.
func TestCardBetaSelector(t *testing.T) {
	t.Parallel()
	s := searchService(3, titled)
	r := inMods(t, s, "es", 80, 24)
	r.openSearch()
	r.searchFor("sodium")
	r.openCard()
	r.shows("Sodium", "jellysquid3", "0.6.13", "Estables", "También beta")
	if r.says("0.7.0-beta.1") {
		t.Errorf("a beta with the selector off\n%s", r.text())
	}
	r.done(func() { r.keys("b") })
	r.shows("0.7.0-beta.1", "0.6.13", "con Fabric API, Indium")
	r.done(func() { r.keys("b") })
	r.hides("0.7.0-beta.1")
	if n := s.called("mods card"); n != 1 {
		t.Errorf("the card is asked for %d times", n)
	}
}

// Add marks the newest stable version, by its id, with what it brings in the row of changes;
// marking it again takes the place of the first mark.
func TestCardAddMarks(t *testing.T) {
	t.Parallel()
	for lang, row := range map[string]string{"es": "+ Sodium (con Fabric API)", "en": "+ Sodium (with Fabric API)"} {
		s := searchService(3, titled)
		r := inMods(t, s, lang, 80, 24)
		r.openSearch()
		r.searchFor("sodium")
		r.openCard()
		r.press(r.m.p.T("tui.mods.card_add"))
		want := []state.ModChange{{Action: "add", Project: "AANobbMI", Version: "s3", Name: "Sodium"}}
		if !slices.Equal(r.m.mods.changes, want) {
			t.Fatalf("%s: changes %+v", lang, r.m.mods.changes)
		}
		r.shows(row)
		r.search() // back in the search, to add more
		r.openCard()
		r.keys("b", "up") // the focus stays on the version that had it
		r.press(r.m.p.T("tui.mods.card_add"))
		want[0].Version = "s4"
		if !slices.Equal(r.m.mods.changes, want) {
			t.Errorf("%s: marked again %+v", lang, r.m.mods.changes)
		}
		r.keys("esc")
		r.until("closed", func() bool { return r.m.popup == nil })
		r.shows("+ Sodium")
		if b := r.m.mods.buttons(r.m); r.m.mods.button != len(b) || b[len(b)-1].label != r.m.p.T("tui.marks.add") {
			t.Errorf("%s: the focus is on button %d of %d", lang, r.m.mods.button, len(b))
		}
	}
}

// The card of an installed mod changes its version.
func TestCardInstalledChangesVersion(t *testing.T) {
	t.Parallel()
	s := searchService(1, titled)
	s.catalogOf().search = func(api.ModQuery) api.ModResults {
		return api.ModResults{Total: 1, Hits: []api.ModHit{lithium().ModHit}}
	}
	s.catalogOf().cards["gvQqBUqZ"] = lithium()
	r := inMods(t, s, "es", 80, 24)
	r.openSearch()
	r.searchFor("lithium")
	r.openCard()
	r.shows("0.21.3", "0.21.2  (instalada)")
	r.press("Cambiar a esta versión")
	want := []state.ModChange{{Action: "update", Project: "gvQqBUqZ", File: "lithium-0.21.2.jar", SHA512: "aa11", Name: "Lithium", Version: "l3"}}
	if !slices.Equal(r.m.mods.changes, want) {
		t.Fatalf("changes %+v", r.m.mods.changes)
	}
	r.keys("esc")
	r.until("closed", func() bool { return r.m.popup == nil })
	r.shows("Lithium → 0.21.3", "[actualizar]")
}

// Without Modrinth the search says so, and the mods are still there to be marked.
func TestSearchOffline(t *testing.T) {
	t.Parallel()
	s := searchService(3, titled)
	s.fails["mods search"] = &api.Error{Msgs: []i18n.Message{msg("mods.modrinth_down")}}
	r := inMods(t, s, "es", 80, 24)
	r.openSearch()
	r.searchFor("sodium")
	r.shows("No se puede hablar con Modrinth ahora")
	r.keys("esc")
	r.until("closed", func() bool { return r.m.popup == nil })
	r.keys("shift+tab", "space")
	r.shows("1 cambio sin aplicar")
}

// A click on a hit opens its card; one on the selector turns the betas on.
func TestSearchMouse(t *testing.T) {
	t.Parallel()
	s := searchService(3, titled)
	r := inMods(t, s, "en", 80, 24)
	r.click(r.m.p.T("tui.marks.add"))
	r.until("the search", func() bool { return r.m.popup != nil })
	r.searchFor("sodium")
	r.pass(time.Second)
	r.click("Sodium")
	r.until("the card", func() bool { d, ok := r.m.popup.dialog.(*modCard); return ok && !d.asking })
	r.pass(time.Second)
	r.click("Also beta")
	r.shows("0.7.0-beta.1")
}

func TestSearchSheetAt80x24(t *testing.T) { sheetFits(t, 80, 24) }
func TestSearchSheetAt60x16(t *testing.T) { sheetFits(t, 60, 16) }

// The search and a card with 100 versions fit, with long titles, and the focus is seen
// wherever it goes.
func sheetFits(t *testing.T, w, h int) {
	t.Parallel()
	long := func(i int) string { return fmt.Sprintf("%02d ", i) + strings.Repeat("ñ", 61) }
	for _, lang := range []string{"es", "en"} {
		s := searchService(45, long)
		card := sodium()
		card.Title, card.Author = long(0), strings.Repeat("a", 64)
		card.Description = strings.Repeat("d", 200)
		card.Versions = nil
		for i := range 100 {
			card.Versions = append(card.Versions, api.ModVersion{ID: fmt.Sprint(i), Number: fmt.Sprintf("1.%d.0", 99-i), Beta: i%2 == 0,
				Needs: []string{strings.Repeat("n", 64)}})
		}
		s.catalogOf().cards[card.Project] = card
		found := s.catalogOf().search
		s.catalogOf().search = func(q api.ModQuery) api.ModResults {
			r := found(q)
			if q.Offset == 0 {
				r.Hits[0] = card.ModHit
			}
			return r
		}
		r := inMods(t, s, lang, w, h)
		r.openSearch()
		r.focusSeen(w, h, "")
		r.searchFor(strings.Repeat("x", 100))
		r.focusSeen(w, h, "")
		r.keys("down")
		r.focusSeen(w, h, "00 ñ")
		for range 19 {
			r.keys("down")
		}
		r.focusSeen(w, h, "19 ñ")
		r.keys("pgdown")
		r.until("the next page", func() bool { return r.search().found.Offset == 20 && !r.search().asking })
		r.focusSeen(w, h, "")
		r.keys("pgup")
		r.until("the first page", func() bool { return r.search().found.Offset == 0 && !r.search().asking })
		r.openCard()
		r.focusSeen(w, h, "1.98.0")
		r.keys("b")
		r.focusSeen(w, h, "")
		for range 99 {
			r.keys("down")
		}
		r.focusSeen(w, h, "1.0.0")
		r.keys("tab")
		r.focusSeen(w, h, "")
	}
}

// focusSeen fails if the view is bigger than the terminal, or the focus is not seen: there
// is a cursor, and text is shown if it is not empty.
func (r *rig) focusSeen(w, h int, text string) {
	r.t.Helper()
	r.fits(w, h)
	if r.m.page().cursor == nil {
		r.t.Errorf("%dx%d: the focus is not seen\n%s", w, h, r.text())
	}
	if text != "" {
		r.shows(text)
	}
}

// b is written like any other letter: only on the selector does it turn the betas on.
func TestSearchBetaKeyOnlyOnTheSelector(t *testing.T) {
	t.Parallel()
	r := inMods(t, searchService(3, titled), "es", 80, 24)
	r.openSearch()
	r.searchFor("sodium")
	r.keys("down")
	r.types("bat")
	if d := r.search(); d.beta || r.m.popup.input.Value() != "sodiumbat" {
		t.Fatalf("beta %v, field %q", d.beta, r.m.popup.input.Value())
	}
	for r.m.popup.focus != onBox {
		r.keys("shift+tab")
	}
	r.keys("b")
	if !r.search().beta || r.m.popup.input.Value() != "sodiumbat" {
		t.Errorf("on the selector: beta %v, field %q", r.search().beta, r.m.popup.input.Value())
	}
}

// At 80×24 the search stays inside the tab, under its tabs and over the row of changes, and
// a hit that is marked says so.
func TestSearchStaysInTheTab(t *testing.T) {
	t.Parallel()
	for _, lang := range []string{"es", "en"} {
		r := inMods(t, searchService(45, titled), lang, 80, 24)
		r.openSearch()
		r.searchFor("sodium")
		r.openCard()
		r.press(r.m.p.T("tui.mods.card_add"))
		r.search()
		r.shows(r.m.p.T("tui.mods.hit_marked"), "+ Sodium")
		rows := strings.Split(r.text(), "\n")
		if !strings.Contains(rows[0], r.m.p.T("tui.summary")[:4]+".  ") {
			t.Errorf("%s: the tabs are covered\n%s", lang, r.text())
		}
		if n := strings.Count(r.text(), r.m.p.T("tui.mods.hit_marked")); n != 1 {
			t.Errorf("%s: %d hits marked\n%s", lang, n, r.text())
		}
		r.fits(80, 24)
	}
}

// When the card cannot be read, it says why, and goes back to the search.
func TestCardError(t *testing.T) {
	t.Parallel()
	s := searchService(3, titled)
	s.fails["mods card"] = &api.Error{Msgs: []i18n.Message{msg("mods.modrinth_down")}}
	r := inMods(t, s, "es", 80, 24)
	r.openSearch()
	r.searchFor("sodium")
	r.openCard()
	r.shows("No se puede hablar con Modrinth ahora")
	if got := r.buttons(); !slices.Equal(got, []string{"Volver"}) {
		t.Errorf("buttons %q", got)
	}
	r.keys("esc")
	r.search()
	r.shows("Sodium")
}

// With only betas, the card says to mark the beta selector, and has nothing to add until
// the betas are shown.
func TestCardNoStable(t *testing.T) {
	t.Parallel()
	s := searchService(3, titled)
	card := sodium()
	card.Versions = card.Versions[:1]
	s.catalogOf().cards[card.Project] = card
	r := inMods(t, s, "es", 80, 24)
	r.openSearch()
	r.searchFor("sodium")
	r.openCard()
	r.shows("Solo hay betas para Fabric 26.3; para verlas, marca «También beta»")
	r.hides("«También beta».") // as no_stable and no_version, with no period
	if got := r.buttons(); !slices.Equal(got, []string{"Volver"}) {
		t.Errorf("buttons %q", got)
	}
	r.keys("b")
	r.shows("0.7.0-beta.1")
	if got := r.buttons(); !slices.Equal(got, []string{"Volver", "Añadir"}) {
		t.Errorf("with betas, buttons %q", got)
	}
}
