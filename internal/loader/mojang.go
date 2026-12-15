package loader

import (
	"context"
	"crypto/sha1"
	"encoding/hex"
	"regexp"
)

var sha1Re = regexp.MustCompile(`^[0-9a-f]{40}$`)

// mojangServer is what Mojang says about the server of one game version.
type mojangServer struct {
	JavaMajor int
	URL, SHA1 string
	Size      int64
}

// mojang finds the server of game in Mojang's version manifest. found is false
// if Mojang does not list game.
func (c *Client) mojang(ctx context.Context, game string) (s mojangServer, found bool, err error) {
	manifestURL := c.Piston + "/mc/game/version_manifest_v2.json"
	var manifest struct {
		Versions []struct {
			ID, URL, SHA1 string
		} `json:"versions"`
	}
	if err := c.getJSON(ctx, manifestURL, &manifest); err != nil {
		return s, false, err
	}
	for _, v := range manifest.Versions {
		if v.ID != game {
			continue
		}
		if !sha1Re.MatchString(v.SHA1) {
			return s, false, fail("loader.bad_manifest_sha1", game)
		}
		data, err := c.readAll(ctx, v.URL, maxJSON)
		if err != nil {
			return s, false, err
		}
		if sha1Hex(data) != v.SHA1 {
			return s, false, fail("loader.checksum", v.URL)
		}
		s, err = serverOf(v.URL, data)
		return s, err == nil, err
	}
	return s, false, nil
}

// serverOf reads the server download of a version document.
func serverOf(docURL string, data []byte) (mojangServer, error) {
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
		return mojangServer{}, err
	}
	d := doc.Downloads.Server
	s := mojangServer{JavaMajor: doc.JavaVersion.MajorVersion, URL: d.URL, SHA1: d.SHA1, Size: d.Size}
	if err := checkURL(s.URL); err != nil {
		return mojangServer{}, err
	}
	if !sha1Re.MatchString(s.SHA1) || s.Size <= 0 || s.Size > maxGameJar || s.JavaMajor <= 0 {
		return mojangServer{}, fail("loader.bad_version_doc", docURL)
	}
	return s, nil
}

func sha1Hex(data []byte) string {
	sum := sha1.Sum(data)
	return hex.EncodeToString(sum[:])
}
