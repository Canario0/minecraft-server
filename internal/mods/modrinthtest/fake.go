// SPDX-License-Identifier: GPL-3.0-only

package modrinthtest

import (
	"bytes"
	"cmp"
	"crypto/sha1"
	"crypto/sha512"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/mods"
)

// Version is a version of a project that the fake Modrinth knows, with its jar.
type Version struct {
	ID, Project, Title, Number, Type string // Type "" is release
	Published                        time.Time
	Games, Loaders                   []string
	Jar                              []byte
	File                             string // "" is ID.jar
	Deps                             []mods.Dep
}

func (v Version) file() string { return cmp.Or(v.File, v.ID+".jar") }

func (v Version) kind() string { return cmp.Or(v.Type, "release") }

func (v Version) sha512() string {
	s := sha512.Sum512(v.Jar)
	return hex.EncodeToString(s[:])
}

// wire is v as Modrinth sends it, its file served under base.
func (v Version) wire(base string) map[string]any {
	s1 := sha1.Sum(v.Jar)
	deps := []map[string]any{}
	for _, d := range v.Deps {
		kind := "optional"
		switch {
		case d.Required:
			kind = "required"
		case d.Incompatible:
			kind = "incompatible"
		}
		deps = append(deps, map[string]any{"project_id": d.Project, "version_id": d.Version, "dependency_type": kind})
	}
	return map[string]any{
		"id": v.ID, "project_id": v.Project, "name": v.Number, "version_number": v.Number,
		"version_type": v.kind(), "date_published": v.Published.UTC().Format(time.RFC3339),
		"game_versions": v.Games, "loaders": v.Loaders, "dependencies": deps,
		"files": []map[string]any{{
			"url": base + "/files/" + v.ID + "/" + v.file(), "filename": v.file(), "primary": true,
			"size": len(v.Jar), "hashes": map[string]string{"sha512": v.sha512(), "sha1": hex.EncodeToString(s1[:])},
		}},
	}
}

func overlaps(a, b []string) bool {
	return slices.ContainsFunc(a, func(s string) bool { return slices.Contains(b, s) })
}

// filter keeps the versions for any of loaders and games, and of one of types,
// newest first; an empty list filters nothing.
func filter(vs []Version, loaders, games, types []string) []Version {
	var out []Version
	for _, v := range vs {
		if (len(loaders) == 0 || overlaps(v.Loaders, loaders)) &&
			(len(games) == 0 || overlaps(v.Games, games)) &&
			(len(types) == 0 || slices.Contains(types, v.kind())) {
			out = append(out, v)
		}
	}
	slices.SortStableFunc(out, func(a, b Version) int { return b.Published.Compare(a.Published) })
	return out
}

// Handler answers as Modrinth's API under /v2 does for versions, and serves their
// jars under /files; base is the address it is reached at.
func Handler(versions func() []Version, base string) http.Handler {
	mux := http.NewServeMux()
	byHash := func(hash string) (Version, bool) {
		for _, v := range versions() {
			if v.sha512() == hash {
				return v, true
			}
		}
		return Version{}, false
	}
	mux.HandleFunc("POST /v2/version_files", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Hashes []string `json:"hashes"`
		}
		if !decode(w, r, &req) {
			return
		}
		out := map[string]any{}
		for _, h := range req.Hashes {
			if v, ok := byHash(h); ok {
				out[h] = v.wire(base)
			}
		}
		answer(w, out)
	})
	mux.HandleFunc("POST /v2/version_files/update", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Hashes       []string `json:"hashes"`
			Loaders      []string `json:"loaders"`
			GameVersions []string `json:"game_versions"`
			VersionTypes []string `json:"version_types"`
		}
		if !decode(w, r, &req) {
			return
		}
		out := map[string]any{}
		for _, h := range req.Hashes {
			v, ok := byHash(h)
			if !ok {
				continue
			}
			var same []Version
			for _, o := range versions() {
				if o.Project == v.Project {
					same = append(same, o)
				}
			}
			if found := filter(same, req.Loaders, req.GameVersions, req.VersionTypes); len(found) > 0 {
				out[h] = found[0].wire(base)
			}
		}
		answer(w, out)
	})
	mux.HandleFunc("GET /v2/projects", func(w http.ResponseWriter, r *http.Request) {
		var ids []string
		if !list(w, r, "ids", &ids) {
			return
		}
		out := []map[string]any{}
		for _, id := range ids {
			for _, v := range versions() {
				if v.Project == id {
					out = append(out, map[string]any{"id": id, "title": v.Title})
					break
				}
			}
		}
		answer(w, out)
	})
	mux.HandleFunc("GET /v2/project/{id}/version", func(w http.ResponseWriter, r *http.Request) {
		var loaders, games []string
		if !list(w, r, "loaders", &loaders) || !list(w, r, "game_versions", &games) {
			return
		}
		var same []Version
		for _, v := range versions() {
			if v.Project == r.PathValue("id") {
				same = append(same, v)
			}
		}
		out := []map[string]any{}
		for _, v := range filter(same, loaders, games, nil) {
			out = append(out, v.wire(base))
		}
		answer(w, out)
	})
	mux.HandleFunc("GET /files/{id}/{file}", func(w http.ResponseWriter, r *http.Request) {
		for _, v := range versions() {
			if v.ID == r.PathValue("id") && v.file() == r.PathValue("file") {
				w.Write(v.Jar)
				return
			}
		}
		http.NotFound(w, r)
	})
	return mux
}

// decode reads the JSON body of r into v.
func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	if err := json.NewDecoder(r.Body).Decode(v); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

// list reads the query parameter key, a JSON list as Modrinth takes it; missing is empty.
func list(w http.ResponseWriter, r *http.Request, key string, v *[]string) bool {
	q := r.URL.Query().Get(key)
	if q == "" {
		return true
	}
	if err := json.Unmarshal([]byte(q), v); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func answer(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

// Server is a fake Modrinth on loopback; its API is at URL+"/v2".
type Server struct {
	*httptest.Server
	mu       sync.Mutex
	versions []Version
	code     int
	raw      []byte
	hits     []string
}

// New starts a fake Modrinth with versions, closed when the test ends.
func New(t testing.TB, versions ...Version) *Server {
	s := &Server{versions: versions}
	var h http.Handler
	s.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		s.mu.Lock()
		hit := r.Method + " " + r.URL.RequestURI()
		if len(body) > 0 {
			hit += " " + string(body)
		}
		s.hits = append(s.hits, hit)
		code, raw := s.code, s.raw
		s.mu.Unlock()
		switch {
		case code != 0:
			http.Error(w, http.StatusText(code), code)
		case raw != nil:
			w.Write(raw)
		default:
			h.ServeHTTP(w, r)
		}
	}))
	h = Handler(func() []Version {
		s.mu.Lock()
		defer s.mu.Unlock()
		return slices.Clone(s.versions)
	}, s.URL)
	t.Cleanup(s.Close)
	return s
}

// Set replaces the versions it knows.
func (s *Server) Set(versions ...Version) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.versions = versions
}

// Fail makes every request answer code; 0 answers again.
func (s *Server) Fail(code int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.code = code
}

// Raw makes every request answer body as it is; nil answers as Modrinth again.
func (s *Server) Raw(body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.raw = body
}

// Hits are the requests received: method, path with query, and body if any.
func (s *Server) Hits() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.hits)
}
