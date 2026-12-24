// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"cmp"
	"context"
	"net/http"
	"slices"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/loader"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/mods"
	"github.com/Canario0/minecraft-server/internal/state"
)

// maxSimilar is how many projects a card of an unknown name suggests.
const maxSimilar = 5

// target is what a search or a card is for; jars is the loader of its folder, nil if the
// server installed is not for that loader or there is none.
type target struct {
	loader, game string
	jars         loader.Loader
}

// targetOf is the loader and game of q, or those of the server installed where q has none;
// with no server, q must name the loader.
func (d *daemon) targetOf(q api.ModQuery) (target, error) {
	t := target{loader: q.Loader, game: q.Game}
	m, l, err := d.installed()
	switch {
	case err == nil:
		if q.Loader == "" && l.AddonsDir() == "" {
			return t, api.Fail(http.StatusConflict, "mods.vanilla")
		}
		t.loader, t.game = cmp.Or(q.Loader, m.Loader), cmp.Or(q.Game, m.GameVersion)
		if t.loader == m.Loader && l.AddonsDir() != "" {
			t.jars = l
		}
	case api.First(err).Key != "daemon.not_configured" || q.Loader == "":
		return t, err
	}
	switch {
	case mods.Loaders(t.loader) == nil:
		return t, api.Fail(http.StatusBadRequest, "api.bad_request", "loader")
	case !mods.ValidName(t.game):
		return t, api.Fail(http.StatusBadRequest, "api.bad_request", "game")
	}
	return t, nil
}

// modrinthDown is err of a request to Modrinth, said as what it is unless the client left.
func (d *daemon) modrinthDown(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	d.log.Printf("cannot ask Modrinth: %s", logs.Sanitize(english(err)))
	return api.Fail(http.StatusBadGateway, "mods.modrinth_down")
}

func modHits(hits []mods.Hit) []api.ModHit {
	out := make([]api.ModHit, len(hits))
	for i, h := range hits {
		out[i] = modHit(h)
	}
	return out
}

func modHit(h mods.Hit) api.ModHit {
	return api.ModHit{Project: h.ID, Slug: h.Slug, Title: h.Title, Description: h.Description, Author: h.Author, Downloads: h.Downloads}
}

// SearchMods finds mods or plugins on Modrinth for the loader and game of q, or of the server.
func (d *daemon) SearchMods(ctx context.Context, q api.ModQuery) (api.ModResults, error) {
	t, err := d.targetOf(q)
	if err != nil {
		return api.ModResults{}, err
	}
	found, err := d.o.modrinth.Search(ctx, mods.Query{Text: q.Text, Loader: t.loader, Game: t.game, Offset: q.Offset})
	if err != nil {
		return api.ModResults{}, d.modrinthDown(ctx, err)
	}
	return api.ModResults{Hits: modHits(found.Hits), Total: found.Total, Offset: found.Offset}, nil
}

