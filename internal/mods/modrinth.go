// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"context"
	"crypto/sha512"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Canario0/minecraft-server/internal/checksum"
	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
)

// API is the address of Modrinth's API.
const API = "https://api.modrinth.com/v2"

// batch is how many hashes or ids go in one request.
const batch = 100

var validID = regexp.MustCompile(`^[0-9A-Za-z]{1,32}$`)

// Version is a version of a project on Modrinth.
type Version struct {
	ID, Project, Number, Type string
	Published                 time.Time
	Games, Loaders            []string
	Files                     []File
	Deps                      []Dep
	BadFile                   bool // its primary file cannot be downloaded and placed safely
}

// File is a file of a version.
type File struct {
	URL, Name, SHA512 string
	Size              int64
	Primary           bool
}

// Dep is a project that a version needs, or cannot be with; Version may be empty.
type Dep struct {
	Project, Version       string
	Required, Incompatible bool
}

// Project is a project on Modrinth.
type Project struct {
	ID    string `json:"id"`
	Title string `json:"title"`
}

// Primary is the file marked primary, or else the first.
func (v Version) Primary() (File, bool) {
	if i := slices.IndexFunc(v.Files, func(f File) bool { return f.Primary }); i >= 0 {
		return v.Files[i], true
	}
	if len(v.Files) > 0 {
		return v.Files[0], true
	}
	return File{}, false
}

// Loaders are the Modrinth loaders whose jars run on loader; nil for none.
func Loaders(loader string) []string {
	switch loader {
	case "fabric":
		return []string{"fabric"}
	case "paper":
		return []string{"paper", "spigot", "bukkit"}
	}
	return nil
}

// safeName reports whether name is that of a .jar in a folder, without separators, ".."
// or characters that are not seen, and neither hidden nor like an option.
func safeName(name string) bool {
	return len(name) <= 200 && strings.HasSuffix(name, ".jar") && logs.Sanitize(name) == name &&
		!strings.HasPrefix(name, ".") && !strings.HasPrefix(name, "-") && !strings.Contains(name, "..") &&
		!strings.ContainsFunc(name, func(r rune) bool { return r == '/' || r == '\\' || !unicode.IsPrint(r) })
}

// usable reports whether f can be downloaded and placed in a folder safely; a
// plain http URL only when the API is one too, the local fake.
func (c *Client) usable(f File) bool {
	return safeName(f.Name) && checksum.Valid("sha512", f.SHA512) && fetch.CheckURL(f.URL) == nil &&
		(strings.HasPrefix(f.URL, "https://") || c.local()) &&
		f.Size > 0 && f.Size <= MaxJarSize
}

func (c *Client) local() bool {
	return strings.HasPrefix(c.API, "http://") && fetch.CheckURL(c.API) == nil
}

// wireVersion is a version as Modrinth sends it.
type wireVersion struct {
	ID        string   `json:"id"`
	Project   string   `json:"project_id"`
	Number    string   `json:"version_number"`
	Type      string   `json:"version_type"`
	Published string   `json:"date_published"`
	Games     []string `json:"game_versions"`
	Loaders   []string `json:"loaders"`
	Files     []struct {
		URL     string `json:"url"`
		Name    string `json:"filename"`
		Size    int64  `json:"size"`
		Primary bool   `json:"primary"`
		Hashes  struct {
			SHA512 string `json:"sha512"`
		} `json:"hashes"`
	} `json:"files"`
	Deps []struct {
		Project string `json:"project_id"`
		Version string `json:"version_id"`
		Type    string `json:"dependency_type"`
	} `json:"dependencies"`
}

// version reads one version that Modrinth sent; it is false unless the version
// is whole. One whose file cannot be used is marked, so that it does not pass for missing.
func (c *Client) version(raw json.RawMessage) (Version, bool) {
	var w wireVersion
	if json.Unmarshal(raw, &w) != nil {
		return Version{}, false
	}
	published, err := time.Parse(time.RFC3339, w.Published)
	if err != nil || !validID.MatchString(w.ID) || !validID.MatchString(w.Project) {
		return Version{}, false
	}
	v := Version{ID: w.ID, Project: w.Project, Number: w.Number, Type: w.Type, Published: published, Games: w.Games, Loaders: w.Loaders}
	for _, f := range w.Files {
		v.Files = append(v.Files, File{URL: f.URL, Name: f.Name, SHA512: f.Hashes.SHA512, Size: f.Size, Primary: f.Primary})
	}
	for _, d := range w.Deps {
		dep := Dep{Project: id(d.Project), Version: id(d.Version), Required: d.Type == "required", Incompatible: d.Type == "incompatible"}
		if dep.Project != "" || dep.Version != "" {
			v.Deps = append(v.Deps, dep)
		}
	}
	f, ok := v.Primary()
	v.BadFile = !c.usable(f)
	return v, ok
}

// id is s if it is a Modrinth id, else empty.
func id(s string) string {
	if validID.MatchString(s) {
		return s
	}
	return ""
}

