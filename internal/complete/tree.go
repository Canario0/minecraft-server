// Package complete knows the commands of the Minecraft console, as the game itself
// reports them, and completes a line with them.
package complete

import (
	"cmp"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"sync"
)

// Format is the form of Data. What was kept in another one is learnt again: it would
// complete less.
const Format = 2

const (
	// maxCandidates is the most that Complete returns. The longest lists of the game,
	// its recipes and items, have about 2000.
	maxCandidates = 5000
	// maxRedirects is how many redirections a line can follow, so that one that leads
	// back to itself ends.
	maxRedirects = 8
	// maxPaths is how many places of the tree a line can be in at once. An argument
	// takes any word, so with several of them the places multiply.
	maxPaths = 64
)

// Selectors are what an argument of entities takes besides names. One of players
// takes all but the last, which is of any entity.
var Selectors = []string{"@p", "@a", "@r", "@s", "@e"}

// Node is a command or an argument, as Minecraft's commands.json says, without
// what completion does not use.
type Node struct {
	Name    string `json:"n"`
	Literal bool   `json:"l,omitempty"`
	// Values is "players", "entities", which can be players, or the key in Registries
	// of the values of the argument; "" if they are not known.
	Values string `json:"v,omitempty"`
	// Shape is how many words the argument takes: "" one; "xyz", "xz" or "rot", which
	// are coordinates; "rest" all the rest of the line.
	Shape    string   `json:"s,omitempty"`
	Children []*Node  `json:"c,omitempty"`
	Redirect []string `json:"r,omitzero"` // path from the root; empty slice = the root
}

// Data is what completes the commands of one version of the game.
type Data struct {
	Format     int                 `json:"format"`
	Game       string              `json:"game"`
	Root       *Node               `json:"root"`
	Registries map[string][]string `json:"registries"` // only those that some Values uses
}

// rawNode is a node of commands.json. Minecraft 26.3 names the parser of an argument in
// parser, with its properties apart; 26.4 in argument, with the properties beside its
// type.
type rawNode struct {
	Type       string              `json:"type"`
	Children   map[string]*rawNode `json:"children"`
	Executable bool                `json:"executable"`
	Redirect   []string            `json:"redirect"`
	Parser     string              `json:"parser"`
	Properties json.RawMessage     `json:"properties"`
	Argument   json.RawMessage     `json:"argument"`
}

// parser returns the parser of an argument and its properties.
func (r *rawNode) parser() (string, json.RawMessage) {
	if r.Parser != "" || r.Argument == nil {
		return r.Parser, r.Properties
	}
	var a struct {
		Type string `json:"type"`
	}
	if json.Unmarshal(r.Argument, &a) != nil {
		return "", nil
	}
	return a.Type, r.Argument
}

// registry is the one that the properties of an argument name, or "".
func registry(props json.RawMessage) string {
	var p struct {
		Registry string `json:"registry"`
	}
	if json.Unmarshal(props, &p) != nil {
		return ""
	}
	return p.Registry
}

// valuesOf are the parsers whose values are known, and where they are: "players",
// "entities", a registry, or "" for the registry that their properties name.
var valuesOf = map[string]string{
	"minecraft:entity":              "entities", // or players, as its properties say
	"minecraft:game_profile":        "players",
	"minecraft:score_holder":        "entities",
	"minecraft:item_stack":          "minecraft:item",
	"minecraft:item_predicate":      "minecraft:item",
	"minecraft:block_state":         "minecraft:block",
	"minecraft:block_predicate":     "minecraft:block",
	"minecraft:particle":            "minecraft:particle_type",
	"minecraft:dimension":           "minecraft:dimension",
	"minecraft:resource":            "",
	"minecraft:resource_key":        "",
	"minecraft:resource_or_tag":     "",
	"minecraft:resource_or_tag_key": "",
	"minecraft:resource_selector":   "",
}

