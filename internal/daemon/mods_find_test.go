// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

// hitsFor are the requests of s that have text in them, as the fake Modrinth read them.
func hitsFor(s *modrinthtest.Server, text string) []string {
	return slices.DeleteFunc(s.Hits(), func(h string) bool {
		got, _ := url.QueryUnescape(h)
		return !strings.Contains(got, text)
	})
}

func TestSearchModsUsesServer(t *testing.T) {
	t.Parallel()
	_, r, s := withUpdates(t, lithium1, easyauth1)
	got, err := r.SearchMods(t.Context(), api.ModQuery{Text: "lith"})
	must(t, err)
	if len(got.Hits) != 1 || got.Hits[0].Project != "gvQqBUqZ" || got.Hits[0].Title != "Lithium" || got.Total != 1 {
		t.Errorf("got %s", jsonText(got))
	}
	if len(hitsFor(s, "versions:26.3")) != 1 || len(hitsFor(s, "categories:fabric")) != 1 {
		t.Errorf("hits %q", s.Hits())
	}

	m := newMachine(t)
	plugin := modVersion("TaB00001", "tAbPrj01", "Tab", "1.0", 0, "1.21.4")
	plugin.Loaders = []string{"paper"}
	s = m.modrinth(lithium1, plugin)
	r = m.boot()
	got, err = r.SearchMods(t.Context(), api.ModQuery{Loader: "paper", Game: "1.21.4"})
	must(t, err)
	if len(got.Hits) != 1 || got.Hits[0].Title != "Tab" || len(hitsFor(s, "versions:1.21.4")) != 1 || len(hitsFor(s, "categories:spigot")) != 1 {
		t.Errorf("got %s, hits %q", jsonText(got), s.Hits())
	}
}

func TestSearchModsNeedsLoaderWithoutServer(t *testing.T) {
	t.Parallel()
	m := newMachine(t)
	s := m.modrinth(lithium1)
	r := m.boot()
	for _, q := range []api.ModQuery{{}, {Game: "26.3"}} {
		_, err := r.SearchMods(t.Context(), q)
		wantCode(t, err, http.StatusConflict, "daemon.not_configured")
		_, err = r.ModCard(t.Context(), api.ModQuery{Name: "x", Game: q.Game})
		wantCode(t, err, http.StatusConflict, "daemon.not_configured")
	}
	for _, q := range []api.ModQuery{{Loader: "fabric"}, {Loader: "quilt", Game: "26.3"}, {Loader: "fabric", Game: "../x"}} {
		_, err := r.SearchMods(t.Context(), q)
		wantCode(t, err, http.StatusBadRequest, "api.bad_request")
		_, err = r.ModCard(t.Context(), api.ModQuery{Name: "x", Loader: q.Loader, Game: q.Game})
		wantCode(t, err, http.StatusBadRequest, "api.bad_request")
	}
	if hits := s.Hits(); len(hits) != 0 {
		t.Errorf("asked %q", hits)
	}
}

// lithiumsOf are three versions of Lithium for the game of the server: a release, a beta and a release.
func lithiumsOf() (v1, v2, v3 modrinthtest.Version) {
	v2 = modVersion("LiTh0002", "gvQqBUqZ", "Lithium", "0.15.0-beta.1", 1, "26.3")
	v2.Type = "beta"
	return lithium1, v2, modVersion("LiTh0003", "gvQqBUqZ", "Lithium", "0.15.0", 2, "26.3")
}

func TestModCardInstalled(t *testing.T) {
	t.Parallel()
	v1, v2, v3 := lithiumsOf()
	alpha := modVersion("LiTh0004", "gvQqBUqZ", "Lithium", "0.16.0-alpha.1", 3, "26.3")
	alpha.Type = "alpha"
	_, r, _ := withUpdates(t, v1, v2, v3, alpha)
	for _, name := range []string{"lithium.jar", "gvQqBUqZ"} {
		card, err := r.ModCard(t.Context(), api.ModQuery{Name: name})
		must(t, err)
		if card.Project != "gvQqBUqZ" || card.Title != "Lithium" || card.File != "lithium.jar" || card.Own || len(card.Similar) != 0 || len(card.Versions) != 3 {
			t.Fatalf("%s: %s", name, jsonText(card))
		}
		for i, want := range []struct {
			id        string
			beta, now bool
		}{{"LiTh0003", false, false}, {"LiTh0002", true, false}, {"LiTh0001", false, true}} {
			if v := card.Versions[i]; v.ID != want.id || v.Beta != want.beta || v.Installed != want.now || v.Number == "" || v.Published.IsZero() {
				t.Errorf("%s: version %d is %+v", name, i, v)
			}
		}
	}
	card, err := r.ModCard(t.Context(), api.ModQuery{Name: "own.jar"})
	must(t, err)
	if !card.Own || card.File != "own.jar" || card.Title != "own" {
		t.Errorf("own: %s", jsonText(card))
	}
}

