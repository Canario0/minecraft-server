// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"encoding/json"
	"io"
	"log"
	"net"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/backup"
)

// Who cannot be told by the kernel, as through TCP, can do nothing.
func TestAnUnknownPeerIsRefused(t *testing.T) {
	b := &fakeBackend{}
	srv := NewServer(b, log.New(io.Discard, "", 0))
	l, err := net.Listen("tcp", "127.0.0.1:0")
	must(t, err)
	go srv.Serve(l)
	defer srv.Close()
	for _, r := range []struct{ method, path string }{{"GET", "/v1/status"}, {"POST", "/v1/stop"}} {
		if routes[r.path][r.method] == nil {
			t.Fatalf("no route %v", r)
		}
		req, err := http.NewRequestWithContext(t.Context(), r.method, "http://"+l.Addr().String()+r.path, nil)
		must(t, err)
		req.Header.Set(protocolHeader, strconv.Itoa(Protocol))
		resp, err := http.DefaultClient.Do(req)
		must(t, err)
		body, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode != http.StatusForbidden || !strings.Contains(string(body), "api.unknown_peer") {
			t.Errorf("%v: %d %s", r, resp.StatusCode, body)
		}
	}
	if got := b.seen(); len(got) != 0 {
		t.Errorf("it did %q", got)
	}
}

func TestValidID(t *testing.T) {
	for id, want := range map[string]bool{
		"": true, "09AZaz-": true, NewID(): true, strings.Repeat("a", maxID): true, strings.Repeat("a", maxID+1): false,
		"a/b": false, "a:b": false, "a@b": false, "a[b": false, "a`b": false, "a{b": false, "a b": false, "a\n": false, "é": false,
	} {
		if validID(id) != want {
			t.Errorf("%q: %v", id, !want)
		}
	}
}

func TestLimitsOfTheRequestsAboutBackups(t *testing.T) {
	s := serve(t, &fakeBackend{})
	const id = "20261216-120000-AAAAA"
	free := func(n int) string {
		data, err := json.Marshal(freeRequest{IDs: slices.Repeat([]string{id}, n)})
		must(t, err)
		return string(data)
	}
	most := strconv.Itoa(backup.MaxPage)
	for _, tt := range []struct {
		name, method, path, body string
		refused                  bool
	}{
		{"no limit", "GET", "/v1/backups?limit=0", "", false},
		{"the most", "GET", "/v1/backups?limit=" + most, "", false},
		{"free one", "POST", "/v1/backups/free", free(1), false},
		{"free none", "POST", "/v1/backups/free", free(0), true},
		{"kill with a bad id", "POST", "/v1/kill", `{"restart":"a/b"}`, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path, _, _ := strings.Cut(tt.path, "?")
			if routes[path][tt.method] == nil {
				t.Fatalf("no route %s %s", tt.method, path)
			}
			resp, body := s.raw(t, tt.method, tt.path, tt.body, map[string]string{protocolHeader: strconv.Itoa(Protocol)})
			if (resp.StatusCode == http.StatusBadRequest) != tt.refused || resp.StatusCode == http.StatusNotFound {
				t.Errorf("%d %s", resp.StatusCode, body)
			}
		})
	}
}