// ModCard is the project named q.Name, or that of the installed jar of that name, with its
// versions. A jar that Modrinth does not know is an own one; a name that is no project has
// the projects that look like it, and File if it is an installed jar.
func (d *daemon) ModCard(ctx context.Context, q api.ModQuery) (api.ModCard, error) {
	t, err := d.targetOf(q)
	if err != nil {
		return api.ModCard{}, err
	}
	var jars []mods.Jar
	if t.jars != nil {
		if jars, _, err = d.modJars(t.jars); err != nil {
			return api.ModCard{}, err
		}
	}
	known := d.state.Get().Updates.Known
	name, file, projects := q.Name, "", map[string]string(nil)
	if j, err := jarNamed(jars, q.Name); err == nil {
		file = j.File
		if projects, err = d.jarProjects(ctx, jars, known); err != nil {
			return api.ModCard{}, d.modrinthDown(ctx, err)
		}
		if name = projects[j.SHA512]; name == "" {
			return ownCard(known, j), nil
		}
	}
	hit, ok, err := d.o.modrinth.Project(ctx, name)
	if err != nil {
		return api.ModCard{}, d.modrinthDown(ctx, err)
	}
	if !ok {
		found, err := d.o.modrinth.Search(ctx, mods.Query{Text: q.Name, Loader: t.loader, Game: t.game})
		if err != nil {
			return api.ModCard{}, d.modrinthDown(ctx, err)
		}
		return api.ModCard{File: file, Similar: modHits(found.Hits[:min(len(found.Hits), maxSimilar)])}, nil
	}
	if projects == nil {
		if projects, err = d.jarProjects(ctx, jars, known); err != nil {
			return api.ModCard{}, d.modrinthDown(ctx, err)
		}
	}
	card := api.ModCard{ModHit: modHit(hit)}
	have := map[string]bool{hit.ID: true}
	for _, p := range projects {
		have[p] = true
	}
	own := map[string]bool{} // the hashes of the jars of this project
	for _, j := range jars {
		if projects[j.SHA512] == hit.ID && j.SHA512 != "" {
			own[j.SHA512] = true
			card.File = cmp.Or(card.File, j.File)
		}
	}
	versions, err := d.o.modrinth.Versions(ctx, hit.ID, t.loader, t.game)
	if err != nil {
		return api.ModCard{}, d.modrinthDown(ctx, err)
	}
	titles, err := d.missingTitles(ctx, versions, have)
	if err != nil {
		return api.ModCard{}, d.modrinthDown(ctx, err)
	}
	for _, v := range versions {
		card.Versions = append(card.Versions, api.ModVersion{
			ID: v.ID, Number: mods.Clean(v.Number, 64), Beta: v.Type != "release", Published: v.Published,
			Needs: needs(v, have, titles), Installed: slices.ContainsFunc(v.Files, func(f mods.File) bool { return own[f.SHA512] }),
		})
	}
	return card, nil
}

// ownCard is the card of a jar that Modrinth does not know, with the games it declares if it
// says so in plain text.
func ownCard(known map[string]state.KnownMod, j mods.Jar) api.ModCard {
	card := api.ModCard{ModHit: api.ModHit{Title: mods.Clean(modName(known, j), 64)}, File: j.File, Own: true}
	if logs.Sanitize(j.Meta.Games) == j.Meta.Games {
		card.Declared = j.Meta.Games
	}
	return card
}

// jarProjects is the project of each jar, by its hash: as the last look found, else as
// Modrinth says now, with one request for all the jars the look did not find.
func (d *daemon) jarProjects(ctx context.Context, jars []mods.Jar, known map[string]state.KnownMod) (map[string]string, error) {
	out := map[string]string{}
	var ask []string
	for _, j := range jars {
		if k, looked := known[j.SHA512]; looked {
			out[j.SHA512] = k.Project
		} else if j.SHA512 != "" {
			ask = append(ask, j.SHA512)
		}
	}
	if len(ask) == 0 {
		return out, nil
	}
	found, err := d.o.modrinth.Identify(ctx, ask)
	for _, h := range ask {
		out[h] = found[h].Project
	}
	return out, err
}

// missingTitles are the titles of the projects that versions require and have says no to,
// by project; at most mods.MaxDeps projects are asked for.
func (d *daemon) missingTitles(ctx context.Context, versions []mods.Version, have map[string]bool) (map[string]string, error) {
	var ids []string
	for _, v := range versions {
		for _, p := range lacking(v, have) {
			if !slices.Contains(ids, p) && len(ids) < mods.MaxDeps {
				ids = append(ids, p)
			}
		}
	}
	titles := map[string]string{}
	if len(ids) == 0 {
		return titles, nil
	}
	found, err := d.o.modrinth.Projects(ctx, ids)
	for id, p := range found {
		titles[id] = mods.Clean(p.Title, 64)
	}
	return titles, err
}

// lacking are the projects that v requires directly and have says no to.
func lacking(v mods.Version, have map[string]bool) []string {
	var out []string
	for _, dep := range v.Deps {
		if dep.Required && dep.Project != "" && !have[dep.Project] && !slices.Contains(out, dep.Project) {
			out = append(out, dep.Project)
		}
	}
	return out
}

// needs are the titles of what lacking says, of those that Modrinth gave a title.
func needs(v mods.Version, have map[string]bool, titles map[string]string) []string {
	var out []string
	for _, p := range lacking(v, have) {
		if t := titles[p]; t != "" {
			out = append(out, t)
		}
	}
	return out
}