// fixedValues are the values of the arguments that the game has in its code, and not
// in a registry. They are kept in Registries as "fixed:" and the parser.
var fixedValues = map[string][]string{
	"minecraft:gamemode":          {"adventure", "creative", "spectator", "survival"},
	"brigadier:bool":              {"false", "true"},
	"minecraft:bool":              {"false", "true"},
	"minecraft:entity_anchor":     {"eyes", "feet"},
	"minecraft:heightmap":         {"motion_blocking", "motion_blocking_no_leaves", "ocean_floor", "world_surface"},
	"minecraft:template_mirror":   {"front_back", "left_right", "none"},
	"minecraft:template_rotation": {"180", "clockwise_90", "counterclockwise_90", "none"},
}

// shapeOf are the parsers that take other than one word. A string is greedy if its
// properties say so.
var shapeOf = map[string]string{
	"minecraft:vec3":          "xyz",
	"minecraft:block_pos":     "xyz",
	"minecraft:vec2":          "xz",
	"minecraft:column_pos":    "xz",
	"minecraft:rotation":      "rot",
	"minecraft:message":       "rest",
	"minecraft:greedy_string": "rest",
}

// shapeWords name the words of each shape.
var shapeWords = map[string][]string{
	"xyz": {"x", "y", "z"},
	"xz":  {"x", "z"},
	"rot": {"yaw", "pitch"},
}

// Parse keeps what completion needs of Minecraft's reports commands.json and
// registries.json, and of pack: the ids that the game has in its data, in the form of
// registries.json, or nil. What it does not know, like the arguments of a newer game,
// it keeps without values.
func Parse(game string, commands, registries, pack []byte) (*Data, error) {
	var root *rawNode
	if err := json.Unmarshal(commands, &root); err != nil {
		return nil, err
	}
	if root == nil {
		return nil, errors.New("commands.json has no root")
	}
	var all, data map[string]json.RawMessage
	if err := json.Unmarshal(registries, &all); err != nil {
		return nil, err
	}
	if pack != nil {
		if err := json.Unmarshal(pack, &data); err != nil {
			return nil, err
		}
	}
	if all == nil {
		all = map[string]json.RawMessage{}
	}
	for name, raw := range data {
		if _, known := all[name]; !known {
			all[name] = raw
		}
	}
	d := &Data{Format: Format, Game: game, Registries: map[string][]string{}}
	d.Root = d.convert("", root, all, true)
	return d, nil
}