// fits reports whether v is for game, one of loaders and a channel of unstable.
func fits(v Version, loaders []string, game string, unstable bool) bool {
	return slices.Contains(v.Games, game) && slices.Contains(types(unstable), v.Type) &&
		slices.ContainsFunc(v.Loaders, func(l string) bool { return slices.Contains(loaders, l) })
}

// Client asks Modrinth's API at API.
type Client struct {
	fetch.Client
	API string
}

// NewClient is a client of the real Modrinth; version goes in the User-Agent.
func NewClient(version string) *Client {
	return &Client{Client: fetch.Client{Version: version}, API: API}
}

func types(unstable bool) []string {
	if unstable {
		return []string{"release", "beta"}
	}
	return []string{"release"}
}

// Identify finds the versions whose files have the SHA-512 hashes, by hash.
func (c *Client) Identify(ctx context.Context, hashes []string) (map[string]Version, error) {
	return c.byHash(ctx, "/version_files", hashes, nil, func(h string, v Version) bool {
		return slices.ContainsFunc(v.Files, func(f File) bool { return f.SHA512 == h })
	})
}

// Latest finds the newest version for loader and game of the projects of the
// hashes, by hash; unstable takes betas too.
func (c *Client) Latest(ctx context.Context, hashes []string, loader, game string, unstable bool) (map[string]Version, error) {
	loaders := Loaders(loader)
	if loaders == nil {
		return map[string]Version{}, nil
	}
	filters := map[string]any{"loaders": loaders, "game_versions": []string{game}, "version_types": types(unstable)}
	return c.byHash(ctx, "/version_files/update", hashes, filters, func(_ string, v Version) bool {
		return fits(v, loaders, game, unstable)
	})
}

// byHash posts the valid hashes to path in batches, with filters, and keeps the
// whole versions of the hashes asked for that keep accepts.
func (c *Client) byHash(ctx context.Context, path string, hashes []string, filters map[string]any, keep func(string, Version) bool) (map[string]Version, error) {
	hashes = slices.DeleteFunc(slices.Clone(hashes), func(h string) bool { return !checksum.Valid("sha512", h) })
	out := map[string]Version{}
	for part := range slices.Chunk(hashes, batch) {
		req := map[string]any{"hashes": part, "algorithm": "sha512"}
		for k, v := range filters {
			req[k] = v
		}
		var answer map[string]json.RawMessage
		if err := c.PostJSON(ctx, c.API+path, req, &answer); err != nil {
			return nil, err
		}
		for _, h := range part {
			if v, ok := c.version(answer[h]); ok && keep(h, v) {
				out[h] = v
			}
		}
	}
	return out, nil
}

// Projects finds the projects with ids, by id.
func (c *Client) Projects(ctx context.Context, ids []string) (map[string]Project, error) {
	ids = slices.DeleteFunc(slices.Clone(ids), func(id string) bool { return !validID.MatchString(id) })
	out := map[string]Project{}
	for part := range slices.Chunk(ids, batch) {
		var answer []json.RawMessage
		if err := c.JSON(ctx, c.API+"/projects?ids="+url.QueryEscape(jsonList(part)), &answer); err != nil {
			return nil, err
		}
		for _, raw := range answer {
			var p Project
			if json.Unmarshal(raw, &p) == nil && slices.Contains(part, p.ID) {
				out[p.ID] = p
			}
		}
	}
	return out, nil
}

// ProjectLatest finds the newest version of project for loader and game, one whose
// file can be used if there is any; unstable takes betas too.
func (c *Client) ProjectLatest(ctx context.Context, project, loader, game string, unstable bool) (Version, bool, error) {
	loaders := Loaders(loader)
	if loaders == nil || !validID.MatchString(project) {
		return Version{}, false, nil
	}
	versions, err := c.projectVersions(ctx, project, url.Values{"loaders": {jsonList(loaders)}, "game_versions": {jsonList([]string{game})}})
	if err != nil {
		return Version{}, false, err
	}
	var best Version
	found := false
	for _, v := range versions {
		if !fits(v, loaders, game, unstable) {
			continue
		}
		if !found || best.BadFile && !v.BadFile || best.BadFile == v.BadFile && v.Published.After(best.Published) {
			best, found = v, true
		}
	}
	return best, found, nil
}

// maxVersions is how many versions of a project are read.
const maxVersions = 5000

// ProjectVersions are the versions of project for loader, for any game.
func (c *Client) ProjectVersions(ctx context.Context, project, loader string) ([]Version, error) {
	loaders := Loaders(loader)
	if loaders == nil || !validID.MatchString(project) {
		return nil, nil
	}
	versions, err := c.projectVersions(ctx, project, url.Values{"loaders": {jsonList(loaders)}})
	return slices.DeleteFunc(versions, func(v Version) bool {
		return !slices.ContainsFunc(v.Loaders, func(l string) bool { return slices.Contains(loaders, l) })
	}), err
}

