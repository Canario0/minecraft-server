// Package complete knows the commands of the Minecraft console, as the game itself
// reports them, and completes a line with them.
package complete

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
)

const (
	// maxCandidates is the most that Complete returns.
	maxCandidates = 200
	// maxRedirects is how many redirections a line can follow, so that one that leads
	// back to itself ends.
	maxRedirects = 8
	// maxPaths is how many places of the tree a line can be in at once. An argument
	// takes any word, so with several of them the places multiply.
	maxPaths = 64
)

// Node is a command or an argument, as Minecraft's commands.json says, without
// what completion does not use.
type Node struct {
	Name     string   `json:"n"`
	Literal  bool     `json:"l,omitempty"`
	Values   string   `json:"v,omitempty"` // "players" or a registry such as "minecraft:item"; "" none
	Children []*Node  `json:"c,omitempty"`
	Redirect []string `json:"r,omitzero"` // path from the root; empty slice = the root
}

// Data is what completes the commands of one version of the game.
type Data struct {
	Game       string              `json:"game"`
	Root       *Node               `json:"root"`
	Registries map[string][]string `json:"registries"` // only those that some Values uses
}

// rawNode is a node of commands.json.
type rawNode struct {
	Type       string              `json:"type"`
	Children   map[string]*rawNode `json:"children"`
	Executable bool                `json:"executable"`
	Redirect   []string            `json:"redirect"`
	Parser     string              `json:"parser"`
	Properties json.RawMessage     `json:"properties"`
}

// valuesOf are the parsers whose values are known, and where they are.
var valuesOf = map[string]string{
	"minecraft:entity":          "players",
	"minecraft:game_profile":    "players",
	"minecraft:item_stack":      "minecraft:item",
	"minecraft:item_predicate":  "minecraft:item",
	"minecraft:block_state":     "minecraft:block",
	"minecraft:block_predicate": "minecraft:block",
	"minecraft:resource":        "",
	"minecraft:resource_key":    "",
	"minecraft:resource_or_tag": "",
}

// Parse keeps what completion needs of Minecraft's reports commands.json and
// registries.json. What it does not know, like the arguments of a newer game, it
// keeps without values.
func Parse(game string, commands, registries []byte) (*Data, error) {
	var root *rawNode
	if err := json.Unmarshal(commands, &root); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, errors.New("commands.json has no root")
	}
	var all map[string]json.RawMessage
	if err := json.Unmarshal(registries, &all); err != nil {
		return nil, err
	}
	d := &Data{Game: game, Registries: map[string][]string{}}
	d.Root = d.convert("", root, all, true)
	return d, nil
}

func (d *Data) convert(name string, r *rawNode, registries map[string]json.RawMessage, isRoot bool) *Node {
	n := &Node{Name: name, Literal: r.Type == "literal"}
	if r.Type == "argument" {
		n.Values = d.values(r, registries)
	}
	for _, key := range slices.Sorted(mapKeys(r.Children)) {
		c := r.Children[key]
		if c == nil || c.Type != "literal" && c.Type != "argument" {
			continue // a kind of node that this version does not know
		}
		n.Children = append(n.Children, d.convert(key, c, registries, false))
	}
	switch {
	case r.Redirect != nil:
		n.Redirect = r.Redirect
	case !isRoot && len(r.Children) == 0 && !r.Executable:
		// Such a node only makes sense as a redirection, and the report leaves out the
		// path when it is the root, as in "execute run".
		n.Redirect = []string{}
	}
	return n
}

// values says where the values of an argument are, and keeps them, or "".
func (d *Data) values(r *rawNode, registries map[string]json.RawMessage) string {
	v, ok := valuesOf[r.Parser]
	if !ok || v == "players" {
		return v
	}
	if v == "" {
		var p struct {
			Registry string `json:"registry"`
		}
		if json.Unmarshal(r.Properties, &p) != nil {
			return ""
		}
		v = p.Registry
	}
	if _, kept := d.Registries[v]; kept {
		return v
	}
	var reg struct {
		Entries map[string]json.RawMessage `json:"entries"`
	}
	if json.Unmarshal(registries[v], &reg) != nil || len(reg.Entries) == 0 {
		return ""
	}
	d.Registries[v] = slices.Sorted(mapKeys(reg.Entries))
	return v
}

