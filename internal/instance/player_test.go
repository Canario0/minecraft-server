// SPDX-License-Identifier: GPL-3.0-only

package instance

import "testing"

func TestValidPlayerName(t *testing.T) {
	for name, want := range map[string]bool{
		"Steve": true, "a_b": true, "abc": true, "1234567890123456": true,
		"ab": false, "12345678901234567": false, "a-b": false, "ñandú": false, "a\n": false, "": false,
	} {
		if got := ValidPlayerName(name); got != want {
			t.Errorf("ValidPlayerName(%q) = %v, want %v", name, got, want)
		}
	}
}
