// SPDX-License-Identifier: GPL-3.0-only

package i18n

import (
	"strings"
	"unicode/utf8"
)

const ellipsis = "…"

// Clip returns the beginning of s, of at most limit bytes, ending in "…" if it cuts, and
// without breaking a character.
func Clip(s string, limit int) string {
	if len(s) <= limit {
		return strings.ToValidUTF8(s, "")
	}
	end := limit - len(ellipsis)
	if end < 0 {
		return ""
	}
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return strings.ToValidUTF8(s[:end], "") + ellipsis
}