func (d *Data) convert(name string, r *rawNode, registries map[string]json.RawMessage, isRoot bool) *Node {
	n := &Node{Name: name, Literal: r.Type == "literal"}
	if r.Type == "argument" {
		parser, props := r.parser()
		n.Values = d.values(parser, props, registries)
		n.Shape = shapeOf[parser]
		if parser == "brigadier:string" {
			var p struct {
				Type string `json:"type"`
			}
			if json.Unmarshal(props, &p) == nil && p.Type == "greedy" {
				n.Shape = "rest"
			}
		}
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
func (d *Data) values(parser string, props json.RawMessage, registries map[string]json.RawMessage) string {
	if fixed, ok := fixedValues[parser]; ok {
		key := "fixed:" + parser
		d.Registries[key] = fixed
		return key
	}
	v, ok := valuesOf[parser]
	if parser == "minecraft:entity" {
		var p struct {
			Type        string `json:"type"`         // 26.3
			PlayersOnly bool   `json:"players_only"` // 26.4
		}
		if json.Unmarshal(props, &p) == nil && (p.Type == "players" || p.PlayersOnly) {
			return "players"
		}
	}
	if !ok || v == "players" || v == "entities" {
		return v
	}
	if v == "" {
		if v = registry(props); v == "" {
			return ""
		}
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

// place is a node where a line can be, how many of its words the line has, and how
// many redirections it took to get there.
type place struct {
	node      *Node
	used      int
	redirects int
}

// full reports whether the line has all the words of the node of p.
func (p place) full() bool {
	switch p.node.Shape {
	case "rest":
		return false
	case "":
		return p.used >= 1
	}
	return p.used >= len(shapeWords[p.node.Shape])
}

// Result is what completes the word before the cursor.
type Result struct {
	// Start is where the word begins in the line, in bytes.
	Start int
	// Candidates are literals first, then values, at most 5000; nil if none.
	Candidates []string
	// Hint is what goes there when nothing completes it, such as "<x> <y> <z>" or
	// "<count>", or several, apart with " | "; "" if nothing goes there.
	Hint string
}

// Complete returns what completes the last word of line, which ends at the cursor.
// players may be nil.
func (d *Data) Complete(line string, players []string) Result {
	ws := words(line)
	if strings.HasPrefix(ws[0].text, "/") {
		ws[0].start++
		ws[0].text = ws[0].text[1:]
	}
	last := ws[len(ws)-1]
	r := Result{Start: last.start}
	if d == nil || d.Root == nil {
		return r
	}
	here := []place{{node: d.Root, used: 1}}
	for _, w := range ws[:len(ws)-1] {
		if !slices.ContainsFunc(here, func(p place) bool { return p.node.Shape != "rest" }) {
			break // the rest of the line is all one argument
		}
		if w.text == "" { // two spaces: Minecraft does not take that
			return r
		}
		here = d.next(here, w.text)
		if len(here) == 0 {
			return r
		}
	}
	var literals, values, selectors, hints []string
	for _, p := range here {
		if !p.full() { // the next word of an argument of several
			hints = append(hints, hint(p.node, p.used))
			continue
		}
		for _, c := range d.children(p) {
			switch {
			case c.Literal:
				if strings.HasPrefix(c.Name, last.text) {
					literals = append(literals, c.Name)
				}
				continue
			case c.Values == "players" || c.Values == "entities":
				for _, name := range players {
					if hasPrefixFold(name, last.text) {
						values = append(values, name)
					}
				}
				for _, s := range Selectors {
					if strings.HasPrefix(s, last.text) && (c.Values == "entities" || s != "@e") {
						selectors = append(selectors, s)
					}
				}
			case c.Values != "":
				values = append(values, matching(d.Registries[c.Values], last.text)...)
			}
			hints = append(hints, hint(c, 0))
		}
	}
	// The selectors in their order, each once.
	selectors = slices.DeleteFunc(slices.Clone(Selectors), func(s string) bool { return !slices.Contains(selectors, s) })
	all := append(append(sortedSet(literals), sortedSet(values)...), selectors...)
	if len(all) > 0 {
		r.Candidates = all[:min(len(all), maxCandidates)]
		return r
	}
	var unique []string
	for _, h := range hints {
		if !slices.Contains(unique, h) {
			unique = append(unique, h)
		}
	}
	r.Hint = strings.Join(unique, " | ")
	return r
}

// hint names the words of n that come after the first used ones.
func hint(n *Node, used int) string {
	names := shapeWords[n.Shape]
	if names == nil {
		return "<" + n.Name + ">"
	}
	var b strings.Builder
	for i, name := range names[min(used, len(names)):] {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString("<" + name + ">")
	}
	return b.String()
}

// coordinate is a word that is a coordinate, such as 10, -3.5, ~ or ^2.
var coordinate = regexp.MustCompile(`^[~^]?[-+]?[0-9]*\.?[0-9]*$`)

// next returns the places where w takes a line from here: the next word of an
// argument of several, the literal of that name, or else any argument. A coordinate is
// not taken for a player, so that what follows it is what follows coordinates.
func (d *Data) next(here []place, w string) []place {
	var next []place
	isCoordinate := sync.OnceValue(func() bool { return coordinate.MatchString(w) })
	for _, p := range here {
		if !p.full() {
			next = append(next, place{p.node, p.used + 1, p.redirects})
			continue
		}
		n, redirects := d.resolve(p)
		if n == nil {
			continue
		}
		children := nonNil(n.Children)
		literal := slices.IndexFunc(children, func(c *Node) bool { return c.Literal && c.Name == w })
		for i, c := range children {
			if literal == i || literal < 0 && !c.Literal && !((c.Values == "players" || c.Values == "entities") && isCoordinate()) {
				next = append(next, place{c, 1, redirects})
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

// matching returns the whole ids of a registry that begin with prefix: with their
// namespace if prefix has one, and otherwise without it, so that "diam" finds
// minecraft:diamond.
func matching(entries []string, prefix string) []string {
	var found []string
	named := strings.Contains(prefix, ":")
	for _, e := range entries {
		id := e
		if i := strings.IndexByte(e, ':'); i >= 0 && !named {
			id = e[i+1:]
		}
		if strings.HasPrefix(id, prefix) {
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
