package loader

import (
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"errors"
	"hash"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/Canario0/minecraft-server/internal/instance"
)

var sha256Re = regexp.MustCompile(`^[0-9a-f]{64}$`)

// validate checks everything that ends up in a path or a URL, and what bounds
// the downloads.
func (r Release) validate() error {
	if !instance.ValidVersion(r.Game) {
		return fail("loader.bad_version", r.Game)
	}
	if r.Build != "" && !instance.ValidVersion(r.Build) {
		return fail("loader.bad_version", r.Build)
	}
	if r.JavaMajor <= 0 || len(r.Files) == 0 {
		return fail("loader.bad_release", r.Game)
	}
	paths := map[string]bool{}
	for _, f := range r.Files {
		if err := checkURL(f.URL); err != nil {
			return err
		}
		if !f.valid() || paths[f.Path] {
			return fail("loader.bad_release", r.Game)
		}
		paths[f.Path] = true
	}
	for p := range paths {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			if paths[dir] {
				return fail("loader.bad_release", r.Game)
			}
		}
	}
	return nil
}

func (f File) valid() bool {
	sumOK := false
	switch f.Hash {
	case "sha1":
		sumOK = f.Sum == "" || sha1Re.MatchString(f.Sum)
	case "sha256":
		sumOK = f.Sum == "" || sha256Re.MatchString(f.Sum)
	}
	sizeOK := f.Size > 0 && f.Size <= maxGameJar || f.Size == 0 && f.Max > 0 && f.Max <= maxGameJar
	return sumOK && sizeOK && safePath(f.Path)
}

// safePath reports whether p is a clean path inside the server folder that is
// none of the files that Install writes itself.
func safePath(p string) bool {
	if p == "" || path.Clean(p) != p || path.IsAbs(p) || strings.Contains(p, `\`) {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == ".." {
			return false
		}
	}
	first, _, _ := strings.Cut(p, "/")
	return first != ".mcsctl" && p != "mcsctl.json" && p != "eula.txt"
}

// downloadStep is the progress key for downloading f: Mojang's jar is the
// Minecraft server, anything else is the loader's own: Fabric's launcher or
// Paper's server.
func downloadStep(r Release, f File) string {
	switch {
	case f.Game:
		return "loader.step.game"
	case r.Loader == "paper":
		return "paper.step.server"
	}
	return r.Loader + ".step.launcher"
}

var hashes = map[string]func() hash.Hash{"sha1": sha1.New, "sha256": sha256.New}

// Install puts a server of release r, made by l, in dir, which must be empty or
// not exist, and returns its manifest. instance.Check passes on the result.
//
// It writes eula.txt with eula=true: the caller must call Install only after
// the person accepted Mojang's EULA.
//
// Install holds a lock on dir, so a second install in it fails with a message
// instead of interfering. Everything is downloaded and verified in dir/.mcsctl
// and then placed without replacing anything, the manifest last and after the
// rest is on disk. Where hard links do not work a kill can still leave a
// truncated manifest, so what tells a finished server is instance.Check. On
// error or cancellation Install removes exactly what it created, never anything
// else, and reports a failure to do so along with the error. Leftovers of a
// killed run in .mcsctl are discarded, and so are the files that it was placing,
// if they are still the ones of its stage and there is nothing else (see
// Interrupted). Anything else in dir makes Install refuse with
// instance.ErrNotEmpty.
//
// progress, which may be nil, receives i18n keys describing each step.
func (c *Client) Install(ctx context.Context, dir string, l Loader, r Release, progress func(key string)) (m instance.Manifest, err error) {
	if err := r.validate(); err != nil {
		return m, err
	}
	// The manifest that l writes would describe files that r does not have.
	if r.Loader != l.Name() {
		return m, fail("loader.bad_release", r.Game)
	}
	step := func(key string) {
		if progress != nil {
			progress(key)
		}
	}
	t, err := open(dir)
	if err != nil {
		return m, err
	}
	defer func() {
		if t.staged {
			// After the manifest is in place a leftover stage is harmless.
			if rmErr := os.RemoveAll(t.stage()); rmErr != nil && !t.done {
				err = errors.Join(err, ioErr(t.stage(), rmErr))
			}
		}
		if err != nil && !t.done {
			err = t.fail(err)
		}
		t.release()
	}()
	cleared, err := t.begin()
	if err != nil {
		return m, err
	}
	if cleared {
		step("loader.step.cleared")
	}
	stage := filepath.Join(t.stage(), "stage")
	if err := os.Mkdir(stage, 0o755); err != nil {
		return m, ioErr(stage, err)
	}

	sums := map[string]string{}
	var files []string
	for _, f := range r.Files {
		step(downloadStep(r, f))
		path := filepath.Join(stage, filepath.FromSlash(f.Path))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return m, ioErr(filepath.Dir(path), err)
		}
		max := f.Size
		if max == 0 {
			max = f.Max
		}
		sum, err := c.download(ctx, f.URL, path, max, f.Size, hashes[f.Hash](), f.Sum)
		if err != nil {
			return m, err
		}
		sums[f.Path] = sum
		files = append(files, f.Path)
	}
	m = l.Manifest(r, sums)
	m.Install = r.Install

	step("loader.step.verify")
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

	step("loader.step.install")
	return m, t.place(stage, append(files, "eula.txt"))
}
