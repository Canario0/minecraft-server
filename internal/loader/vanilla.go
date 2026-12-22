// SPDX-License-Identifier: GPL-3.0-only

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
// and mojangSnapshot that of its test versions, which include its pre-releases
// and release candidates. The old alphas and betas are neither.
const (
	mojangRelease  = "release"
	mojangSnapshot = "snapshot"
)

// offered reports whether v is a version of ch.
func offered(v mojangVersion, ch Channel) bool {
	return v.Type == mojangRelease || ch == Unstable && v.Type == mojangSnapshot
}

// Versions returns Mojang's releases, and its snapshots with Unstable, newest
// first, but none that could not be installed.
func (l vanilla) Versions(ctx context.Context, ch Channel) ([]string, error) {
	versions, err := l.c.mojangVersions(ctx)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, v := range versions {
		if offered(v, ch) && instance.ValidVersion(v.ID) {
			out = append(out, v.ID)
		}
	}
	if len(out) == 0 {
		return nil, fail("vanilla.no_game")
	}
	return out, nil
}

// Resolve finds the server jar of game, a release or with Unstable a snapshot,
// with the SHA-1 and size that Mojang gives for it.
func (l vanilla) Resolve(ctx context.Context, game string, ch Channel) (Release, error) {
	if !instance.ValidVersion(game) {
		return Release{}, fail("loader.bad_version", game)
	}
	versions, err := l.c.mojangVersions(ctx)
	if err != nil {
		return Release{}, err
	}
	for _, v := range versions {
		if v.ID != game || !offered(v, Unstable) {
			continue
		}
		if !offered(v, ch) {
			return Release{}, fail("loader.unstable", game)
		}
		s, err := l.c.versionServer(ctx, v)
		if err != nil {
			return Release{}, err
		}
		m := instance.Manifest{Loader: "vanilla", GameVersion: game}
		return Release{
			Loader: "vanilla", Game: game, JavaMajor: s.JavaMajor, Unstable: v.Type == mojangSnapshot,
			Files: []File{{URL: s.URL, Path: instance.LaunchJar(m), Size: s.Size, Hash: "sha1", Sum: s.SHA1, Game: true}},
		}, nil
	}
	return Release{}, fail("vanilla.unknown_version", game)
}

func (vanilla) Manifest(r Release, sums map[string]string) instance.Manifest {
	m := instance.Manifest{Loader: "vanilla", GameVersion: r.Game, JavaMajor: r.JavaMajor, Unstable: r.Unstable}
	m.GameJarSHA1 = sums[instance.LaunchJar(m)]
	return m
}
