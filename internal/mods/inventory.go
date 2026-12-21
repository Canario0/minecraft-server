// Package mods knows the jars of mods and plugins in the folders of the server.
package mods

import (
	"archive/zip"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

const (
	// MaxJars is how many jars of a folder are read, the first by name.
	MaxJars = 500
	// MaxJarSize is the size of the largest jar that is read.
	MaxJarSize = 256 << 20
	// maxEntry is the size of the largest file read inside a jar.
	maxEntry = 1 << 20
	// maxDirectory is how much zip.NewReader may read: it keeps every entry it finds,
	// reading until a bad one whatever count the jar declares.
	maxDirectory = 8 << 20
	// maxText is how many bytes are kept of each name, id and version in a jar.
	maxText = 200
	// maxIDs is how many others a jar may name in each list; one with more says nothing
	// readable, as a part of the list would hide the rest.
	maxIDs = 300
)

// Jar is a mod or plugin file and what it says of itself.
type Jar struct {
	File     string // in the folder, with .disabled if it has it
	Disabled bool
	SHA512   string // empty if it could not be read
	Size     int64
	Meta     Meta // zero if the jar says nothing readable
}

// Meta is what a jar says of itself; ID is the name others depend on.
type Meta struct {
	ID, Name, Version string
	Depends, Provides []string
}

// Base is the name of the jar without .disabled.
func (j Jar) Base() string {
	if j.Disabled {
		return strings.TrimSuffix(j.File, ".disabled")
	}
	return j.File
}

// Label is the name the jar gives itself, or its file name.
func (j Jar) Label() string {
	if j.Meta.Name != "" {
		return j.Meta.Name
	}
	return j.File
}

// Scan reads the jars of dir, sorted by name; a missing dir has none. A jar that
// cannot be read is kept with what could be read of it. cut is whether dir has more
// than MaxJars jars, of which only the first are read.
func Scan(dir string) (jars []Jar, cut bool, err error) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	for _, e := range entries {
		base, disabled := strings.CutSuffix(e.Name(), ".disabled")
		if !e.Type().IsRegular() || !strings.HasSuffix(base, ".jar") {
			continue
		}
		if len(jars) == MaxJars {
			return jars, true, nil
		}
		jars = append(jars, read(dir, e, disabled))
	}
	return jars, false, nil
}

func read(dir string, e fs.DirEntry, disabled bool) Jar {
	j := Jar{File: e.Name(), Disabled: disabled}
	if info, err := e.Info(); err == nil {
		j.Size = info.Size()
	}
	f, info, err := fsutil.OpenRegular(filepath.Join(dir, j.File), MaxJarSize)
	if err != nil {
		return j
	}
	defer f.Close()
	j.Size = info.Size()
	whole := io.NewSectionReader(f, 0, j.Size)
	h := sha512.New()
	if n, err := io.Copy(h, whole); err != nil || n != j.Size {
		return j
	}
	j.SHA512 = hex.EncodeToString(h.Sum(nil))
	r := &budget{r: whole, left: maxDirectory}
	if z, err := zip.NewReader(r, j.Size); err == nil {
		r.left = math.MaxInt64 // entries are bounded by maxEntry
		j.Meta = clipped(meta(z))
	}
	return j
}

// budget fails the reads that go past left bytes.
type budget struct {
	r    io.ReaderAt
	left int64
}

func (b *budget) ReadAt(p []byte, off int64) (int, error) {
	if b.left -= int64(len(p)); b.left < 0 {
		return 0, errors.New("the zip directory is too big")
	}
	return b.r.ReadAt(p, off)
}

// formats are the files where a jar describes itself, in the order they are looked for.
var formats = []struct {
	name  string
	parse func([]byte) (Meta, error)
}{
	{"fabric.mod.json", fabric},
	{"paper-plugin.yml", paperPlugin},
	{"plugin.yml", plugin},
}

// meta reads the first of formats that z has; any error leaves it zero.
func meta(z *zip.Reader) Meta {
	for _, format := range formats {
		for _, f := range z.File {
			if f.Name == format.name {
				m, err := format.parse(entry(f))
				if err != nil {
					return Meta{}
				}
				return m
			}
		}
	}
	return Meta{}
}

// clipped is m with each text cut to maxText, ids alike, so that they still match; zero
// if it names more than maxIDs others.
func clipped(m Meta) Meta {
	if len(m.Depends) > maxIDs || len(m.Provides) > maxIDs {
		return Meta{}
	}
	for _, s := range []*string{&m.ID, &m.Name, &m.Version} {
		*s = i18n.Clip(*s, maxText)
	}
	for _, list := range [][]string{m.Depends, m.Provides} {
		for i, s := range list {
			list[i] = i18n.Clip(s, maxText)
		}
	}
	return m
}

// entry is the content of f, or nil if it is larger than maxEntry or unreadable.
func entry(f *zip.File) []byte {
	r, err := f.Open()
	if err != nil {
		return nil
	}
	defer r.Close()
	data, err := io.ReadAll(io.LimitReader(r, maxEntry+1))
	if err != nil || len(data) > maxEntry {
		return nil
	}
	return data
}

func fabric(data []byte) (Meta, error) {
	var mod struct {
		ID, Name, Version string
		Depends           map[string]json.RawMessage
		Provides          []string
	}
	if err := json.Unmarshal(data, &mod); err != nil {
		return Meta{}, err
	}
	return Meta{
		ID: mod.ID, Name: mod.Name, Version: mod.Version,
		Depends: sortedKeys(mod.Depends), Provides: mod.Provides,
	}, nil
}

func plugin(data []byte) (Meta, error) {
	var p struct {
		Name, Version string
		Depend        []string
	}
	if err := yaml.Unmarshal(data, &p); err != nil {
		return Meta{}, err
	}
	return Meta{ID: p.Name, Name: p.Name, Version: p.Version, Depends: p.Depend}, nil
}

// paperPlugin takes the server dependencies that are required, as they are unless
// they say otherwise.
func paperPlugin(data []byte) (Meta, error) {
	var p struct {
		Name, Version string
		Dependencies  struct {
			Server map[string]struct{ Required *bool }
		}
	}
	if err := yaml.Unmarshal(data, &p); err != nil {
		return Meta{}, err
	}
	maps.DeleteFunc(p.Dependencies.Server, func(_ string, d struct{ Required *bool }) bool {
		return d.Required != nil && !*d.Required
	})
	return Meta{ID: p.Name, Name: p.Name, Version: p.Version, Depends: sortedKeys(p.Dependencies.Server)}, nil
}

func sortedKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(m))
}
