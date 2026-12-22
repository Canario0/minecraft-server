// SPDX-License-Identifier: GPL-3.0-only

package mods

import (
	"cmp"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const (
	// alternatives joins the ranges of a list, of which one is enough.
	alternatives = " || "
	// unreadable is the range of a jar that says it in a way that cannot be read.
	unreadable = "?"
)

// Satisfies reports whether version is in rng, a range as Fabric writes them, with
// " || " between alternatives; known is false if either cannot be read for sure.
func Satisfies(version, rng string) (ok, known bool) {
	known = true
	for alternative := range strings.SplitSeq(rng, strings.TrimSpace(alternatives)) {
		in, sure := satisfiesAll(version, alternative)
		if in && sure {
			return true, true
		}
		known = known && sure
	}
	return false, known
}

// satisfiesAll is Satisfies for predicates joined by spaces, which must all hold.
func satisfiesAll(version, predicates string) (ok, known bool) {
	ok = true
	for p := range strings.SplitSeq(predicates, " ") {
		if p == "" || p == "*" {
			continue
		}
		in, sure := satisfiesOne(version, p)
		if !sure {
			return false, false
		}
		ok = ok && in
	}
	return ok, true
}

func satisfiesOne(version, predicate string) (ok, known bool) {
	v, ok := semverOf(version)
	if !ok {
		return false, false
	}
	operator := ""
	for _, o := range []string{">=", "<=", ">", "<", "=", "~", "^"} {
		if rest, found := strings.CutPrefix(predicate, o); found {
			operator, predicate = o, rest
			break
		}
	}
	if prefix, found := wildcard(predicate); found {
		w, ok := semverOf(prefix)
		if !ok || w.test || operator != "" && operator != "=" {
			return false, false
		}
		return v.same(w, len(w.parts)), true
	}
	w, ok := semverOf(predicate)
	if !ok {
		return false, false
	}
	switch c := v.compare(w); operator {
	case ">=":
		return c >= 0, true
	case "<=":
		return c <= 0, true
	case ">":
		return c > 0, true
	case "<":
		return c < 0, true
	case "~":
		return c >= 0 && v.same(w, 2), true
	case "^":
		return c >= 0 && v.same(w, 1), true
	default:
		return c == 0, true
	}
}

var wildcardRe = regexp.MustCompile(`^([^+]*?)(?:\.[xX*])+(?:\+.*)?$`)

// wildcard is what comes before the x of 1.2.x.
func wildcard(s string) (prefix string, ok bool) {
	m := wildcardRe.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	return m[1], true
}

// semver is a semantic version as Fabric reads them: with any count of numbers, and
// with 1.2- before any other test version of 1.2.
type semver struct {
	parts []int
	test  bool     // it has a "-"
	words []string // what comes after it, between dots
}

var testRe = regexp.MustCompile(`^(?:[-0-9A-Za-z]+(?:\.[-0-9A-Za-z]+)*)?$`)

func semverOf(s string) (v semver, ok bool) {
	s, _, _ = strings.Cut(s, "+")
	numbers, words, test := strings.Cut(s, "-")
	if !testRe.MatchString(words) {
		return v, false
	}
	for n := range strings.SplitSeq(numbers, ".") {
		p, err := strconv.ParseUint(n, 10, 31)
		if err != nil {
			return v, false
		}
		v.parts = append(v.parts, int(p))
	}
	v.test = test
	if words != "" {
		v.words = strings.Split(words, ".")
	}
	return v, true
}

// part is the number at i, 0 if it is not written.
func (v semver) part(i int) int {
	if i < len(v.parts) {
		return v.parts[i]
	}
	return 0
}

// same reports whether the first n numbers of both are equal.
func (v semver) same(w semver, n int) bool {
	for i := range n {
		if v.part(i) != w.part(i) {
			return false
		}
	}
	return true
}

func (v semver) compare(w semver) int {
	for i := range max(len(v.parts), len(w.parts)) {
		if c := cmp.Compare(v.part(i), w.part(i)); c != 0 {
			return c
		}
	}
	switch {
	case v.test && !w.test:
		return -1
	case !v.test && w.test:
		return 1
	}
	return slices.CompareFunc(v.words, w.words, compareWords)
}

var wholeRe = regexp.MustCompile(`^(?:0|[1-9][0-9]*)$`)

// compareWords orders numbers by value and before the rest, which go by their letters.
func compareWords(a, b string) int {
	switch x, y := wholeRe.MatchString(a), wholeRe.MatchString(b); {
	case x && y:
		return cmp.Or(cmp.Compare(len(a), len(b)), strings.Compare(a, b))
	case x:
		return -1
	case y:
		return 1
	}
	return strings.Compare(a, b)
}
