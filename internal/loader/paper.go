package loader

import (
	"context"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"sync"

	"github.com/Canario0/minecraft-server/internal/instance"
)

// paper is the Paper server: paper.jar, which Java runs, patches Mojang's jar of
// its game version, which it looks for in its cache before downloading it.
type paper struct{ c *Client }

func (paper) Name() string      { return "paper" }
func (paper) AddonsDir() string { return "plugins" }

// paperStable is the channel of the builds that Paper recommends for servers,
// unlike ALPHA and BETA.
const paperStable = "STABLE"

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
	if err := l.c.getJSON(ctx, l.c.Fill+"/v3/projects/paper", &project); err != nil {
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

// newestStable returns the first stable build of game, the newest as Fill sorts
// them. found is false if there is none.
func (l paper) newestStable(ctx context.Context, game string) (b fillBuild, found bool, err error) {
	var builds []fillBuild
	if err := l.c.getJSON(ctx, l.versionURL(game)+"/builds", &builds); err != nil {
		return b, false, err
	}
	for _, b := range builds {
		if b.Channel == paperStable {
			return b, true, nil
		}
	}
	return b, false, nil
}

// releases returns, newest first, the game versions that Mojang has released
// and Paper lists, but none that could not be installed. Their builds are not
// looked at.
func (l paper) releases(ctx context.Context) ([]mojangVersion, error) {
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
		if v.Type == mojangRelease && listed[v.ID] && instance.ValidVersion(v.ID) {
			out = append(out, v)
		}
	}
	return out, nil
}

// maxParallel bounds the lists of builds that Versions asks for at once.
const maxParallel = 6

// Versions returns the releases of Mojang that Paper has a stable build for,
// newest first. A version whose builds cannot be read is left out, and noted
// with Client.Logf, once a newer version is in the list. Before that it may be
// the newest, which a setup takes by default, so Versions fails with its error.
func (l paper) Versions(ctx context.Context) ([]string, error) {
	releases, err := l.releases(ctx)
	if err != nil {
		return nil, err
	}
	stable := make([]bool, len(releases))
	errs := make([]error, len(releases))
	var wg sync.WaitGroup
	slots := make(chan struct{}, maxParallel)
	for i, v := range releases {
		wg.Go(func() {
			slots <- struct{}{}
			defer func() { <-slots }()
			if ctx.Err() == nil {
				_, stable[i], errs[i] = l.newestStable(ctx, v.ID)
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
		case stable[i]:
			out = append(out, v.ID)
		}
	}
	if len(out) == 0 {
		return nil, fail("paper.no_game")
	}
	return out, nil
}

// Resolve finds the newest stable build of Paper for the release game, with the
// SHA-256 and size that Fill gives for it, and Mojang's jar of game, with its
// SHA-1, so that Paper does not have to download it.
func (l paper) Resolve(ctx context.Context, game string) (Release, error) {
	if !instance.ValidVersion(game) {
		return Release{}, fail("loader.bad_version", game)
	}
	releases, err := l.releases(ctx)
	if err != nil {
		return Release{}, err
	}
	i := slices.IndexFunc(releases, func(v mojangVersion) bool { return v.ID == game })
	if i < 0 {
		return Release{}, fail("paper.unknown_version", game)
	}
	b, found, err := l.newestStable(ctx, game)
	if err != nil {
		return Release{}, err
	}
	if !found {
		return Release{}, fail("paper.no_stable", game)
	}
	d, ok := b.Downloads["server:default"]
	if !ok || b.ID <= 0 {
		return Release{}, fail("loader.bad_release", game)
	}
	if err := checkURL(d.URL); err != nil {
		return Release{}, err
	}
	if !sha256Re.MatchString(d.Checksums.SHA256) || d.Size <= 0 || d.Size > maxGameJar {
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
	if err := l.c.getJSON(ctx, l.versionURL(game), &doc); err != nil {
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
		Files: []File{
			{URL: d.URL, Path: instance.LaunchJar(m), Size: d.Size, Hash: "sha256", Sum: d.Checksums.SHA256},
			{URL: s.URL, Path: filepath.ToSlash(instance.GameJar("", m)), Size: s.Size, Hash: "sha1", Sum: s.SHA1, Game: true},
		},
	}, nil
}

func (paper) Manifest(r Release, sums map[string]string) instance.Manifest {
	m := instance.Manifest{Loader: "paper", GameVersion: r.Game, LoaderVersion: r.Build, JavaMajor: r.JavaMajor}
	m.LauncherSHA256 = sums[instance.LaunchJar(m)]
	m.GameJarSHA1 = sums[filepath.ToSlash(instance.GameJar("", m))]
	return m
}
