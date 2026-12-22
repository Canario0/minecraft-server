// SPDX-License-Identifier: GPL-3.0-only

package instance

import (
	"maps"
	"testing"
	"unicode/utf8"
)

// A setting that is written is read back the same, and the others stay.
func FuzzSetLine(f *testing.F) {
	f.Add([]byte("a=1\nmotd=x\\\n  y\n#c\n"), "motd", "§aHi: \\ =\n ñ")
	f.Add([]byte("k:v\r\nk v"), "k", " v ")
	f.Add([]byte("a=\\"), "b", "")
	f.Fuzz(func(t *testing.T, data []byte, key, value string) {
		if key == "" || !utf8.ValidString(key) || !utf8.ValidString(value) {
			return
		}
		before, err := parseProperties(data)
		if err != nil {
			return
		}
		out := setLine(data, key, value)
		if utf8.Valid(out) != utf8.Valid(data) {
			return // the line had the only bytes of Latin-1: the rest is UTF-8 without it
		}
		after, err := parseProperties(out)
		if err != nil {
			t.Fatalf("%q is not read: %v", out, err)
		}
		before[key] = value
		if !maps.Equal(before, after) {
			t.Errorf("%q gives %q: %q, want %q", data, out, after, before)
		}
	})
}
