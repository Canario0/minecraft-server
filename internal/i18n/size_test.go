// SPDX-License-Identifier: GPL-3.0-only

package i18n

import "testing"

func TestRoundedDownNeverShowsMore(t *testing.T) {
	en, es := New("en"), New("es")
	for _, tt := range []struct {
		n      uint64
		en, es string
	}{
		{8 << 30, "8 GB", "8 GB"},
		{8<<30 - 1, "7.9 GB", "7,9 GB"},
		{8<<30 - 1<<20, "7.9 GB", "7,9 GB"},
		{64 << 20, "64 MB", "64 MB"},
		{64<<20 + 1, "64 MB", "64 MB"},
		{1<<30 - 1, "1023 MB", "1023 MB"},
		{50 << 20, "50 MB", "50 MB"},
		{1 << 30, "1 GB", "1 GB"},
	} {
		if got := en.Bytes(RoundedDown(tt.n)); got != tt.en {
			t.Errorf("%d in English: %q, want %q", tt.n, got, tt.en)
		}
		if got := es.Bytes(RoundedDown(tt.n)); got != tt.es {
			t.Errorf("%d in Spanish: %q, want %q", tt.n, got, tt.es)
		}
	}
}
