// Package fabric resolves and installs a Fabric server for an exact game
// version.
package fabric

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// Client talks to Fabric's meta API and to Mojang's piston API.
type Client struct {
	MetaURL, PistonURL string
	HTTP               *http.Client
	// Version goes in the User-Agent: mcsctl/<Version>. Empty means "dev".
	Version string
	// IdleTimeout is how long a request may go without receiving data. There is
	// no limit on the total time, so a slow link still works. Zero means 30s.
	IdleTimeout time.Duration
}

// NewClient returns a Client for the real services.
func NewClient() *Client {
	return &Client{
		MetaURL: "https://meta.fabricmc.net/v2", PistonURL: "https://piston-meta.mojang.com",
		HTTP: &http.Client{}, IdleTimeout: defaultIdle,
	}
}

// Release is what Resolve found for one game version.
type Release struct {
	Game, Loader, Installer string
	JavaMajor               int
	ServerURL, ServerSHA1   string
	// ServerSize is the size of the game jar that Mojang declares; Install
	// downloads no more than that.
	ServerSize int64
}

// Error is a problem with a translatable description.
type Error struct {
	Msg i18n.Message
	Err error
}

func (e *Error) Error() string         { return i18n.New("en").M(e.Msg) }
func (e *Error) Unwrap() error         { return e.Err }
func (e *Error) Message() i18n.Message { return e.Msg }

func msg(key string, args ...string) i18n.Message { return i18n.Message{Key: key, Args: args} }

func fail(key string, args ...string) error { return &Error{Msg: msg(key, args...)} }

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

func (c *Client) fabricVersions(ctx context.Context, kind string) ([]fabricVersion, error) {
	var list []fabricVersion
	err := c.getJSON(ctx, c.MetaURL+"/versions/"+kind, &list)
	return list, err
}

// Latest returns the newest stable game version that Fabric supports.
func (c *Client) Latest(ctx context.Context) (string, error) {
	games, err := c.fabricVersions(ctx, "game")
	if err != nil {
		return "", err
	}
	v, ok := newestStable(games)
	if !ok || !instance.ValidVersion(v) {
		return "", fail("fabric.no_game")
	}
	return v, nil
}

var sha1Re = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Resolve finds what installing exactly game takes. It never substitutes
// another version: if Fabric or Mojang does not know game, it fails.
func (c *Client) Resolve(ctx context.Context, game string) (Release, error) {
	if !instance.ValidVersion(game) {
		return Release{}, fail("fabric.bad_version", game)
	}
	games, err := c.fabricVersions(ctx, "game")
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
	r := Release{Game: game}
	for _, kind := range []string{"loader", "installer"} {
		list, err := c.fabricVersions(ctx, kind)
		if err != nil {
			return Release{}, err
		}
		v, ok := newestStable(list)
		if !ok {
			return Release{}, fail("fabric.no_stable", kind)
		}
		if !instance.ValidVersion(v) {
			return Release{}, fail("fabric.bad_version", v)
		}
		if kind == "loader" {
			r.Loader = v
		} else {
			r.Installer = v
		}
	}
	return r, c.resolveMojang(ctx, &r)
}

func (c *Client) resolveMojang(ctx context.Context, r *Release) error {
	manifestURL := c.PistonURL + "/mc/game/version_manifest_v2.json"
	var manifest struct {
		Versions []struct {
			ID, URL, SHA1 string
		} `json:"versions"`
	}
	if err := c.getJSON(ctx, manifestURL, &manifest); err != nil {
		return err
	}
	for _, v := range manifest.Versions {
		if v.ID != r.Game {
			continue
		}
		if !sha1Re.MatchString(v.SHA1) {
			return fail("fabric.bad_response", manifestURL, "sha1 of "+r.Game)
		}
		data, err := c.readAll(ctx, v.URL, maxJSON)
		if err != nil {
			return err
		}
		if sha1Hex(data) != v.SHA1 {
			return fail("fabric.checksum", v.URL)
		}
		return r.fromVersionDoc(v.URL, data)
	}
	return fail("fabric.unknown_version", r.Game)
}

func (r *Release) fromVersionDoc(docURL string, data []byte) error {
	var doc struct {
		JavaVersion struct {
			MajorVersion int `json:"majorVersion"`
		} `json:"javaVersion"`
		Downloads struct {
			Server struct {
				URL  string `json:"url"`
				SHA1 string `json:"sha1"`
				Size int64  `json:"size"`
			} `json:"server"`
		} `json:"downloads"`
	}
	if err := decode(docURL, data, &doc); err != nil {
		return err
	}
	s := doc.Downloads.Server
	r.JavaMajor, r.ServerURL, r.ServerSHA1, r.ServerSize = doc.JavaVersion.MajorVersion, s.URL, s.SHA1, s.Size
	if err := r.validate(); err != nil {
		var te *Error
		if errors.As(err, &te) && te.Msg.Key == "fabric.insecure_url" {
			return err
		}
		return fail("fabric.bad_response", docURL, "downloads.server")
	}
	return nil
}

