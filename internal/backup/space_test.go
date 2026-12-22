// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"encoding/json"
	"os"
	"testing"
	"time"
)

// A backup never fills the disk: it leaves the greater of a twentieth of it and 1 GiB.
func TestReserve(t *testing.T) {
	for total, want := range map[uint64]uint64{
		0: 1 << 30, 10 << 30: 1 << 30, 20 << 30: 1 << 30, 100 << 30: 5 << 30,
	} {
		if got := Reserve(total); got != want {
			t.Errorf("Reserve(%d) = %d, want %d", total, got, want)
		}
	}
}

func TestFreeSpace(t *testing.T) {
	free, total, err := FreeSpace(t.TempDir())
	if err != nil || total == 0 || free > total {
		t.Errorf("free %d of %d: %v", free, total, err)
	}
	if _, _, err := FreeSpace("/does/not/exist"); err == nil {
		t.Error("no error for a folder that is not there")
	}
}

func TestArchiveSize(t *testing.T) {
	const mb = 1 << 20
	type ficha struct {
		content, size int64 // as the ficha says
		archive       int64 // on the disk
	}
	good := ficha{1000 * mb, 800 * mb, 800 * mb}
	for name, tt := range map[string]struct {
		fichas []ficha // oldest first
		want   int64
		from   int // of fichas, or -1
	}{
		"the first backup":       {nil, 7000 * mb, -1},
		"the last was 80 %":      {[]ficha{good}, 6160 * mb, 0},
		"the newest counts":      {[]ficha{good, {1000 * mb, 500 * mb, 500 * mb}}, 3850 * mb, 1},
		"never over the content": {[]ficha{{1000 * mb, 990 * mb, 990 * mb}}, 7000 * mb, 0},
		"no content":             {[]ficha{{0, 800 * mb, 800 * mb}}, 7000 * mb, -1},
		"negative content":       {[]ficha{{-1, 800 * mb, 800 * mb}}, 7000 * mb, -1},
		"an empty archive":       {[]ficha{{1000 * mb, 0, 0}}, 7000 * mb, -1},
		"a cut archive":          {[]ficha{{1000 * mb, 800 * mb, 10 * mb}}, 7000 * mb, -1},
		"more than gzip can":     {[]ficha{{1 << 62, 800 * mb, 800 * mb}}, 7000 * mb, -1},
		"a damaged newest":       {[]ficha{good, {0, 1, 1}}, 6160 * mb, 0},
	} {
		t.Run(name, func(t *testing.T) {
			s := Store{Dir: t.TempDir()}
			var ids []string
			at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			for i, f := range tt.fichas {
				created := at.Add(time.Duration(i) * time.Hour)
				id := NewID(created)
				ids = append(ids, id)
				data, err := json.Marshal(Info{ID: id, Created: created, Kind: Manual, Content: f.content, Size: f.size})
				if err == nil {
					err = os.WriteFile(s.ficha(id), data, 0o600)
				}
				if err == nil {
					err = os.WriteFile(s.Path(id), nil, 0o600)
				}
				if err == nil {
					err = os.Truncate(s.Path(id), f.archive)
				}
				if err != nil {
					t.Fatal(err)
				}
			}
			from := ""
			if tt.from >= 0 {
				from = ids[tt.from]
			}
			got, id := s.ArchiveSize(7000 * mb)
			if got < tt.want || got > tt.want+1 || id != from {
				t.Errorf("%d from %q, want %d from %q", got, id, tt.want, from)
			}
		})
	}
}
