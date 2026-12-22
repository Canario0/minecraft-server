// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// numberRe is a version number that can be compared: dotted numbers, maybe a test word,
// and what comes after a "+", which does not count.
var numberRe = regexp.MustCompile(`^[vV]?(\d+(?:\.\d+)*)(?:-(?i:(alpha|beta|pre|rc))[.-]?(\d+)?)?(?:\+.*)?$`)

// number is a version number as it is compared.
type number struct {
	parts []int
	word  string // of a test version; in alphabetical order they are in order too
	test  int
}

// numberOf reads the number of v; not ok if it is not one that can be compared, or if it
// may be that of the game, as in 1.21.1+0.5.3: a mod can write anything.
func numberOf(v Version) (n number, ok bool) {
	m := numberRe.FindStringSubmatch(v.Number)
	if m == nil || slices.Contains(v.Games, m[1]) {
		return n, false
	}
	for _, s := range strings.Split(m[1], ".") {
		p, err := strconv.Atoi(s)
		if err != nil {
			return n, false
		}
		n.parts = append(n.parts, p)
	}
	for len(n.parts) > 1 && n.parts[len(n.parts)-1] == 0 { // 1.0 is 1
		n.parts = n.parts[:len(n.parts)-1]
	}
	n.word = strings.ToLower(m[2])
	if m[3] != "" {
		p, err := strconv.Atoi(m[3])
		if err != nil {
			return n, false
		}
		n.test = p
	}
	return n, true
}

// older reports whether the number of next is lower than that of from, if both can be compared.
func older(next, from Version) bool {
	a, ok := numberOf(next)
	b, ok2 := numberOf(from)
	if !ok || !ok2 {
		return false
	}
	switch c := slices.Compare(a.parts, b.parts); {
	case c != 0:
		return c < 0
	case a.word == b.word:
		return a.test < b.test
	case a.word == "" || b.word == "":
		return a.word != "" // a test version comes before its release
	}
	return a.word < b.word
}
