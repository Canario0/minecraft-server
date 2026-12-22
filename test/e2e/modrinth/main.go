// SPDX-License-Identifier: GPL-3.0-only

// Command modrinth is a fake Modrinth for the end to end tests, which runs inside their
// machines: it serves the versions of an index, each with the jar at its path.
package main

import (
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"os"

	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

// Entry is a version of the index, and where its jar is.
type Entry struct {
	modrinthtest.Version
	Path string
}

func main() {
	addr := flag.String("addr", "127.0.0.1:8090", "where it listens")
	index := flag.String("index", "", "the JSON list of versions")
	flag.Parse()
	versions, err := load(*index)
	if err != nil {
		log.Fatal(err)
	}
	handler := modrinthtest.Handler(func() []modrinthtest.Version { return versions }, "http://"+*addr)
	log.Fatal(http.ListenAndServe(*addr, handler))
}

// load reads the versions of index, with their jars.
func load(index string) ([]modrinthtest.Version, error) {
	data, err := os.ReadFile(index)
	if err != nil {
		return nil, err
	}
	var entries []Entry
	if err := json.Unmarshal(data, &entries); err != nil {
		return nil, err
	}
	versions := make([]modrinthtest.Version, len(entries))
	for i, e := range entries {
		if e.Jar, err = os.ReadFile(e.Path); err != nil {
			return nil, err
		}
		versions[i] = e.Version
	}
	return versions, nil
}
