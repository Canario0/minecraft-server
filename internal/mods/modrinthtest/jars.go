// SPDX-License-Identifier: GPL-3.0-only

// Package modrinthtest has a fake Modrinth and the jars that it serves for tests.
package modrinthtest

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"maps"
	"slices"

	"go.yaml.in/yaml/v3"
)

// FabricJar is a mod with only its fabric.mod.json, which depends on each of depends.
func FabricJar(id, version string, depends ...string) []byte {
	deps := map[string]string{}
	for _, d := range depends {
		deps[d] = "*"
	}
	data, err := json.Marshal(map[string]any{
		"schemaVersion": 1, "id": id, "name": id, "version": version, "depends": deps,
	})
	if err != nil {
		panic(err)
	}
	return Zip(map[string][]byte{"fabric.mod.json": data})
}

// PluginJar is a plugin with only its plugin.yml, which depends on each of depend.
func PluginJar(name, version string, depend ...string) []byte {
	data, err := yaml.Marshal(map[string]any{
		"name": name, "version": version, "main": "example." + name, "depend": depend,
	})
	if err != nil {
		panic(err)
	}
	return Zip(map[string][]byte{"plugin.yml": data})
}

// Zip is a jar with files, by their path inside it, in name order so that the same
// files make the same bytes.
func Zip(files map[string][]byte) []byte {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, name := range slices.Sorted(maps.Keys(files)) {
		f, err := w.Create(name)
		if err == nil {
			_, err = f.Write(files[name])
		}
		if err != nil {
			panic(err)
		}
	}
	if err := w.Close(); err != nil {
		panic(err)
	}
	return buf.Bytes()
}
