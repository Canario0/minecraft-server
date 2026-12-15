package loader

import (
	"context"
	"net/url"
	"path/filepath"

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
	err := l.c.getJSON(ctx, l.c.FabricMeta+"/versions/"+kind, &list)
	return list, err
}

// Versions returns the stable game versions that Fabric supports, as Fabric
// sorts them, but none that could not be installed.
func (l fabric) Versions(ctx context.Context) ([]string, error) {
	games, err := l.versions(ctx, "game")
	if err != nil {
		return nil, err
	}
	var out []string
	for _, g := range games {
		if g.Stable && instance.ValidVersion(g.Version) {
			out = append(out, g.Version)
		}
	}
	if len(out) == 0 {
		return nil, fail("fabric.no_game")
	}
	return out, nil
}

// Resolve takes the newest stable loader and installer.
func (l fabric) Resolve(ctx context.Context, game string) (Release, error) {
	if !instance.ValidVersion(game) {
		return Release{}, fail("loader.bad_version", game)
	}
	games, err := l.versions(ctx, "game")
	if err != nil {
		return Release{}, err
	}
	known := false
	for _, g := range games {
		known = known || g.Version == game
	}
	if !known {
		return Release{}, fail("fabric.unknown_version", game)
	}
	var newest [2]string
	for i, kind := range []string{"loader", "installer"} {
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
		Loader: "fabric", Game: game, Build: loader, JavaMajor: s.JavaMajor,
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

func (fabric) Manifest(r Release, sums map[string]string) instance.Manifest {
	m := instance.Manifest{Loader: "fabric", GameVersion: r.Game, LoaderVersion: r.Build, JavaMajor: r.JavaMajor}
	m.LauncherSHA256 = sums[instance.LaunchJar(m)]
	m.GameJarSHA1 = sums[filepath.ToSlash(instance.GameJar("", m))]
	return m
}
