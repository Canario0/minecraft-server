package loader

import (
	"context"

	"github.com/Canario0/minecraft-server/internal/instance"
)

// vanilla is Mojang's server alone: its jar is what Java runs.
type vanilla struct{ c *Client }

func (vanilla) Name() string      { return "vanilla" }
func (vanilla) AddonsDir() string { return "" }

// mojangRelease is the type of the versions that Mojang publishes as stable,
// unlike snapshots, release candidates and old alphas and betas.
const mojangRelease = "release"

// Versions returns Mojang's releases, newest first, but none that could not be
// installed.
func (l vanilla) Versions(ctx context.Context) ([]string, error) {
	versions, err := l.c.mojangVersions(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range versions {
		if v.Type == mojangRelease && instance.ValidVersion(v.ID) {
			out = append(out, v.ID)
		}
	}
	if len(out) == 0 {
		return nil, fail("vanilla.no_game")
	}
	return out, nil
}

// Resolve finds the server jar of the release game, with the SHA-1 and size that
// Mojang gives for it.
func (l vanilla) Resolve(ctx context.Context, game string) (Release, error) {
	if !instance.ValidVersion(game) {
		return Release{}, fail("loader.bad_version", game)
	}
	versions, err := l.c.mojangVersions(ctx)
	if err != nil {
		return Release{}, err
	}
	for _, v := range versions {
		if v.ID != game || v.Type != mojangRelease {
			continue
		}
		s, err := l.c.versionServer(ctx, v)
		if err != nil {
			return Release{}, err
		}
		m := instance.Manifest{Loader: "vanilla", GameVersion: game}
		return Release{
			Loader: "vanilla", Game: game, JavaMajor: s.JavaMajor,
			Files: []File{{URL: s.URL, Path: instance.LaunchJar(m), Size: s.Size, Hash: "sha1", Sum: s.SHA1, Game: true}},
		}, nil
	}
	return Release{}, fail("vanilla.unknown_version", game)
}

func (vanilla) Manifest(r Release, sums map[string]string) instance.Manifest {
	m := instance.Manifest{Loader: "vanilla", GameVersion: r.Game, JavaMajor: r.JavaMajor}
	m.GameJarSHA1 = sums[instance.LaunchJar(m)]
	return m
}
