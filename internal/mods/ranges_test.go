// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"testing"

	"github.com/Canario0/minecraft-server/internal/mods"
)

func TestSatisfies(t *testing.T) {
	const yes, no, unknown = "yes", "no", "unknown"
	for _, tt := range []struct{ version, rng, want string }{
		{"1.2.3", "*", yes},
		{"1.2.3", "", yes},
		{"build 7", "*", yes},
		{"1.2.3", "1.2.3", yes},
		{"1.2.3", "=1.2.3", yes},
		{"1.2", "=1.2.0", yes},
		{"1.2.3", "=1.2.4", no},
		{"1.2.3+26.3", "=1.2.3+26.4", yes},
		{"1.10", ">=1.9", yes},
		{"1.9", ">=1.10", no},
		{"1.9", ">1.9", no},
		{"1.9.1", ">1.9", yes},
		{"1.9", "<=1.9", yes},
		{"1.9.1", "<=1.9", no},
		{"1.9", "<1.9", no},
		{"1.8", "<1.9", yes},

		{"1.2.9", "~1.2.3", yes},
		{"1.2.2", "~1.2.3", no},
		{"1.3.0", "~1.2.3", no},
		{"1.0.5", "~1", yes},
		{"1.1", "~1", no},
		{"26.4", "~26.4-", yes},
		{"26.4-rc.1", "~26.4-", yes},
		{"26.4-rc.1", "~26.4", no},
		{"26.5", "~26.4-", no},
		{"1.9", "^1.2.3", yes},
		{"1.2", "^1.2.3", no},
		{"1.2.3", "^1.2.3", yes},
		{"2.0", "^1.2.3", no},
		{"0.9", "^0.5", yes},

		{"1.2.9", "1.2.x", yes},
		{"1.2", "1.2.X", yes},
		{"1.2-beta", "=1.2.*", yes},
		{"1.3", "1.2.x", no},
		{"1.9", "1.x", yes},
		{"1.9", "1.x.x", yes},
		{"2.0", "1.x", no},
		{"1.2.3.4", "1.2.3.x", yes},
		{"1.2.4", "1.2.3.x", no},
		{"1.2.3", ">=1.2.x", unknown},
		{"1.2.3", "1.x.3", unknown},
		{"1.2.3", "x", unknown},
		{"1.2.3", "x.x", unknown},
		{"1.2.3", "1.x-beta", unknown},

		{"1.5", ">=1.2 <2", yes},
		{"1.5", "  >=1.2   * ", yes},
		{"2.0", ">=1.2 <2", no},
		{"2.0-beta", ">=1.2 <2", yes},
		{"2.0-beta", ">=1.2 <2-", no},
		{"1.5", ">= 1.2", unknown},
		{"1.0", ">=1.2 <new", unknown},

		{"26.1", "1.x || 26.1", yes},
		{"26.2", "1.x || 26.1", no},
		{"26.1", "23w13a || 26.1", yes},
		{"26.2", "23w13a || 26.1", unknown},

		{"1.0-alpha", "<1.0-beta", yes},
		{"1.0-beta.2", "<1.0-beta.10", yes},
		{"1.0-beta", "<1.0-beta.1", yes},
		{"1.0-1", "<1.0-beta", yes},
		{"1.0-beta", ">1.0-1", yes},
		{"1.0-beta.1", "=1.0-beta.1", yes},
		{"1.0-", "<1.0-0", yes},

		{"build 7", ">=1", unknown},
		{"", ">=1", unknown},
		{"v1.2", ">=1", unknown},
		{"1.2.x", ">=1", unknown},
		{"1.2.3", "[1.2,2.0)", unknown},
		{"1.2.3", "==1.2.3", unknown},
		{"1.2.3", "!=1.2.3", unknown},
		{"1.2.3", "1.2.", unknown},
		{"1.2.3", ".1", unknown},
		{"1.2.3", "99999999999", unknown},
		{"1.2.3", ">=1.2-a..b", unknown},
		{"1.2.3", ">=1.2-é", unknown},
		{"1.2.3", "?", unknown},
	} {
		got := unknown
		if ok, known := mods.Satisfies(tt.version, tt.rng); ok && !known {
			t.Errorf("Satisfies(%q, %q) is true and unknown", tt.version, tt.rng)
		} else if known {
			got = map[bool]string{true: yes, false: no}[ok]
		}
		if got != tt.want {
			t.Errorf("Satisfies(%q, %q) = %s, want %s", tt.version, tt.rng, got, tt.want)
		}
	}
}