func mapKeys[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

// word is part of a line, and where it begins.
type word struct {
	start int
	text  string
}

// words splits line at the spaces that are not between quotes or brackets, as
// Minecraft reads selectors like @a[tag=x, limit=1]. The last word is the one under
// completion, and is empty if line ends with a space.
func words(line string) []word {
	var all []word
	start, depth := 0, 0
	var quote byte
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case quote != 0:
			if c == '\\' {
				i++
			} else if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '[' || c == '{':
			depth++
		case (c == ']' || c == '}') && depth > 0:
			depth--
		case c == ' ' && depth == 0:
			all = append(all, word{start, line[start:i]})
			start = i + 1
		}
	}
	return append(all, word{start, line[start:]})
}

// place is a node where a line can be, and how many redirections it took to get there.
type place struct {
	node      *Node
	redirects int
}

// Complete returns where the word under completion begins in line and its
// candidates, literals first, at most 200. players may be nil. The start is in
// bytes.
func (d *Data) Complete(line string, players []string) (start int, candidates []string) {
	ws := words(line)
	if strings.HasPrefix(ws[0].text, "/") {
		ws[0].start++
		ws[0].text = ws[0].text[1:]
	}
	last := ws[len(ws)-1]
	if d == nil || d.Root == nil {
		return last.start, nil
	}
	here := []place{{node: d.Root}}
	for _, w := range ws[:len(ws)-1] {
		if w.text == "" { // two spaces: Minecraft does not take that
			return last.start, nil
		}
		here = d.next(here, w.text)
		if len(here) == 0 {
			return last.start, nil
		}
	}
	var literals, values []string
	for _, p := range here {
		for _, c := range d.children(p) {
			switch {
			case c.Literal:
				if strings.HasPrefix(c.Name, last.text) {
					literals = append(literals, c.Name)
				}
			case c.Values == "players":
				for _, name := range players {
					if hasPrefixFold(name, last.text) {
						values = append(values, name)
					}
				}
			case c.Values != "":
				values = append(values, matching(d.Registries[c.Values], last.text)...)
			}
		}
	}
	all := append(sortedSet(literals), sortedSet(values)...)
	if len(all) == 0 {
		return last.start, nil
	}
	return last.start, all[:min(len(all), maxCandidates)]
}

// next returns the places where w takes a line from here: the literal of that name, or
// else any argument.
func (d *Data) next(here []place, w string) []place {
	var next []place
	for _, p := range here {
		n, redirects := d.resolve(p)
		if n == nil {
			continue
		}
		children := nonNil(n.Children)
		literal := slices.IndexFunc(children, func(c *Node) bool { return c.Literal && c.Name == w })
		for i, c := range children {
			if literal == i || literal < 0 && !c.Literal {
				next = append(next, place{c, redirects})
			}
		}
	}
	return next[:min(len(next), maxPaths)]
}

// children returns those of the node of p, or of where it leads.
func (d *Data) children(p place) []*Node {
	n, _ := d.resolve(p)
	if n == nil {
		return nil
	}
	return nonNil(n.Children)
}

// resolve follows the redirections of the node of p. It returns nil if they lead
// nowhere or too far, and otherwise how many the line has followed.
func (d *Data) resolve(p place) (*Node, int) {
	n, redirects := p.node, p.redirects
	for n != nil && n.Redirect != nil {
		if redirects >= maxRedirects {
			return nil, redirects
		}
		n, redirects = d.find(n.Redirect), redirects+1
	}
	return n, redirects
}

// find returns the node at path, which has a literal at each step, or nil.
func (d *Data) find(path []string) *Node {
	n := d.Root
	for _, name := range path {
		i := slices.IndexFunc(n.Children, func(c *Node) bool { return c != nil && c.Literal && c.Name == name })
		if i < 0 {
			return nil
		}
		n = n.Children[i]
	}
	return n
}

func nonNil(nodes []*Node) []*Node {
	if !slices.Contains(nodes, nil) {
		return nodes
	}
	return slices.DeleteFunc(slices.Clone(nodes), func(n *Node) bool { return n == nil })
}

// matching returns the entries of a registry that begin with prefix. Those of
// Minecraft go without "minecraft:", unless prefix has a namespace.
func matching(entries []string, prefix string) []string {
	var found []string
	for _, e := range entries {
		if short, ok := strings.CutPrefix(e, "minecraft:"); ok && !strings.Contains(prefix, ":") {
			e = short
		}
		if strings.HasPrefix(e, prefix) {
			found = append(found, e)
		}
	}
	return found
}

func hasPrefixFold(s, prefix string) bool {
	return len(s) >= len(prefix) && strings.EqualFold(s[:len(prefix)], prefix)
}

func sortedSet(s []string) []string {
	slices.SortFunc(s, cmp.Compare)
	return slices.Compact(s)
}
