// SPDX-License-Identifier: GPL-3.0-only

package complete

import (
	"archive/zip"
	"encoding/json"
	"io"
	"strings"
)

const (
	// dimensions is the registry of the dimensions of a world, which the game does
	// not have as files of its own: it has them in the preset of a normal world.
	dimensions  = "minecraft:dimension"
	normalWorld = "data/minecraft/worldgen/world_preset/normal.json"
	// maxPreset is the most of the preset that is read.
	maxPreset = 1 << 20
)

// wanted returns the registries that the arguments of commands take their values from
// and that registries has not.
func wanted(commands, registries []byte) map[string]bool {
	var root *rawNode
	var known map[string]json.RawMessage
	if json.Unmarshal(commands, &root) != nil || json.Unmarshal(registries, &known) != nil {
		return nil
	}
	want := map[string]bool{}
	var walk func(*rawNode)
	walk = func(r *rawNode) {
		if r == nil {
			return
		}
		if r.Type == "argument" {
			parser, props := r.parser()
			name, ok := valuesOf[parser]
			if ok && name == "" {
				name = registry(props)
			}
			if _, has := known[name]; ok && name != "players" && name != "entities" && name != "" && !has {
				want[name] = true
			}
		}
		for _, c := range r.Children {
			walk(c)
		}
	}
	walk(root)
	return want
}

// readPack returns the ids of the registries in want that the data of the game in jar
// has, in the form of registries.json, or nil if it cannot be read. The id of
// data/NS/PATH/ID.json is NS:ID in the registry minecraft:PATH, as in
// data/minecraft/enchantment/sharpness.json, or in data/minecraft/advancement/story/
// mine_stone.json.
func readPack(jar string, want map[string]bool) []byte {
	if len(want) == 0 {
		return nil
	}
	z, err := zip.OpenReader(jar)
	if err != nil {
		return nil
	}
	defer z.Close()
	type entries struct {
		Entries map[string]struct{} `json:"entries"`
	}
	pack := map[string]entries{}
	add := func(registry, id string) {
		if pack[registry].Entries == nil {
			pack[registry] = entries{map[string]struct{}{}}
		}
		pack[registry].Entries[id] = struct{}{}
	}
	for _, f := range z.File {
		rest, ok := strings.CutPrefix(f.Name, "data/")
		if !ok || !strings.HasSuffix(rest, ".json") {
			continue
		}
		if f.Name == normalWorld && want[dimensions] {
			for _, id := range presetDimensions(f) {
				add(dimensions, id)
			}
		}
		namespace, path, ok := strings.Cut(strings.TrimSuffix(rest, ".json"), "/")
		if !ok || namespace == "" {
			continue
		}
		// Each folder could be a registry: worldgen/biome/plains is the biome plains,
		// but also the id biome/plains in worldgen.
		for i := range len(path) {
			if path[i] == '/' && i+1 < len(path) && want["minecraft:"+path[:i]] {
				add("minecraft:"+path[:i], namespace+":"+path[i+1:])
			}
		}
	}
	if len(pack) == 0 {
		return nil
	}
	b, err := json.Marshal(pack)
	if err != nil {
		return nil
	}
	return b
}

// presetDimensions returns the dimensions of the preset of a world in f.
func presetDimensions(f *zip.File) []string {
	r, err := f.Open()
	if err != nil {
		return nil
	}
	defer r.Close()
	var preset struct {
		Dimensions map[string]json.RawMessage `json:"dimensions"`
	}
	if json.NewDecoder(io.LimitReader(r, maxPreset)).Decode(&preset) != nil {
		return nil
	}
	var ids []string
	for id := range preset.Dimensions {
		ids = append(ids, id)
	}
	return ids
}
