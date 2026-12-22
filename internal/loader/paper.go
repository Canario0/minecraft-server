// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"github.com/Canario0/minecraft-server/internal/checksum"
	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// paper is the Paper server: paper.jar, which Java runs, patches Mojang's jar of
// its game version, which it looks for in its cache before downloading it.
type paper struct{ c *Client }

func (paper) Name() string      { return "paper" }
func (paper) AddonsDir() string { return "plugins" }

// paperStable is the channel of the builds that Paper recommends for servers,
// and paperBeta that of its test builds. ALPHA ones are never offered.
const (
	paperStable = "STABLE"
	paperBeta   = "BETA"
)

// fillBuild is a build in Fill's list of the builds of a version.
type fillBuild struct {
	ID        int    `json:"id"`
	Channel   string `json:"channel"`
	Downloads map[string]struct {
		URL       string `json:"url"`
		Size      int64  `json:"size"`
		Checksums struct {
			SHA256 string `json:"sha256"`
		} `json:"checksums"`
	} `json:"downloads"`
}

func (l paper) versionURL(game string) string {
	return l.c.Fill + "/v3/projects/paper/versions/" + url.PathEscape(game)
}

// listed returns the game versions that Paper has builds for, of any channel.
func (l paper) listed(ctx context.Context) (map[string]bool, error) {
	var project struct {
		Versions map[string][]string `json:"versions"` // by version group
	}
	if err := l.c.JSON(ctx, l.c.Fill+"/v3/projects/paper", &project); err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, group := range project.Versions {
		for _, v := range group {
			out[v] = true
		}
	}
	return out, nil
}

// builds returns the builds of game, newest first as Fill sorts them.
func (l paper) builds(ctx context.Context, game string) ([]fillBuild, error) {
	var builds []fillBuild
	err := l.c.JSON(ctx, l.versionURL(game)+"/builds", &builds)
	return builds, err
}

// newest returns the build of ch to install: the newest stable one, or with
// Unstable, if there is none, the newest BETA one. found is false if there is
// none.
func newest(builds []fillBuild, ch Channel) (b fillBuild, found bool) {
	channels := []string{paperStable}
	if ch == Unstable {
		channels = append(channels, paperBeta)
	}
	for _, c := range channels {
		for _, b := range builds {
			if b.Channel == c {
				return b, true
			}
		}
	}
	return b, false
}

// releases returns, newest first, the game versions of ch that Mojang has
// published and Paper lists with the same name, but none that could not be
// installed. Their builds are not looked at.
func (l paper) releases(ctx context.Context, ch Channel) ([]mojangVersion, error) {
	listed, err := l.listed(ctx)
	if err != nil {
		return nil, err
	}
	versions, err := l.c.mojangVersions(ctx)
	if err != nil {
		return nil, err
	}
	var out []mojangVersion
	for _, v := range versions {
		if offered(v, ch) && listed[v.ID] && instance.ValidVersion(v.ID) {
			out = append(out, v)
		}
	}
	return out, nil
}

// maxParallel bounds the lists of builds that Versions asks for at once.
const maxParallel = 6

// Versions returns the releases of Mojang that Paper has a stable build for,
// newest first. With Unstable, also Mojang's snapshots, and the versions that
// only have BETA builds. A version whose builds cannot be read is left out, and
// noted with Client.Logf, once a newer version is in the list. Before that it
// may be the newest, which a setup takes by default, so Versions fails with its
// error.
func (l paper) Versions(ctx context.Context, ch Channel) ([]string, error) {
	releases, err := l.releases(ctx, ch)
	if err != nil {
		return nil, err
	}
	has := make([]bool, len(releases)) // a build of ch
	errs := make([]error, len(releases))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxParallel)
	for i, v := range releases {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if ctx.Err() == nil {
				var builds []fillBuild
				builds, errs[i] = l.builds(ctx, v.ID)
				_, has[i] = newest(builds, ch)
			}
		})
	}
	wg.Wait()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var out []string
	for i, v := range releases {
		switch {
		case errs[i] != nil && len(out) == 0:
			return nil, errs[i]
		case errs[i] != nil:
			if l.c.Logf != nil {
				l.c.Logf("Paper %s is not offered: %v", v.ID, errs[i])
			}
		case has[i]:
			out = append(out, v.ID)
		}
	}
	if len(out) == 0 {
		return nil, fail("paper.no_game")
	}
	return out, nil
}

