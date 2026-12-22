// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"context"
	"net/url"
	"slices"
)

// MaxShown is how many versions of a project Versions gives.
const MaxShown = 100

// MaxDeps is how many projects that no jar has Needs asks for.
const MaxDeps = 100

// Versions are the release and beta versions of project for one of the loaders of
// loader and for game, newest first, the first MaxShown; nil for an invalid project or loader.
func (c *Client) Versions(ctx context.Context, project, loader, game string) ([]Version, error) {
	loaders := Loaders(loader)
	if loaders == nil || !validID.MatchString(project) {
		return nil, nil
	}
	all, err := c.projectVersions(ctx, project, url.Values{"loaders": {jsonList(loaders)}, "game_versions": {jsonList([]string{game})}})
	if err != nil {
		return nil, err
	}
	out := slices.DeleteFunc(all, func(v Version) bool { return !fits(v, loaders, game, true) })
	slices.SortStableFunc(out, func(a, b Version) int { return b.Published.Compare(a.Published) })
	return out[:min(len(out), MaxShown)], nil
}

// Offered reports whether Versions offers v, a version of a mod or plugin for loader, for game.
func Offered(v Version, loader, game string) bool { return fits(v, Loaders(loader), game, true) }

// Choose picks from vs, newest first: with want empty the newest, a usable file before a bad
// one; else the version whose ID is want, else the newest whose Number is want. A beta only
// if unstable.
func Choose(vs []Version, want string, unstable bool) (Version, bool) {
	vs = slices.DeleteFunc(slices.Clone(vs), func(v Version) bool { return !slices.Contains(types(unstable), v.Type) })
	if want != "" {
		for _, by := range []func(Version) string{func(v Version) string { return v.ID }, func(v Version) string { return v.Number }} {
			if i := slices.IndexFunc(vs, func(v Version) bool { return by(v) == want }); i >= 0 {
				return vs[i], true
			}
		}
		return Version{}, false
	}
	if i := slices.IndexFunc(vs, func(v Version) bool { return !v.BadFile }); i >= 0 {
		return vs[i], true
	}
	if len(vs) > 0 {
		return vs[0], true
	}
	return Version{}, false
}

// Needs are, by project, the newest versions of the required dependencies of roots, all the
// way down, of the projects that have says no to; at most MaxDeps projects are asked for.
func (c *Client) Needs(ctx context.Context, roots []Version, have func(project string) bool, loader, game string, unstable bool) (map[string]Version, error) {
	out := map[string]Version{}
	asked := map[string]bool{}
	queue := slices.Clone(roots)
	for len(queue) > 0 {
		v := queue[0]
		queue = queue[1:]
		for _, dep := range v.Deps {
			if !dep.Required || dep.Project == "" || asked[dep.Project] || have(dep.Project) || len(asked) >= MaxDeps {
				continue
			}
			asked[dep.Project] = true
			next, ok, err := c.ProjectLatest(ctx, dep.Project, loader, game, unstable)
			if err != nil {
				return nil, err
			}
			if ok {
				out[dep.Project] = next
				queue = append(queue, next)
			}
		}
	}
	return out, nil
}
