package daemon

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// maxNamesFile is the most of a file of names that is read. The whitelist and the
// cache of a big server are far smaller.
const maxNamesFile = 4 << 20

// KnownPlayers returns the names in the whitelist and in the cache of the players that
// the server has seen, sorted, each once. A file that cannot be read gives none.
func (d *daemon) KnownPlayers() []string {
	var names []string
	for _, file := range []string{"whitelist.json", "usercache.json"} {
		names = append(names, namesIn(filepath.Join(d.p.ServerDir, file))...)
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func namesIn(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, maxNamesFile+1))
	if err != nil || len(raw) > maxNamesFile {
		return nil
	}
	var entries []struct {
		Name string `json:"name"`
	}
	if json.Unmarshal(raw, &entries) != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if playerName.MatchString(e.Name) { // and nothing that a terminal would act on
			names = append(names, e.Name)
		}
	}
	return names
}
