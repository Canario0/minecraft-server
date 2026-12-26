// SPDX-License-Identifier: GPL-3.0-only

// Package mods knows the jars of mods and plugins in the folders of the server.
package mods

import (
	"archive/zip"
	"bytes"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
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
	// MaxUploads is how many jars sent by their owners are kept, the newest.
	MaxUploads = 4
	// maxEntry is the size of the largest file read inside a jar.
	maxEntry = 1 << 20
	// maxDirectory is how much zip.NewReader may read: it keeps every entry it finds,
	// reading until a bad one whatever count the jar declares.
	maxDirectory = 8 << 20
	// MaxText is how many bytes are kept of each name, id and version, from a jar or Modrinth.
	MaxText = 200
	// maxIDs is how many names a jar may have in each list; a longer one is dropped whole,
	// as a part of it would hide the rest.
	maxIDs = 300
	// maxNesting is how deep the jars inside a jar are read.
	maxNesting = 3
	// maxBundled is how many jars may be inside a jar, with the names that they provide.
	maxBundled = 300
	// maxBundledSize is how much is read and unpacked for the jars inside a jar, all together.
	maxBundledSize = 64 << 20
)

// Jar is a mod or plugin file and what it says of itself.
type Jar struct {
	File     string // in the folder, with .disabled if it has it
	Disabled bool
	SHA512   string // empty if it could not be read
	Size     int64
	Root     bool // the file belongs to root: someone copied it with sudo
	Meta     Meta // zero if the jar says nothing readable
}

// Meta is what a jar says of itself; ID is the name others depend on.
type Meta struct {
	ID, Name, Version string
	Provides          []string
	Requires, Breaks  map[string]string // ids to ranges, as Satisfies reads them
	Bundled           []Meta            // the jars inside it, at any depth: only ID, Version and Provides
	Games             string            // a mod's range of the game, or the api-version of a plugin; empty if unknown
	AddsContent       *bool             // whether it has blocks or items; nil if unknown
	ClientOnly        bool              // a server leaves it out: it needs and provides nothing there
	Partial           bool              // it may provide more: Provides or Bundled could not be read, and is empty
	Unsure            bool              // Requires or Breaks could not be read, and is empty
	Plain             bool              // it was read and does not describe itself: a server leaves it out
	Loader            string            // "fabric" or "paper", by the file it was read from; empty if none
}

// loaderIDs are what the game and Fabric's loader provide by themselves.
var loaderIDs = []string{"minecraft", "java", "fabricloader", "mixinextras"}

// Missing is what m requires and neither the loader, m itself nor running provide, by
// id; known is false if one of them may provide more than what could be read of it.
func Missing(m Meta, running []Meta) (ids []string, known bool) {
	if m.ClientOnly {
		return nil, true
	}
	have, known := provided(append([]Meta{m}, running...))
	return lacking(m, have), known && !m.Unsure
}

// provided are the ids that the loader and running provide; known is false if one of
// them may provide more than what could be read of it.
func provided(running []Meta) (have map[string]bool, known bool) {
	known = true
	have = map[string]bool{}
	for _, id := range loaderIDs {
		have[id] = true
	}
	for _, r := range running {
		if !r.loads() {
			continue
		}
		known = known && !r.vague()
		for id := range r.provides() {
			have[id] = true
		}
	}
	return have, known
}

// loads reports whether a server uses the jar.
func (m Meta) loads() bool { return !m.ClientOnly && !m.Plain }

// vague reports whether a jar that a server uses may provide more than what could be read.
func (m Meta) vague() bool { return m.loads() && (m.ID == "" || m.Partial) }

// provides are the ids that others may need m for, with the version of each: its own
// first, and those of the jars inside it.
func (m Meta) provides() iter.Seq2[string, string] {
	return func(yield func(id, version string) bool) {
		for _, part := range append([]Meta{m}, m.Bundled...) {
			for _, id := range append([]string{part.ID}, part.Provides...) {
				if id != "" && !yield(id, part.Version) {
					return
				}
			}
		}
	}
}

func lacking(m Meta, have map[string]bool) (ids []string) {
	for _, id := range sortedKeys(m.Requires) {
		if !have[id] {
			ids = append(ids, id)
		}
	}
	return ids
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
	return scan(dir, func(e fs.DirEntry, disabled bool) Jar { return read(dir, e, disabled) })
}

