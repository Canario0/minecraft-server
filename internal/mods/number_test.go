// SPDX-License-Identifier: GPL-3.0-only

package mods

import "testing"

func TestOlder(t *testing.T) {
	for _, tt := range []struct {
		from, next string
		want       bool
	}{
		{"2.0.0-beta.1", "1.9.6", true},
		{"1.9.6", "2.0.0-beta.1", false},
		{"0.14.0", "0.14.0", false},
		{"0.14.0", "0.14", false},
		{"0.9.0", "0.10.0", false},
		{"0.10.0", "0.9.0", true},
		{"1.2", "1.1.9", true},
		{"v5.4.1", "5.4.0", true},
		{"0.5.8+mc26.2", "0.5.7+mc26.3", true},
		{"0.5.8+mc26.2", "0.5.8+mc26.3", false},
		{"2.0.0", "2.0.0-rc.1", true},
		{"2.0.0-rc.1", "2.0.0", false},
		{"2.0.0-beta.10", "2.0.0-beta.9", true},
		{"2.0.0-rc1", "2.0.0-Beta2", true},
		// What cannot be compared for sure is as before.
		{"mc26.3-0.6.0-fabric", "mc26.3-0.5.0-fabric", false},
		{"26.3.1+0.5.3", "26.3+0.5.4", false},
		{"26.2-1.5", "26.3-1.4", false},
		{"1.21.1-0.5.3", "1.21-0.5.4", false},
		{"build 90", "build 80", false},
		{"99999999999999999999.0", "1.0", false},
		{"", "1.0", false},
	} {
		from, next := Version{Number: tt.from, Games: []string{"26.3.1", "26.3"}}, Version{Number: tt.next, Games: []string{"26.3"}}
		if got := older(next, from); got != tt.want {
			t.Errorf("%q after %q: older %v", tt.next, tt.from, got)
		}
	}
}
