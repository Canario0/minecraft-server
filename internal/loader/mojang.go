// SPDX-License-Identifier: GPL-3.0-only

package loader

import (
	"context"
	"crypto/sha1"
	"encoding/hex"

	"github.com/Canario0/minecraft-server/internal/checksum"
	"github.com/Canario0/minecraft-server/internal/fetch"
)

// mojangServer is what Mojang says about the server of one game version.
type mojangServer struct {
	JavaMajor int
	URL, SHA1 string
	Size      int64
}

// mojangVersion is an entry of Mojang's version manifest.
type mojangVersion struct {
	ID, Type, URL, SHA1 string
}

// mojangVersions returns the entries of Mojang's version manifest, newest first
// as Mojang lists them.
func (c *Client) mojangVersions(ctx context.Context) ([]mojangVersion, error) {
	var manifest struct {
		Versions []mojangVersion `json:"versions"`
	}
	err := c.JSON(ctx, c.Piston+"/mc/game/version_manifest_v2.json", &manifest)
	return manifest.Versions, err
}

// mojang finds the server of game in Mojang's version manifest. found is false
// if Mojang does not list game.
func (c *Client) mojang(ctx context.Context, game string) (s mojangServer, found bool, err error) {
	versions, err := c.mojangVersions(ctx)
	if err != nil {
		return s, false, err
	}
	for _, v := range versions {
		if v.ID == game {
			s, err = c.versionServer(ctx, v)
			return s, err == nil, err
		}
	}
	return s, false, nil
}

// versionServer reads the version document of v, checked against the SHA-1 that
// the manifest gives for it.
func (c *Client) versionServer(ctx context.Context, v mojangVersion) (mojangServer, error) {
	if !checksum.Valid("sha1", v.SHA1) {
		return mojangServer{}, fail("loader.bad_manifest_sha1", v.ID)
	}
	data, err := c.Bytes(ctx, v.URL, fetch.MaxJSON)
	if err != nil {
		return mojangServer{}, err
	}
	if sha1Hex(data) != v.SHA1 {
		return mojangServer{}, fail("fetch.checksum", v.URL)
	}
	return serverOf(v.ID, v.URL, data)
}

// serverOf reads the server download of the version document of game.
func serverOf(game, docURL string, data []byte) (mojangServer, error) {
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
	if err := fetch.Decode(docURL, data, &doc); err != nil {
		return mojangServer{}, err
	}
	d := doc.Downloads.Server
	s := mojangServer{JavaMajor: doc.JavaVersion.MajorVersion, URL: d.URL, SHA1: d.SHA1, Size: d.Size}
	if s.URL == "" { // some old versions were only for players
		return mojangServer{}, fail("loader.no_server", game)
	}
	if err := fetch.CheckURL(s.URL); err != nil {
		return mojangServer{}, err
	}
	if !checksum.Valid("sha1", s.SHA1) || s.Size <= 0 || s.Size > maxGameJar || s.JavaMajor <= 0 {
		return mojangServer{}, fail("loader.bad_version_doc", docURL)
	}
	return s, nil
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}