func scan(dir string, read func(e fs.DirEntry, disabled bool) Jar) (jars []Jar, cut bool, err error) {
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
		jars = append(jars, read(e, disabled))
	}
	return jars, false, nil
}

func read(dir string, e fs.DirEntry, disabled bool) Jar {
	j := ReadJar(filepath.Join(dir, e.Name()))
	j.Disabled = disabled
	return j
}

// ReadJar reads the jar at path, never through a link, with what could be read of it.
func ReadJar(path string) Jar {
	j := Jar{File: filepath.Base(path)}
	if info, err := os.Lstat(path); err == nil {
		j.Size = info.Size()
	}
	f, info, err := fsutil.OpenRegular(path, MaxJarSize)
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
	if z, err := openZip(whole, j.Size); err == nil {
		j.Meta = clipped(meta(z))
	}
	return j
}

func openZip(r io.ReaderAt, size int64) (*zip.Reader, error) {
	b := &budget{r: r, left: maxDirectory}
	z, err := zip.NewReader(b, size)
	b.left = math.MaxInt64 // each entry has its own limit
	return z, err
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
	parse func(*zip.Reader, []byte) (Meta, error)
}{
	{"fabric.mod.json", fabric},
	{"paper-plugin.yml", paperPlugin},
	{"plugin.yml", plugin},
}

// meta reads the first of formats that z has; any error leaves it zero. Without any, Fabric
// (ModDiscoverer.java, computeJarFile) and Paper (FileProviderSource.java, registerProviders)
// leave the jar out.
func meta(z *zip.Reader) Meta {
	for _, format := range formats {
		if f := find(z, format.name); f != nil {
			m, err := format.parse(z, entry(f, maxEntry))
			if err != nil {
				return Meta{}
			}
			return m
		}
	}
	return Meta{Plain: true}
}

func find(z *zip.Reader, name string) *zip.File {
	i := slices.IndexFunc(z.File, func(f *zip.File) bool { return f.Name == name })
	if i < 0 {
		return nil
	}
	return z.File[i]
}

// clipped is m with each text cut to MaxText, ids alike, so that they still match; zero
// if it has more than maxIDs names, and without the lists of others that have more.
func clipped(m Meta) Meta {
	if len(m.Provides) > maxIDs {
		return Meta{}
	}
	clipIDs(&m)
	m.Name = i18n.Clip(m.Name, MaxText)
	for i := range m.Bundled {
		clipIDs(&m.Bundled[i])
	}
	for _, ranges := range []*map[string]string{&m.Requires, &m.Breaks} {
		if len(*ranges) > maxIDs {
			*ranges, m.Unsure = nil, true
		}
		*ranges = clipKeys(*ranges)
	}
	if m.Games == unreadable || len(m.Games) > MaxText {
		m.Games = ""
	}
	return m
}

func clipIDs(m *Meta) {
	m.ID, m.Version = i18n.Clip(m.ID, MaxText), i18n.Clip(m.Version, MaxText)
	for i, id := range m.Provides {
		m.Provides[i] = i18n.Clip(id, MaxText)
	}
}

func clipKeys(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	short := make(map[string]string, len(m))
	for k, v := range m {
		short[i18n.Clip(k, MaxText)] = v
	}
	return short
}

// entry is the content of f, or nil if it is unreadable or larger than limit, packed or not.
func entry(f *zip.File, limit int64) []byte {
	if f.CompressedSize64 > uint64(limit) || f.UncompressedSize64 > uint64(limit) {
		return nil
	}
	r, err := f.Open()
	if err != nil {
		return nil
	}
	defer r.Close()
	var data bytes.Buffer
	data.Grow(int(f.UncompressedSize64) + bytes.MinRead) // growing by itself takes twice the memory
	if _, err := data.ReadFrom(r); err != nil {          // as when it is not of the size it declares
		return nil
	}
	return data.Bytes()
}

// addsContent reports whether z has files that describe blocks or items.
func addsContent(z *zip.Reader) bool {
	return slices.ContainsFunc(z.File, func(f *zip.File) bool {
		parts := strings.SplitN(f.Name, "/", 4)
		if len(parts) != 4 || parts[0] != "assets" || parts[3] == "" {
			return false
		}
		return parts[2] == "blockstates" || parts[2] == "items" ||
			parts[2] == "models" && strings.HasPrefix(parts[3], "item/") // before 1.21.4 there was no items/
	})
}

