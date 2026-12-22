// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"strings"
	"unicode"
)

const (
	esc             = '\x1b'
	bell            = '\a'
	cancel          = '\x18' // it ends any sequence, like substitute
	substitute      = '\x1a'
	zeroWidthJoiner = '\u200d' // part of many emoji
	tab             = "    "
	// Characters that show nothing although Unicode does not count them as formatting:
	// joiners, fillers and the empty Braille pattern.
	blanks = "\u034f\u115f\u1160\u17b4\u17b5\u3164\uffa0\u2800"
)

// Sanitize returns s without anything that could control a terminal or change how
// the rest of the line looks: escape sequences, control characters, line breaks
// and invisible characters other than spaces. Whoever shows a line must call it, as part
// of the text comes from players. The result has only valid UTF-8.
func Sanitize(s string) string {
	var b strings.Builder
	in := []rune(s) // what is not valid becomes U+FFFD
	for i := 0; i < len(in); {
		switch r := in[i]; {
		case r == esc:
			i = skipEscape(in, i+1)
		case r >= 0x80 && r <= 0x9f: // the same sequences in a single character
			i = skipSequence(in, i+1, r-0x40)
		case r == '\t':
			b.WriteString(tab)
			i++
		case unicode.IsControl(r), unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) && r != zeroWidthJoiner,
			strings.ContainsRune(blanks, r):
			i++
		default:
			b.WriteRune(r)
			i++
		}
	}
	return b.String()
}

// skipEscape returns where the sequence ends whose ESC is just before i.
func skipEscape(in []rune, i int) int {
	if i < len(in) && in[i] >= 0x40 && in[i] <= 0x5f {
		return skipSequence(in, i+1, in[i])
	}
	for i < len(in) && in[i] >= 0x20 && in[i] <= 0x2f {
		i++
	}
	if i < len(in) && in[i] >= 0x30 && in[i] <= 0x7e {
		i++
	}
	return i
}

// skipSequence returns where a sequence ends whose kind is the character after ESC
// and whose content starts at i. One without an end takes the rest, as it does in
// a terminal.
func skipSequence(in []rune, i int, kind rune) int {
	switch kind {
	case '[':
		for ; i < len(in); i++ {
			switch r := in[i]; {
			case r == cancel || r == substitute:
				return i + 1
			case r == esc || r > 0x7e: // another sequence, or text
				return i
			case r >= 0x40:
				return i + 1
			}
			// Terminals obey control characters here and go on with the sequence.
		}
	case ']', 'P', 'X', '^', '_':
		for ; i < len(in); i++ {
			switch r := in[i]; {
			case r == cancel || r == substitute || r == 0x9c || r == bell && kind == ']':
				return i + 1
			case r == esc: // with the \ that ends this one, or another sequence
				return i
			}
		}
	}
	return i
}
