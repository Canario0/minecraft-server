// SPDX-License-Identifier: GPL-3.0-only

package checksum

import (
	"strings"
	"testing"
)

func TestValid(t *testing.T) {
	a := func(n int) string { return strings.Repeat("a", n) }
	cases := []struct {
		algo, sum string
		want      bool
	}{
		{"sha1", a(40), true},
		{"sha256", a(64), true},
		{"sha512", a(128), true},
		{"sha1", "0123456789abcdef0123456789abcdef01234567", true},
		// Next to the digits and the letters that are valid.
		{"sha1", a(39) + "/", false},
		{"sha1", a(39) + ":", false},
		{"sha1", a(39) + "`", false},
		{"", "", false},
		{"sha1", a(39), false},
		{"sha1", a(41), false},
		{"sha256", a(63), false},
		{"sha256", a(65), false},
		{"sha512", a(127), false},
		{"sha512", a(129), false},
		{"sha1", strings.Repeat("A", 40), false},
		{"sha256", a(63) + "g", false},
		{"sha1", a(39) + "\n", false},
		{"sha1", a(64), false},
		{"md5", a(32), false},
		{"", a(40), false},
	}
	for _, c := range cases {
		if got := Valid(c.algo, c.sum); got != c.want {
			t.Errorf("Valid(%q, %.12q len %d) = %v, want %v", c.algo, c.sum, len(c.sum), got, c.want)
		}
	}
}

func TestNew(t *testing.T) {
	for algo, size := range map[string]int{"sha1": 20, "sha256": 32, "sha512": 64} {
		if h := New(algo); h == nil || h.Size() != size {
			t.Errorf("New(%q) = %v, want a hash of %d bytes", algo, h, size)
		}
	}
	if h := New("md5"); h != nil {
		t.Errorf("New(md5) = %v, want nil", h)
	}
}