func TestModCardNeeds(t *testing.T) {
	t.Parallel()
	v1, _, v3 := lithiumsOf()
	v3.Deps = []mods.Dep{{Project: "BbBbBbBb", Required: true}, {Project: "aZj58GfX", Required: true}, {Project: "OpOpOpOp"}, {Project: "BbBbBbBb", Required: true}}
	b := modVersion("BeBe0001", "BbBbBbBb", "B title\x1b[2J", "1.0", 0, "26.3")
	_, r, _ := withUpdates(t, v1, v3, easyauth1, b)
	card, err := r.ModCard(t.Context(), api.ModQuery{Name: "lithium.jar"})
	must(t, err)
	if len(card.Versions) != 2 || !slices.Equal(card.Versions[0].Needs, []string{"B title"}) || card.Versions[1].Needs != nil {
		t.Errorf("%s", jsonText(card))
	}
}

func TestModCardOwn(t *testing.T) {
	t.Parallel()
	m, r, s := withUpdates(t, lithium1)
	declares := func(games string) []byte {
		return modrinthtest.Zip(map[string][]byte{"fabric.mod.json": []byte(`{"schemaVersion":1,"id":"ranged","name":"ranged","version":"1","depends":{"minecraft":"` + games + `"}}`)})
	}
	m.addMods(map[string][]byte{"ranged.jar": declares(">=1.21"), "odd.jar": declares(">=1.21\\u001b[2J")})
	// Before a look Modrinth is asked whether it knows the jars, once; after it nobody is.
	for _, looked := range []bool{false, true} {
		if looked {
			r.looked()
		}
		before := len(s.Hits())
		card, err := r.ModCard(t.Context(), api.ModQuery{Name: "ranged.jar"})
		must(t, err)
		if !card.Own || card.Declared != ">=1.21" || card.File != "ranged.jar" || card.Project != "" || card.Versions != nil {
			t.Errorf("looked %v: %s", looked, jsonText(card))
		}
		asked := s.Hits()[before:]
		if want := map[bool]int{false: 1, true: 0}[looked]; len(asked) != want || want == 1 && !strings.HasPrefix(asked[0], "POST /v2/version_files ") {
			t.Errorf("looked %v: %q", looked, asked)
		}
	}
	if card, err := r.ModCard(t.Context(), api.ModQuery{Name: "odd.jar"}); err != nil || !card.Own || card.Declared != "" {
		t.Errorf("odd: %s, %v", jsonText(card), err)
	}
}

func TestModCardNotFound(t *testing.T) {
	t.Parallel()
	sodium := modVersion("SoDi0001", "AANobbMI", "Sodium", "1.0", 0, "26.3")
	sodium.Slug, sodium.Author = "sodium", "jellysquid"
	_, r, _ := withUpdates(t, lithium1, sodium)
	for _, name := range []string{"sodiu", "a/b", "..", "gone.jar"} {
		card, err := r.ModCard(t.Context(), api.ModQuery{Name: name})
		must(t, err)
		if card.Project != "" || card.Versions != nil || (name == "sodiu") != (len(card.Similar) == 1 && card.Similar[0].Title == "Sodium") {
			t.Errorf("%s: %s", name, jsonText(card))
		}
	}
	card, err := r.ModCard(t.Context(), api.ModQuery{Name: "sodium"})
	must(t, err)
	if card.Author != "jellysquid" {
		t.Errorf("author %q", card.Author)
	}
	if card.Project != "AANobbMI" || card.File != "" || len(card.Versions) != 1 {
		t.Errorf("by slug: %s", jsonText(card))
	}
}

// An installed jar whose project Modrinth no longer offers says which jar it is.
func TestModCardNotFoundInstalled(t *testing.T) {
	t.Parallel()
	client := lithium1
	client.ServerSide = "unsupported"
	_, r, _ := withUpdates(t, client)
	card, err := r.ModCard(t.Context(), api.ModQuery{Name: "lithium.jar"})
	must(t, err)
	if card.Project != "" || card.Own || card.File != "lithium.jar" {
		t.Errorf("%s", jsonText(card))
	}
}

func TestSearchOffline(t *testing.T) {
	t.Parallel()
	_, r, s := withUpdates(t, lithium1)
	s.Fail(503)
	for _, call := range []func() error{
		func() error { _, err := r.SearchMods(t.Context(), api.ModQuery{Text: "a"}); return err },
		func() error { _, err := r.ModCard(t.Context(), api.ModQuery{Name: "gvQqBUqZ"}); return err },
		func() error { _, err := r.ModCard(t.Context(), api.ModQuery{Name: "lithium.jar"}); return err },
	} {
		err := call()
		wantCode(t, err, http.StatusBadGateway, "mods.modrinth_down")
	}
	got, err := r.Mods(t.Context())
	must(t, err)
	if len(got.Installed) != 3 {
		t.Errorf("the list: %s", jsonText(got))
	}
}

// manyDeps are n required projects that Modrinth has no version of.
func manyDeps(n int) []string {
	ids := make([]string, n)
	for i := range ids {
		ids[i] = fmt.Sprintf("Dp%06d", i)
	}
	return ids
}

// projectsAsked are the ids of every request for project names that s received.
func projectsAsked(t *testing.T, s *modrinthtest.Server) []string {
	t.Helper()
	var all []string
	for _, h := range s.Hits() {
		path, ok := strings.CutPrefix(h, "GET /v2/projects?")
		if !ok {
			continue
		}
		q, err := url.ParseQuery(path)
		must(t, err)
		var ids []string
		must(t, json.Unmarshal([]byte(q.Get("ids")), &ids))
		all = append(all, ids...)
	}
	return all
}
