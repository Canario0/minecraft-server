// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"

	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// fabric is the Fabric loader: its launcher, which Java runs, and Mojang's jar,
// which the launcher runs.
type fabric struct{ c *Client }

func (fabric) Name() string      { return "fabric" }
func (fabric) AddonsDir() string { return "mods" }

type fabricVersion struct {
	Version string `json:"version"`
	Stable  bool   `json:"stable"`
}

// newestStable returns the first stable entry, the newest as Fabric sorts them.
func newestStable(list []fabricVersion) (string, bool) {
	for _, v := range list {
		if v.Stable {
			return v.Version, true
		}
	}
	return "", false
}

func (l fabric) versions(ctx context.Context, kind string) ([]fabricVersion, error) {
	var list []fabricVersion
	err := l.c.JSON(ctx, l.c.FabricMeta+"/versions/"+kind, &list)
	return list, err
}

// Versions returns the game versions that Fabric supports, as Fabric sorts
// them, but none that could not be installed. Those that Fabric does not call
// stable are test versions.
func (l fabric) Versions(ctx context.Context, ch Channel) ([]string, error) {
	games, err := l.versions(ctx, "game")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, g := range games {
		if (g.Stable || ch == Unstable) && instance.ValidVersion(g.Version) {
			out = append(out, g.Version)
		}
	}
	if len(out) == 0 {
		return nil, fail("fabric.no_game")
	}
	return out, nil
}

// Resolve takes the newest stable loader and installer, also for a test
// version of the game.
func (l fabric) Resolve(ctx context.Context, game string, ch Channel) (Release, error) {
	return l.resolve(ctx, game, ch, "")
}

// resolve is Resolve with loader, if not empty, in place of the newest stable
// loader.
func (l fabric) resolve(ctx context.Context, game string, ch Channel, loader string) (Release, error) {
	if !instance.ValidVersion(game) {
		return Release{}, fail("loader.bad_version", game)
	}
	if loader != "" && !instance.ValidVersion(loader) {
		return Release{}, fail("loader.bad_version", loader)
	}
	games, err := l.versions(ctx, "game")
	if err != nil {
		return Release{}, err
	}
	i := slices.IndexFunc(games, func(g fabricVersion) bool { return g.Version == game })
	if i < 0 {
		return Release{}, fail("fabric.unknown_version", game)
	}
	unstable := !games[i].Stable
	if unstable && ch != Unstable {
		return Release{}, fail("loader.unstable", game)
	}
	newest := [2]string{loader, ""}
	for i, kind := range []string{"loader", "installer"} {
		if newest[i] != "" {
			continue
		}
		list, err := l.versions(ctx, kind)
		if err != nil {
			return Release{}, err
		}
		v, ok := newestStable(list)
		if !ok {
			return Release{}, fail("fabric.no_stable", kind)
		}
		if !instance.ValidVersion(v) {
			return Release{}, fail("loader.bad_version", v)
		}
		newest[i] = v
	}
	loader, installer := newest[0], newest[1]
	s, found, err := l.c.mojang(ctx, game)
	if err != nil {
		return Release{}, err
	}
	if !found {
		return Release{}, fail("fabric.unknown_version", game)
	}
	m := instance.Manifest{Loader: "fabric", GameVersion: game}
	return Release{
		Loader: "fabric", Game: game, Build: loader, JavaMajor: s.JavaMajor, Unstable: unstable,
		Files: []File{
			{
				URL: l.c.FabricMeta + "/versions/loader/" + url.PathEscape(game) + "/" + url.PathEscape(loader) +
					"/" + url.PathEscape(installer) + "/server/jar",
				Path: instance.LaunchJar(m), Max: maxLauncher, Hash: "sha256",
			},
			{URL: s.URL, Path: filepath.ToSlash(instance.GameJar("", m)), Size: s.Size, Hash: "sha1", Sum: s.SHA1, Game: true},
		},
	}, nil
}

// serves says whether Fabric Meta offers loader for game. It answers 400 for a
// loader or a game it does not know; 404 is taken the same way.
func (l fabric) serves(ctx context.Context, game, loader string) (bool, error) {
	if !instance.ValidVersion(game) || !instance.ValidVersion(loader) {
		return false, nil
	}
	var info struct {
		Loader fabricVersion `json:"loader"`
	}
	err := l.c.JSON(ctx, l.c.FabricMeta+"/versions/loader/"+url.PathEscape(game)+"/"+url.PathEscape(loader), &info)
	if s := fetch.Status(err); s == http.StatusBadRequest || s == http.StatusNotFound {
		return false, nil
	}
	return err == nil && info.Loader.Version == loader, err
}

// update resolves the game of m with the newest stable loader if that comes
// before the installed one in Fabric's list, which has the newest first. There
// is none if the installed one is not in the list.
func (l fabric) update(ctx context.Context, m instance.Manifest, ch Channel) (Release, bool, error) {
	list, err := l.versions(ctx, "loader")
	if err != nil {
		return Release{}, false, err
	}
	newest, ok := newestStable(list)
	if !ok {
		return Release{}, false, fail("fabric.no_stable", "loader")
	}
	at := func(v string) int {
		return slices.IndexFunc(list, func(f fabricVersion) bool { return f.Version == v })
	}
	if i := at(m.LoaderVersion); i < 0 || at(newest) >= i {
		return Release{}, false, nil
	}
	r, err := l.resolve(ctx, m.GameVersion, ch, newest)
	return r, err == nil, err
}

func (fabric) Manifest(r Release, sums map[string]string) instance.Manifest {
	m := instance.Manifest{Loader: "fabric", GameVersion: r.Game, LoaderVersion: r.Build, JavaMajor: r.JavaMajor, Unstable: r.Unstable}
	m.LauncherSHA256 = sums[instance.LaunchJar(m)]
	m.GameJarSHA1 = sums[filepath.ToSlash(instance.GameJar("", m))]
	return m
}