// validate checks everything that ends up in a path or a URL, and what bounds
// the download.
func (r Release) validate() error {
	for _, v := range []string{r.Game, r.Loader, r.Installer} {
		if !instance.ValidVersion(v) {
			return fail("fabric.bad_version", v)
		}
	}
	if err := checkURL(r.ServerURL); err != nil {
		return err
	}
	if !sha1Re.MatchString(r.ServerSHA1) || r.ServerSize <= 0 || r.ServerSize > maxGameJar || r.JavaMajor <= 0 {
		return fail("fabric.bad_release", r.Game)
	}
	return nil
}

// Install puts a Fabric server of release r in dir, which must be empty or not
// exist, and returns its manifest. instance.Check passes on the result.
//
// It writes eula.txt with eula=true: the caller must call Install only after
// the person accepted Mojang's EULA.
//
// Everything is downloaded and verified in dir/.mcsctl and moved into place at
// the end, with the manifest last, so a directory with a manifest is a finished
// server. On error or cancellation Install removes what it created. A previous
// run that was killed may have left files in .mcsctl; they are discarded. If it
// was killed after moving files into place, dir is not empty and Install
// refuses with instance.ErrNotEmpty.
//
// progress, which may be nil, receives i18n keys describing each step.
func (c *Client) Install(ctx context.Context, dir string, r Release, progress func(step string)) (m instance.Manifest, err error) {
	if err := r.validate(); err != nil {
		return m, err
	}
	step := func(key string) {
		if progress != nil {
			progress(key)
		}
	}
	undo, err := prepare(dir)
	if err != nil {
		return m, err
	}
	defer func() {
		if err != nil {
			undo()
		}
	}()
	stage := filepath.Join(dir, ".mcsctl", "stage")
	defer os.RemoveAll(filepath.Join(dir, ".mcsctl"))
	if err := os.MkdirAll(filepath.Join(stage, ".fabric", "server"), 0o755); err != nil {
		return m, ioErr(stage, err)
	}

	step("fabric.step.launcher")
	launcherURL := c.MetaURL + "/versions/loader/" + url.PathEscape(r.Game) + "/" + url.PathEscape(r.Loader) +
		"/" + url.PathEscape(r.Installer) + "/server/jar"
	launcherSum, err := c.download(ctx, launcherURL, filepath.Join(stage, "fabric-server-launch.jar"), maxLauncher, 0, newSHA256(), "")
	if err != nil {
		return m, err
	}
	step("fabric.step.game")
	m = instance.Manifest{
		Loader: "fabric", GameVersion: r.Game, LoaderVersion: r.Loader, JavaMajor: r.JavaMajor,
		LauncherSHA256: launcherSum, GameJarSHA1: r.ServerSHA1,
	}
	if _, err := c.download(ctx, r.ServerURL, instance.GameJar(stage, m), r.ServerSize, r.ServerSize, newSHA1(), r.ServerSHA1); err != nil {
		return m, err
	}

	step("fabric.step.verify")
	if err := os.WriteFile(filepath.Join(stage, "eula.txt"), []byte("eula=true\n"), 0o644); err != nil {
		return m, ioErr(stage, err)
	}
	if err := instance.WriteManifest(stage, m); err != nil {
		return m, err
	}
	if err := instance.Check(stage); err != nil {
		return m, err
	}
	if err := ctx.Err(); err != nil {
		return m, err
	}

	step("fabric.step.install")
	return m, moveIn(stage, dir)
}

// prepare makes sure dir exists and is empty, apart from .mcsctl, and returns
// what removes what it created.
func prepare(dir string) (undo func(), err error) {
	entries, err := os.ReadDir(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		// remember the topmost directory that is missing
		top := dir
		for parent := filepath.Dir(top); ; parent = filepath.Dir(parent) {
			if _, err := os.Lstat(parent); err == nil || filepath.Dir(parent) == parent {
				break
			}
			top = parent
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			os.RemoveAll(top)
			return nil, ioErr(dir, err)
		}
		return func() { os.RemoveAll(top) }, nil
	case err != nil:
		return nil, ioErr(dir, err)
	}
	for _, e := range entries {
		// Leftovers of a killed run do not count, but a file of that name does.
		if e.Name() == ".mcsctl" && e.Type().IsDir() {
			continue
		}
		return nil, &Error{Msg: msg("fabric.not_empty", dir), Err: instance.ErrNotEmpty}
	}
	os.RemoveAll(filepath.Join(dir, ".mcsctl"))
	return func() {
		// dir was empty, so anything of these names was put there by moveIn.
		for _, rel := range moved {
			os.RemoveAll(filepath.Join(dir, rel))
		}
	}, nil
}

// moved lists what Install puts in dir, the manifest last.
var moved = []string{"fabric-server-launch.jar", ".fabric", "eula.txt", "mcsctl.json"}

// moveIn moves the staged files into dir, the manifest last.
func moveIn(stage, dir string) error {
	for _, rel := range moved {
		if err := os.Rename(filepath.Join(stage, rel), filepath.Join(dir, rel)); err != nil {
			return ioErr(filepath.Join(dir, rel), err)
		}
	}
	return nil
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}
