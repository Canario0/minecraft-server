// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

func project(id, title, side string, loaders ...string) modrinthtest.Version {
	v := mv("v-"+id, id, "1", "release", 1, []string{game}, loaders)
	v.Title, v.ServerSide = title, side
	return v
}

// searches are the query strings of the search requests the fake got.
func searches(s *modrinthtest.Server) []url.Values {
	var out []url.Values
	for _, h := range s.Hits() {
		if path, ok := strings.CutPrefix(h, "GET /v2/search?"); ok {
			q, _ := url.ParseQuery(path)
			out = append(out, q)
		}
	}
	return out
}

func TestSearchFacets(t *testing.T) {
	s := modrinthtest.New(t, project("a", "A", "", "fabric"))
	c := client(s)
	if _, err := c.Search(context.Background(), mods.Query{Loader: "fabric", Game: game}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Search(context.Background(), mods.Query{Loader: "paper", Game: game}); err != nil {
		t.Fatal(err)
	}
	got := searches(s)
	want := []string{
		`[["categories:fabric"],["versions:26.3"],["project_type:mod"]]`,
		`[["categories:paper","categories:spigot","categories:bukkit"],["versions:26.3"],["all_project_types:plugin"]]`,
	}
	for i, w := range want {
		if got[i].Get("facets") != w || got[i].Get("limit") != "20" || got[i].Get("index") != "relevance" {
			t.Errorf("search %d = %v, want facets %s", i, got[i], w)
		}
	}
}

func TestSearchHidesClientOnly(t *testing.T) {
	s := modrinthtest.New(t,
		project("a", "A", "unsupported", "fabric"),
		project("b", "B", "unknown", "fabric"),
		project("c", "C", "-", "fabric"),
	)
	r, err := client(s).Search(context.Background(), mods.Query{Loader: "fabric", Game: game})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Hits) != 2 || r.Hits[0].ID != "b" || r.Hits[1].ID != "c" {
		t.Errorf("hits = %+v", r.Hits)
	}
}

func TestSearchCleansAndBounds(t *testing.T) {
	v := project("a", "A", "", "fabric")
	v.Description = "\x1b[31mred\n\nline" + strings.Repeat("é", 10000)
	s := modrinthtest.New(t, v)
	r, err := client(s).Search(context.Background(), mods.Query{Loader: "fabric", Game: game})
	if err != nil {
		t.Fatal(err)
	}
	d := r.Hits[0].Description
	if strings.ContainsAny(d, "\x1b\n") || !strings.HasPrefix(d, "red line") || utf8.RuneCountInString(d) > 200 {
		t.Errorf("description = %q", d)
	}

	s.Raw([]byte(`{"hits":[],"total_hits":-5}`))
	r, err = client(s).Search(context.Background(), mods.Query{Loader: "fabric", Game: game, Offset: 5000, Text: strings.Repeat("x", 300)})
	if err != nil || r.Total != 0 {
		t.Errorf("total = %d, err = %v", r.Total, err)
	}
	q := searches(s)[1]
	if q.Get("offset") != "1000" || utf8.RuneCountInString(q.Get("query")) != 100 {
		t.Errorf("offset %q, query of %d runes", q.Get("offset"), utf8.RuneCountInString(q.Get("query")))
	}
	s.Raw([]byte(`{"hits":[],"total_hits":99999}`))
	r, _ = client(s).Search(context.Background(), mods.Query{Loader: "fabric", Game: game, Offset: 33})
	if r.Total != 1020 || r.Offset != 20 {
		t.Errorf("total %d offset %d", r.Total, r.Offset)
	}
}

func TestSearchDropsInvalidHits(t *testing.T) {
	s := modrinthtest.New(t)
	s.Raw([]byte(`{"hits":[{"project_id":"a/b","title":"x"},{"project_id":"ok","title":"  "},{"project_id":"fine","title":"T","slug":"t/../x"}],"total_hits":3}`))
	r, err := client(s).Search(context.Background(), mods.Query{Loader: "fabric", Game: game})
	if err != nil || len(r.Hits) != 1 || r.Hits[0].ID != "fine" || r.Hits[0].Slug != "" {
		t.Errorf("hits = %+v, err = %v", r.Hits, err)
	}
}

func TestProjectNameIsNeverAPath(t *testing.T) {
	s := modrinthtest.New(t, project("a", "A", "", "fabric"))
	for _, name := range []string{"../x", "a/b", "-x", "", "a..b"} {
		_, ok, err := client(s).Project(context.Background(), name)
		if ok || err != nil {
			t.Errorf("%q: ok %v, err %v", name, ok, err)
		}
	}
	if hits := s.Hits(); len(hits) != 0 {
		t.Errorf("hits = %v", hits)
	}
}

func TestProjectBySlug(t *testing.T) {
	v := project("ab12", "Ferrite Core", "", "fabric")
	v.Slug, v.Author = "ferrite-core", "malte"
	s := modrinthtest.New(t, v, project("zz", "Client", "unsupported", "fabric"), project("pl", "Plug", "", "paper"))
	c := client(s)
	got, ok, err := c.Project(context.Background(), "ferrite-core")
	if err != nil || !ok || got.ID != "ab12" || got.Slug != "ferrite-core" || got.Title != "Ferrite Core" || got.Author != "malte" {
		t.Errorf("got %+v, %v, %v", got, ok, err)
	}
	if _, ok, err := c.Project(context.Background(), "nope"); ok || err != nil {
		t.Errorf("unknown: %v, %v", ok, err)
	}
	if _, ok, err := c.Project(context.Background(), "zz"); ok || err != nil {
		t.Errorf("client-only: %v, %v", ok, err)
	}
	if got, ok, _ := c.Project(context.Background(), "pl"); !ok || got.ID != "pl" {
		t.Errorf("plugin: %+v, %v", got, ok)
	}
}

func TestSearchOffline(t *testing.T) {
	s := modrinthtest.New(t)
	s.Fail(503)
	if _, err := client(s).Search(context.Background(), mods.Query{Loader: "fabric", Game: game}); err == nil {
		t.Error("no error")
	}
	if _, _, err := client(s).Project(context.Background(), "a"); err == nil {
		t.Error("no error")
	}
}

func TestValidName(t *testing.T) {
	for name, want := range map[string]bool{"a": true, "ferrite-core": true, "A_b.c-1": true, "": false, "-a": false, ".a": false, "a b": false, "a..b": false, "a/b": false, strings.Repeat("a", 65): false} {
		if mods.ValidName(name) != want {
			t.Errorf("ValidName(%q) = %v", name, !want)
		}
	}
}
