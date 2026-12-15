package complete

import (
	"sort"
	"strings"
)

// Candidates are what completes a word: literals, then the values in order, names of
// players and ids together, then selectors. They are not kept in a list: they are
// walked in the sources each time that some are wanted, so that a registry of
// thousands takes no more memory than one of ten. A nil *Candidates has none.
type Candidates struct {
	literals []string   // sorted, each once
	names    []string   // of players, sorted, each once
	sources  [][]string // registries, sorted, each once, of which those that match go
	prefix   string     // of the word
	named    bool       // prefix has a namespace, and the ids are matched whole
	// The selectors that go: of players, or also those of any entity.
	players, entities bool
	n                 int
	foreign           bool
}

// Len is how many there are.
func (c *Candidates) Len() int {
	if c == nil {
		return 0
	}
	return c.n
}

// Foreign reports whether some is an id with a namespace other than minecraft. Then
// "minecraft:" cannot be left out where they are shown.
func (c *Candidates) Foreign() bool { return c != nil && c.foreign }

// At returns candidate i, or "" if there is none.
func (c *Candidates) At(i int) string {
	w := c.Window(i, 1)
	if len(w) == 0 {
		return ""
	}
	return w[0]
}

// Window returns at most n candidates from the one at from.
func (c *Candidates) Window(from, n int) []string {
	if c == nil || from < 0 || n <= 0 || from >= c.n {
		return nil
	}
	out := make([]string, 0, min(n, c.n-from))
	i := 0
	c.walk(func(s string) bool {
		if i >= from {
			out = append(out, s)
		}
		i++
		return len(out) < n
	})
	return out
}

// Slice returns all of them, in a list that it makes; nil if there are none.
func (c *Candidates) Slice() []string { return c.Window(0, c.Len()) }

// match reports whether an id of a registry completes the word.
func (c *Candidates) match(id string) bool {
	if !c.named {
		if i := strings.IndexByte(id, ':'); i >= 0 {
			id = id[i+1:]
		}
	}
	return strings.HasPrefix(id, c.prefix)
}

// walk gives each candidate in order to yield until it returns false. It makes nothing.
func (c *Candidates) walk(yield func(string) bool) {
	for _, l := range c.literals {
		if !yield(l) {
			return
		}
	}
	// The values are a merge of the names and of the ids of the sources, each in order:
	// pos is the next one of each source that matches.
	var room [8]int
	pos := room[:0]
	if len(c.sources) > len(room) {
		pos = make([]int, 0, len(c.sources))
	}
	for _, src := range c.sources {
		at := 0
		if c.named { // those that match are together
			at = sort.SearchStrings(src, c.prefix)
		}
		pos = append(pos, at)
	}
	next := func(k int) {
		src := c.sources[k]
		for pos[k] < len(src) && !c.match(src[pos[k]]) {
			if c.named { // past them
				pos[k] = len(src)
				break
			}
			pos[k]++
		}
	}
	for k := range c.sources {
		next(k)
	}
	name, last, seen := 0, "", false
	for {
		best, from := "", -2 // -1 is the names
		if name < len(c.names) {
			best, from = c.names[name], -1
		}
		for k, src := range c.sources {
			if pos[k] < len(src) && (from == -2 || src[pos[k]] < best) {
				best, from = src[pos[k]], k
			}
		}
		if from == -2 {
			break
		}
		if from == -1 {
			name++
		} else {
			pos[from]++
			next(from)
		}
		if seen && best == last {
			continue
		}
		last, seen = best, true
		if !yield(best) {
			return
		}
	}
	for _, s := range Selectors {
		if (c.entities || c.players && !entityOnly(s)) && strings.HasPrefix(s, c.prefix) {
			if !yield(s) {
				return
			}
		}
	}
}

// entityOnly is a selector that can be of entities that are not players.
func entityOnly(selector string) bool { return selector == "@e" || selector == "@n" }

// count walks them once, for how many there are and whether some is foreign.
func (c *Candidates) count() {
	c.n = 0
	c.walk(func(s string) bool {
		c.n++
		if i := strings.IndexByte(s, ':'); i > 0 && s[:i] != "minecraft" && !strings.HasPrefix(s, "@") {
			c.foreign = true
		}
		return true
	})
}