// projectVersions are the whole versions of project that Modrinth gives with query, the
// first maxVersions of its answer.
func (c *Client) projectVersions(ctx context.Context, project string, query url.Values) ([]Version, error) {
	query.Set("include_changelog", "false")
	var answer []json.RawMessage
	if err := c.JSON(ctx, c.API+"/project/"+project+"/version?"+query.Encode(), &answer); err != nil {
		return nil, err
	}
	var out []Version
	for _, raw := range answer[:min(len(answer), maxVersions)] {
		if v, ok := c.version(raw); ok && v.Project == project {
			out = append(out, v)
		}
	}
	return out, nil
}

// Support is a game that a mod has a version for, and the number of the newest; Beta if
// there are only test ones.
type Support struct {
	Game, Number string
	Beta         bool
}

// MaxGames is how many games Supports gives.
const MaxGames = 500

// Supports is, for each game that versions are for, the newest of them, a release before a
// test one. The games go in the order of games, newest first, and then the rest, newest
// first if their numbers can be read; only the first MaxGames, and more says if there were
// others. A game, number or kind that cannot be read is left out.
func Supports(versions []Version, games []string) (out []Support, more bool) {
	best := map[string]Version{}
	var seen []string
	for _, v := range versions {
		if !slices.Contains([]string{"release", "beta", "alpha"}, v.Type) || !shown(v.Number) {
			continue
		}
		for _, g := range v.Games {
			b, ok := best[g]
			switch {
			case !shown(g):
			case !ok:
				best[g] = v
				seen = append(seen, g)
			case (v.Type == "release") != (b.Type == "release"):
				if v.Type == "release" {
					best[g] = v
				}
			case v.Published.After(b.Published):
				best[g] = v
			}
		}
	}
	listed := map[string]int{}
	for i, g := range slices.Backward(games) {
		listed[g] = i
	}
	type place struct {
		listed   int // in games, or -1
		n        semver
		readable bool
	}
	at := map[string]place{}
	for _, g := range seen {
		p := place{listed: -1}
		if i, ok := listed[g]; ok {
			p.listed = i
		} else {
			p.n, p.readable = semverOf(g)
		}
		at[g] = p
	}
	// seen is in Modrinth's order, which a stable sort keeps for the games it cannot order.
	slices.SortStableFunc(seen, func(x, y string) int {
		px, py := at[x], at[y]
		switch {
		case px.listed >= 0 && py.listed >= 0:
			return px.listed - py.listed
		case px.listed >= 0:
			return -1
		case py.listed >= 0:
			return 1
		case px.readable && py.readable:
			return py.n.compare(px.n)
		case px.readable:
			return -1
		case py.readable:
			return 1
		}
		return 0
	})
	more = len(seen) > MaxGames
	out = make([]Support, 0, min(len(seen), MaxGames))
	for _, g := range seen[:min(len(seen), MaxGames)] {
		out = append(out, Support{Game: g, Number: best[g].Number, Beta: best[g].Type != "release"})
	}
	return out, more
}

// GamesOf are the release games of v whose numbers can be read, newest first; only the
// newest state.MaxKnownGames.
func GamesOf(v Version) []string {
	type game struct {
		name string
		n    semver
	}
	var games []game
	for _, g := range v.Games {
		if n, ok := semverOf(g); ok && !n.test && shown(g) {
			games = append(games, game{g, n})
		}
	}
	slices.SortStableFunc(games, func(x, y game) int { return y.n.compare(x.n) })
	var out []string
	for _, g := range games[:min(len(games), state.MaxKnownGames)] {
		out = append(out, g.name)
	}
	return out
}

// shown reports whether s, from Modrinth, can be shown as it is.
func shown(s string) bool { return s != "" && len(s) <= 64 && logs.Sanitize(s) == s }

// Download saves f to path, a file that must not exist, checking its SHA-512.
// Nothing is left at path if it fails.
func (c *Client) Download(ctx context.Context, f File, path string) error {
	if !c.usable(f) {
		return i18n.NewError(nil, "mods.bad_answer", f.Name)
	}
	// It is downloaded into a folder of its own and linked into place, which
	// never replaces a file, so a failure removes only what this call made.
	ioErr := func(err error) error { return i18n.NewError(err, "fetch.io", path, i18n.Reason(err)) }
	tmp, err := os.MkdirTemp(filepath.Dir(path), ".download-")
	if err != nil {
		return ioErr(err)
	}
	defer os.RemoveAll(tmp)
	part := filepath.Join(tmp, f.Name)
	if _, err := c.Client.Download(ctx, f.URL, part, MaxJarSize, f.Size, sha512.New(), f.SHA512); err != nil {
		return err
	}
	if err := os.Link(part, path); err != nil {
		return ioErr(err)
	}
	return nil
}

func jsonList(s []string) string {
	data, _ := json.Marshal(s)
	return string(data)
}