// fabricMod is a fabric.mod.json; what is raw may be wrong without losing the rest.
type fabricMod struct {
	ID, Name, Version         string
	Depends                   map[string]json.RawMessage
	Provides                  []string
	Environment, Breaks, Jars json.RawMessage
}

func (m fabricMod) clientOnly() bool { return strings.EqualFold(string(m.Environment), `"client"`) }

func fabric(z *zip.Reader, data []byte) (Meta, error) {
	var mod fabricMod
	if err := json.Unmarshal(data, &mod); err != nil {
		return Meta{}, err
	}
	m := Meta{ID: mod.ID, Name: mod.Name, Version: mod.Version, Provides: mod.Provides,
		Requires: rangesOf(mod.Depends), ClientOnly: mod.clientOnly(), Loader: "fabric"}
	m.Games = m.Requires["minecraft"]
	if mod.Breaks != nil {
		var breaks map[string]json.RawMessage
		m.Unsure = json.Unmarshal(mod.Breaks, &breaks) != nil
		m.Breaks = rangesOf(breaks)
	}
	in := bundle{left: maxBundledSize, content: addsContent(z)}
	var err error
	if !m.ClientOnly {
		err = in.add(z, mod.Jars, 1)
	}
	if err != nil {
		m.Partial = true
	} else {
		m.Bundled = in.mods
	}
	if err == nil || in.content {
		m.AddsContent = &in.content
	}
	return m, nil
}

// bundle is what is read of the jars inside a jar, within limits for all together.
type bundle struct {
	mods    []Meta
	names   int
	left    int64 // bytes that may still be read or unpacked
	content bool  // whether one adds blocks or items
}

var errBundled = errors.New("the jars inside the jar cannot be read")

// add reads the jars of z, listed in list, and those inside them, without those that
// Fabric leaves out of a server. It stops at the first that it cannot read, as a part of
// them would hide the rest.
func (b *bundle) add(z *zip.Reader, list json.RawMessage, depth int) error {
	if list == nil {
		return nil
	}
	var jars []struct{ File string }
	if err := json.Unmarshal(list, &jars); err != nil {
		return err
	}
	if len(jars) > 0 && depth > maxNesting {
		return errBundled
	}
	listed := map[string]bool{}
	for _, jar := range jars {
		listed[jar.File] = strings.HasSuffix(jar.File, ".jar")
	}
	for _, f := range z.File {
		if !listed[f.Name] {
			continue
		}
		listed[f.Name] = false // each name once
		if b.names++; b.names > maxBundled {
			return errBundled
		}
		data := b.unpack(f, maxBundledSize)
		inner, err := openZip(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return err
		}
		description := find(inner, "fabric.mod.json")
		if description == nil {
			continue
		}
		var mod fabricMod
		if err := json.Unmarshal(b.unpack(description, maxEntry), &mod); err != nil {
			return err
		}
		if mod.clientOnly() {
			continue
		}
		b.names += len(mod.Provides)
		if mod.ID == "" || b.names > maxBundled {
			return errBundled
		}
		b.mods = append(b.mods, Meta{ID: mod.ID, Version: mod.Version, Provides: mod.Provides})
		b.content = b.content || addsContent(inner)
		if err := b.add(inner, mod.Jars, depth+1); err != nil {
			return err
		}
	}
	return nil
}

// unpack is the content of f, or nil if it cannot be read within limit and what is left,
// from which it takes the larger of what f takes packed and unpacked.
func (b *bundle) unpack(f *zip.File, limit int64) []byte {
	if f.CompressedSize64 > uint64(b.left) {
		return nil
	}
	data := entry(f, min(limit, b.left))
	b.left -= max(int64(f.CompressedSize64), int64(len(data)))
	return data
}

// rangesOf reads the range of each id: a text, or a list of alternatives.
func rangesOf(raw map[string]json.RawMessage) map[string]string {
	ranges := make(map[string]string, len(raw))
	for id, data := range raw {
		ranges[id] = rangeOf(data)
	}
	return ranges
}

func rangeOf(data json.RawMessage) string {
	var list []*string
	if json.Unmarshal(data, &list) != nil {
		list = make([]*string, 1)
		if json.Unmarshal(data, &list[0]) != nil {
			return unreadable
		}
	}
	var texts []string
	for _, s := range list {
		if s == nil || strings.Contains(*s, "|") { // Fabric gives "|" no meaning
			return unreadable
		}
		texts = append(texts, *s)
	}
	joined := strings.Join(texts, alternatives)
	if len(texts) == 0 || len(joined) > MaxText { // a cut range is another range
		return unreadable
	}
	return joined
}