// Resolve finds the build of Paper to install for game (see newest), with the
// SHA-256 and size that Fill gives for it, and Mojang's jar of game, with its
// SHA-1, so that Paper does not have to download it.
func (l paper) Resolve(ctx context.Context, game string, ch Channel) (Release, error) {
	return l.resolve(ctx, game, ch, ch)
}

// resolve is Resolve with game of ch and a build of builds.
func (l paper) resolve(ctx context.Context, game string, ch, builds Channel) (Release, error) {
	if !instance.ValidVersion(game) {
		return Release{}, fail("loader.bad_version", game)
	}
	releases, err := l.releases(ctx, Unstable)
	if err != nil {
		return Release{}, err
	}
	i := slices.IndexFunc(releases, func(v mojangVersion) bool { return v.ID == game })
	if i < 0 {
		return Release{}, fail("paper.unknown_version", game)
	}
	if !offered(releases[i], ch) {
		return Release{}, fail("loader.unstable", game)
	}
	list, err := l.builds(ctx, game)
	if err != nil {
		return Release{}, err
	}
	b, found := newest(list, builds)
	if _, beta := newest(list, Unstable); !found && beta {
		return Release{}, fail("paper.only_beta", game)
	}
	if !found {
		return Release{}, fail("paper.no_stable", game)
	}
	d, ok := b.Downloads["server:default"]
	if !ok || b.ID <= 0 {
		return Release{}, fail("loader.bad_release", game)
	}
	if err := fetch.CheckURL(d.URL); err != nil {
		return Release{}, err
	}
	if !checksum.Valid("sha256", d.Checksums.SHA256) || d.Size <= 0 || d.Size > maxGameJar {
		return Release{}, fail("loader.bad_release", game)
	}
	var doc struct {
		Version struct {
			Java struct {
				Version struct {
					Minimum int `json:"minimum"`
				} `json:"version"`
			} `json:"java"`
		} `json:"version"`
	}
	if err := l.c.JSON(ctx, l.versionURL(game), &doc); err != nil {
		return Release{}, err
	}
	s, err := l.c.versionServer(ctx, releases[i])
	if err != nil {
		return Release{}, err
	}
	m := instance.Manifest{Loader: "paper", GameVersion: game}
	return Release{
		Loader: "paper", Game: game, Build: strconv.Itoa(b.ID),
		JavaMajor: max(s.JavaMajor, doc.Version.Java.Version.Minimum),
		Unstable:  releases[i].Type == mojangSnapshot || b.Channel == paperBeta,
		Files: []File{
			{URL: d.URL, Path: instance.LaunchJar(m), Size: d.Size, Hash: "sha256", Sum: d.Checksums.SHA256},
			{URL: s.URL, Path: filepath.ToSlash(instance.GameJar("", m)), Size: s.Size, Hash: "sha1", Sum: s.SHA1, Game: true},
		},
	}, nil
}

// update resolves the game of m if the build to install has a greater number
// than the installed one.
func (l paper) update(ctx context.Context, m instance.Manifest, ch Channel) (Release, bool, error) {
	r, err := l.Resolve(ctx, m.GameVersion, ch)
	if err != nil {
		return Release{}, false, err
	}
	i, err1 := strconv.Atoi(m.LoaderVersion)
	b, err2 := strconv.Atoi(r.Build)
	if err1 != nil || err2 != nil || b <= i {
		return Release{}, false, nil
	}
	return r, true, nil
}

func (paper) Manifest(r Release, sums map[string]string) instance.Manifest {
	m := instance.Manifest{Loader: "paper", GameVersion: r.Game, LoaderVersion: r.Build, JavaMajor: r.JavaMajor, Unstable: r.Unstable}
	m.LauncherSHA256 = sums[instance.LaunchJar(m)]
	m.GameJarSHA1 = sums[filepath.ToSlash(instance.GameJar("", m))]
	return m
}
