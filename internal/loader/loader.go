// SPDX-License-Identifier: GPL-3.0-only

// Package loader finds the server versions of each loader and installs a server
// of an exact game version.
package loader

import (
	"context"
	"net/http"

	"github.com/Canario0/minecraft-server/internal/fetch"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/instance"
)

// File is one file of a server, and where it comes from.
type File struct {
	URL  string
	Path string // inside the server folder, with slashes
	Size int64  // exact, when the source declares it; 0 if not
	Max  int64  // the most to download when Size is 0
	Hash string // "sha1" or "sha256"
	Sum  string // expected; empty: HTTPS only, and the sum is recorded
	Game bool   // Mojang's server jar, the game itself, not the loader's own
}

// Release is what installing one game version with one loader takes.
type Release struct {
	Loader    string // "fabric", "paper", "vanilla"
	Game      string
	Build     string // Fabric loader version, Paper build, "" for Vanilla
	JavaMajor int
	Files     []File
	// Unstable is for a test version of the game, or a test build of the loader.
	Unstable bool
	// Install, if any, goes into the manifest, to tell this install from others.
	Install string
}

// Channel says which versions a loader offers.
type Channel int

const (
	// Stable is only what is meant for servers.
	Stable Channel = iota
	// Unstable adds the test versions: Mojang's snapshots, which include its
	// pre-releases and release candidates, the game versions that Fabric does
	// not call stable, and Paper's BETA builds. Never Paper's ALPHA ones.
	Unstable
)

// Loader is a kind of server.
type Loader interface {
	Name() string
	// Versions returns the game versions of ch, newest first. It fails rather
	// than return none.
	Versions(ctx context.Context, ch Channel) ([]string, error)
	// Resolve finds what installing exactly game takes. It never substitutes
	// another version: if the sources do not know game, it fails. A test version
	// needs Unstable: with Stable it fails, saying so.
	Resolve(ctx context.Context, game string, ch Channel) (Release, error)
	// Manifest returns the manifest of an install of r. sums has the hex digest
	// of each file, by File.Path.
	Manifest(r Release, sums map[string]string) instance.Manifest
	// AddonsDir is the folder of the mods or plugins, "" if there are none.
	AddonsDir() string
}

// Client talks to the services that the loaders download from.
type Client struct {
	// FabricMeta is Fabric's meta API, Piston is Mojang's and Fill is Paper's.
	FabricMeta, Piston, Fill string
	// Logf, if set, notes what goes wrong without making a call fail.
	Logf func(format string, args ...any)
	fetch.Client
}

// NewClient returns a Client for the real services. version goes in the
// User-Agent.
func NewClient(version string) *Client {
	return &Client{
		FabricMeta: "https://meta.fabricmc.net/v2", Piston: "https://piston-meta.mojang.com",
		Fill: "https://fill.papermc.io", Client: fetch.Client{HTTP: &http.Client{}, Version: version, IdleTimeout: fetch.DefaultIdle},
	}
}

// loaders are the loaders there are, in the order that they are offered.
var loaders = []struct {
	name string
	new  func(*Client) Loader
}{
	{"fabric", func(c *Client) Loader { return fabric{c} }},
	{"paper", func(c *Client) Loader { return paper{c} }},
	{"vanilla", func(c *Client) Loader { return vanilla{c} }},
}

// Names returns the loaders there are, in the order that they are offered.
func (c *Client) Names() []string {
	names := make([]string, len(loaders))
	for i, l := range loaders {
		names[i] = l.name
	}
	return names
}

// Get returns the loader called name. The error is an *i18n.Error.
func (c *Client) Get(name string) (Loader, error) {
	for _, l := range loaders {
		if l.name == name {
			return l.new(c), nil
		}
	}
	return nil, fail("loader.unknown", name)
}

func fail(key string, args ...string) error { return i18n.NewError(nil, key, args...) }

const (
	// maxLauncher is far above the real launcher, which is a few hundred KiB.
	maxLauncher = 64 << 20
	// maxGameJar bounds the size that a version document may declare.
	maxGameJar = 1 << 30
)

// ioErr says that the local file path could not be used.
func ioErr(path string, err error) error {
	return i18n.NewError(err, "loader.io", path, i18n.Reason(err))
}