func plugin(z *zip.Reader, data []byte) (Meta, error) {
	var p struct {
		Name, Version string
		API           yaml.Node `yaml:"api-version"`
		Provides      yaml.Node
		Depend        []string
	}
	if err := decodeYAML(data, &p); err != nil {
		return Meta{}, err
	}
	underscore(p.Depend)
	m := pluginMeta(z, p.Name, p.Version, p.API, p.Provides, p.Depend)
	underscore(m.Provides)
	m.ID = strings.ReplaceAll(m.ID, " ", "_")
	return m, nil
}

func decodeYAML(data []byte, to any) error {
	var n yaml.Node
	if err := yaml.Unmarshal(data, &n); err != nil {
		return err
	}
	if n.Kind == 0 { // it is empty
		return nil
	}
	left := yamlWork(maxYAML)
	if err := left.spend(&n); err != nil {
		return err
	}
	return n.Decode(to)
}

// maxYAML is the most work that a descriptor may give to the library, about a byte of memory
// each: a small file can ask for gigabytes.
const maxYAML = 16 << 20

type yamlWork int

// spend takes what n costs: its texts, which an alias can copy, and each key, which the library
// compares with all the others of its mapping. It refuses a repeated key as the library
// does, which keeps a text for each pair that is the same.
func (left *yamlWork) spend(n *yaml.Node) error {
	cost, keys := 64+len(n.Value)+len(n.Tag), 0
	switch n.Kind {
	case yaml.MappingNode:
		keys = len(n.Content) / 2
		cost += keys * keys
	case yaml.AliasNode:
		cost += 1 << 10 // it can be in what it names, which then has no end
	}
	if *left -= yamlWork(cost); *left < 0 {
		return fmt.Errorf("line %d: too much to read", n.Line)
	}
	type key struct {
		kind  yaml.Kind
		value string
	}
	seen := make(map[key]bool, keys)
	for i := range keys {
		k := n.Content[2*i]
		if seen[key{k.Kind, k.Value}] {
			return fmt.Errorf("line %d: a repeated key", k.Line)
		}
		seen[key{k.Kind, k.Value}] = true
	}
	if n.Kind == yaml.AliasNode {
		return left.spend(n.Alias)
	}
	for _, c := range n.Content {
		if err := left.spend(c); err != nil {
			return err
		}
	}
	return nil
}

// underscore changes the spaces of ids as Bukkit does with those of a plugin.yml; a
// paper-plugin.yml cannot have them.
// The aliases of YAML make a list of many long ids from a small file, all of them one
// text until each is changed: a list that clipped drops stays as it is.
func underscore(ids []string) {
	if len(ids) > maxIDs {
		return
	}
	for i, id := range ids {
		ids[i] = strings.ReplaceAll(i18n.Clip(id, MaxText), " ", "_")
	}
}

// paperPlugin takes the server dependencies that are required, as they are unless
// they say otherwise.
func paperPlugin(z *zip.Reader, data []byte) (Meta, error) {
	var p struct {
		Name, Version string
		API           yaml.Node `yaml:"api-version"`
		Provides      yaml.Node
		Dependencies  struct {
			Server map[string]struct{ Required *bool }
		}
	}
	if err := decodeYAML(data, &p); err != nil {
		return Meta{}, err
	}
	maps.DeleteFunc(p.Dependencies.Server, func(_ string, d struct{ Required *bool }) bool {
		return d.Required != nil && !*d.Required
	})
	return pluginMeta(z, p.Name, p.Version, p.API, p.Provides, sortedKeys(p.Dependencies.Server)), nil
}

// pluginMeta is a plugin that needs any version of each of depends; api and provides may be anything.
func pluginMeta(z *zip.Reader, name, version string, api, provides yaml.Node, depends []string) Meta {
	m := Meta{ID: name, Name: name, Version: version, Requires: map[string]string{}, AddsContent: new(addsContent(z)), Loader: "paper"}
	for _, id := range depends {
		m.Requires[id] = "*"
	}
	if api.Kind == yaml.ScalarNode {
		m.Games = api.Value
	}
	if err := provides.Decode(&m.Provides); err != nil {
		m.Provides, m.Partial = nil, true
	}
	return m
}

func sortedKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	return slices.Sorted(maps.Keys(m))
}
