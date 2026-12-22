// SPDX-License-Identifier: GPL-3.0-only

package complete

import (
	"archive/zip"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// slice returns all of them, in a list that it makes; nil if there are none.
func (c *Candidates) slice() []string { return c.Window(0, c.Len()) }

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// fixtures are what the server jar of a version reports, and what its own data has:
// testdata for 26.3 and testdata/26.4 for 26.4. testdata/SOURCE says how they were
// made.
func fixtures(t *testing.T, dir string) (commands, registries, pack []byte) {
	t.Helper()
	read := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join(dir, name))
		must(t, err)
		return b
	}
	return read("commands.json"), read("registries.json"), read("pack.json")
}

func parsed(t *testing.T, dir, game string) *Data {
	t.Helper()
	commands, registries, pack := fixtures(t, dir)
	d, err := Parse(game, commands, registries, pack)
	must(t, err)
	return d
}

func child(n *Node, name string) *Node {
	for _, c := range n.Children {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestParseKeepsWhatCompletes(t *testing.T) {
	commands, registries, pack := fixtures(t, "testdata")
	// A registry that no command uses.
	var all map[string]json.RawMessage
	must(t, json.Unmarshal(registries, &all))
	all["minecraft:villager_type"] = json.RawMessage(`{"default": "minecraft:plains", "entries": {"minecraft:plains": {"protocol_id": 0}}, "protocol_id": 9}`)
	registries, err := json.Marshal(all)
	must(t, err)

	d, err := Parse("26.3", commands, registries, pack)
	must(t, err)
	if d.Game != "26.3" || d.Format != Format {
		t.Errorf("game %q, format %d", d.Game, d.Format)
	}
	give := child(d.Root, "give")
	if give == nil || !give.Literal || len(give.Children) != 1 {
		t.Fatalf("give %+v", give)
	}
	targets := give.Children[0]
	if targets.Literal || targets.Values != "players" || len(targets.Children) != 1 {
		t.Fatalf("targets %+v", targets)
	}
	if item := targets.Children[0]; item.Values != "minecraft:item" {
		t.Errorf("item %+v", item)
	}
	if count := targets.Children[0].Children[0]; count.Values != "" || count.Name != "count" {
		t.Errorf("count %+v", count)
	}
	if _, kept := d.Registries["minecraft:villager_type"]; kept {
		t.Error("a registry that no command uses is kept")
	}
	for _, name := range []string{"minecraft:item", "minecraft:block", "minecraft:entity_type", "minecraft:mob_effect", "minecraft:enchantment", "minecraft:dimension", "fixed:minecraft:gamemode"} {
		if list := d.Registries[name]; len(list) == 0 || !slices.IsSorted(list) {
			t.Errorf("%s: %q", name, list)
		}
	}
	if items := d.Registries["minecraft:item"]; !slices.Contains(items, "minecraft:diamond") {
		t.Errorf("items %q", items)
	}
	// Aliases and the run of execute lead elsewhere; the root is an empty path.
	if tp := child(d.Root, "tp"); tp == nil || !slices.Equal(tp.Redirect, []string{"teleport"}) {
		t.Errorf("tp %+v", tp)
	}
	run := child(child(d.Root, "execute"), "run")
	if run == nil || run.Redirect == nil || len(run.Redirect) != 0 {
		t.Fatalf("run %+v", run)
	}
	// That survives the trip to the cache and to the client.
	data, err := json.Marshal(d)
	must(t, err)
	var back Data
	must(t, json.Unmarshal(data, &back))
	if run := child(child(back.Root, "execute"), "run"); run == nil || run.Redirect == nil {
		t.Errorf("after JSON, run %+v", run)
	}
	if r := back.Complete("execute run li", nil); r.Start != 12 || !slices.Equal(r.Candidates.slice(), []string{"list"}) {
		t.Errorf("after JSON: %+v", r)
	}
	if r := back.Complete("tp 1 ", nil); r.Hint != "<y> <z>" {
		t.Errorf("after JSON: %+v", r)
	}
	if back.Format != Format {
		t.Errorf("after JSON, format %d", back.Format)
	}
}

var (
	selectors        = []string{"@p", "@a", "@r", "@s", "@e", "@n"}
	playersSelectors = selectors[:4]
)

// with are names and the selectors of entities; players, of players.
func with(names ...string) []string    { return append(names, selectors...) }
func players(names ...string) []string { return append(names, playersSelectors...) }

// completions are what both versions complete in the same way.
var completions = []struct {
	line  string
	start int
	want  []string // the first ones
	all   bool     // and no more
	hint  string
}{
	{line: "wh", want: []string{"whitelist"}, all: true},
	{line: "/wh", start: 1, want: []string{"whitelist"}, all: true},
	{line: "whitelist ", start: 10, want: []string{"add", "list", "off", "on", "reload", "remove"}, all: true},
	{line: "whitelist add ", start: 14, want: players("Ana", "Luis"), all: true},
	{line: "whitelist add l", start: 14, want: []string{"Luis"}, all: true},
	{line: "whitelist remove @", start: 17, want: playersSelectors, all: true},
	{line: "op ", start: 3, want: players("Ana", "Luis"), all: true},
	{line: "op An", start: 3, want: []string{"Ana"}, all: true},
	{line: "give A", start: 5, want: []string{"Ana"}, all: true},
	{line: "give a", start: 5, want: []string{"Ana"}, all: true},
	{line: "give @", start: 5, want: playersSelectors, all: true},
	{line: "give Ana diam", start: 9, want: []string{"minecraft:diamond", "minecraft:diamond_axe"}},
	{line: "give Ana minecraft:diam", start: 9, want: []string{"minecraft:diamond", "minecraft:diamond_axe"}},
	{line: "give Ana mine", start: 9, want: []string{"minecraft:minecart"}},
	{line: "give Ana minecraft:diamond ", start: 27, hint: "<count>"},
	{line: "give Ana minecraft:diamond 6", start: 27, hint: "<count>"},
	{line: "give Ana nothing_like_this", start: 9, hint: "<item>"},
	{line: "gamemode ", start: 9, want: []string{"adventure", "creative", "spectator", "survival"}, all: true},
	{line: "gamemode cr", start: 9, want: []string{"creative"}, all: true},
	{line: "gamemode creative ", start: 18, want: players("Ana", "Luis"), all: true},
	{line: "effect give @", start: 12, want: selectors, all: true},
	{line: "tp ", start: 3, want: with("Ana", "Luis"), all: true},
	{line: "tp 1", start: 3, hint: "<destination> | <x> <y> <z> | <targets>"},
	{line: "tp ~1 ", start: 6, hint: "<y> <z>"},
	{line: "tp 10 64", start: 6, hint: "<y> <z>"},
	{line: "tp 10 64 ", start: 9, hint: "<z>"},
	{line: "tp 10 64 -3 ", start: 12},
	{line: "tp Ana ", start: 7, want: with("Ana", "Luis")},
	{line: "teleport Ana 1 2 3 ", start: 19, want: []string{"facing"}},
	{line: "teleport Ana 1 2 3 f", start: 19, want: []string{"facing"}, all: true},
	{line: "effect ", start: 7, want: []string{"clear", "give"}, all: true},
	{line: "effect give Ana spe", start: 16, want: []string{"minecraft:speed"}, all: true},
	{line: "effect give Ana minecraft:speed ", start: 32, want: []string{"infinite"}, all: true},
	{line: "effect give Ana minecraft:speed 30 ", start: 35, hint: "<amplifier>"},
	{line: "effect give Ana minecraft:speed 30 1 ", start: 37, want: []string{"false", "true"}, all: true},
	{line: "execute run li", start: 12, want: []string{"list"}, all: true},
	{line: "execute as Ana run li", start: 19, want: []string{"list"}, all: true},
	{line: "execute as @a at @s run give @s diam", start: 32, want: []string{"minecraft:diamond"}},
	{line: "execute in ", start: 11, want: []string{"minecraft:overworld", "minecraft:the_end", "minecraft:the_nether"}, all: true},
	{line: "execute in the_n", start: 11, want: []string{"minecraft:the_nether"}, all: true},
	{line: "enchant Ana sharp", start: 12, want: []string{"minecraft:sharpness"}, all: true},
	{line: "say ", start: 4, hint: "<message>"},
	{line: "team modify red color ", start: 22, want: []string{"reset", "aqua", "black", "blue"}},
	{line: "team modify red color dark_", start: 22, want: []string{"dark_aqua", "dark_blue", "dark_gray", "dark_green", "dark_purple", "dark_red"}, all: true},
	{line: "scoreboard objectives setdisplay below", start: 33, want: []string{"below_name"}, all: true},
	{line: "scoreboard objectives setdisplay sidebar.team.g", start: 33, want: []string{"sidebar.team.gold", "sidebar.team.gray", "sidebar.team.green"}, all: true},
	{line: "scoreboard players operation @s points ", start: 39, want: []string{"%=", "*=", "+=", "-=", "/=", "<", "=", ">", "><"}, all: true},
	{line: "swing @s mainhand ", start: 18, want: []string{"none", "stab", "whack"}, all: true},
	{line: "execute anchored ", start: 17, want: []string{"eyes", "feet"}, all: true},
	{line: "say hello wor", start: 10, hint: "<message>"},
	{line: "say hello  wor", start: 11, hint: "<message>"},
	{line: "zzz ", start: 4},
	{line: "list zzz ", start: 9},
}

func TestComplete(t *testing.T) {
	for _, v := range []struct{ dir, game string }{{"testdata", "26.3"}, {filepath.Join("testdata", "26.4"), "26.4"}} {
		d := parsed(t, v.dir, v.game)
		for _, tt := range completions {
			r := d.Complete(tt.line, []string{"Ana", "Luis"})
			got := r.Candidates.slice()
			if r.Candidates.Len() != len(got) || r.Candidates != nil && len(got) == 0 {
				t.Errorf("%s %q: %d candidates, %d walked", v.game, tt.line, r.Candidates.Len(), len(got))
			}
			if r.Start != tt.start || len(got) < len(tt.want) || !slices.Equal(got[:len(tt.want)], tt.want) ||
				tt.all && len(got) != len(tt.want) || len(tt.want) == 0 && got != nil || r.Hint != tt.hint {
				t.Errorf("%s %q: %d %.8q %q, want %d %q %q", v.game, tt.line, r.Start, got, r.Hint, tt.start, tt.want, tt.hint)
			}
		}
		// Whole ids, each one once, and literals before values.
		if r := d.Complete("give Ana dia", nil); slices.ContainsFunc(r.Candidates.slice(), func(s string) bool { return !strings.HasPrefix(s, "minecraft:dia") }) {
			t.Errorf("%s give: %q", v.game, r.Candidates.slice())
		}
		if r := d.Complete("give A", nil); r.Candidates != nil || r.Hint != "<targets>" {
			t.Errorf("%s without players: %+v", v.game, r)
		}
		// The booleans of game rules.
		if r := d.Complete("gamerule keep_inventory ", nil); !slices.Equal(r.Candidates.slice(), []string{"false", "true"}) {
			t.Errorf("%s gamerule: %+v", v.game, r)
		}
	}
}

func TestCompleteUnknownParsersAndLoops(t *testing.T) {
	commands := []byte(`{"type": "root", "children": {
		"future": {"type": "literal", "children": {"thing": {"type": "argument", "parser": "minecraft:future_thing", "properties": {"shape": [1, {"x": null}]},
			"children": {"next": {"type": "literal", "executable": true}}}}},
		"newer": {"type": "literal", "children": {"thing": {"type": "argument", "argument": {"type": "minecraft:future_thing", "x": [1]},
			"children": {"next": {"type": "literal", "executable": true}}}}},
		"broken": {"type": "literal", "children": {"thing": {"type": "argument", "argument": 7, "executable": true}}},
		"self": {"type": "literal", "redirect": ["self"]},
		"ping": {"type": "literal", "redirect": ["pong"]},
		"pong": {"type": "literal", "redirect": ["ping"]},
		"lost": {"type": "literal", "redirect": ["no", "such", "path"]},
		"deep": {"type": "literal", "children": {"again": {"type": "literal", "redirect": ["deep"]}, "end": {"type": "literal", "executable": true}}},
		"odd": {"type": "argument", "parser": "minecraft:resource", "properties": {"registry": 7}, "executable": true},
		"weird": {"type": "something_new", "children": {"x": {"type": "literal", "executable": true}}},
		"say": {"type": "literal", "children": {"message": {"type": "argument", "parser": "minecraft:message", "executable": true}}}
	}}`)
	registries := []byte(`{"minecraft:item": {"entries": {"minecraft:stone": {"protocol_id": 1}}}, "minecraft:odd": 5}`)
	d, err := Parse("99.1", commands, registries, nil)
	must(t, err)
	for _, tt := range []struct {
		line string
		want []string
	}{
		{"future ", nil},
		{"future x ", []string{"next"}},
		{"future x n", []string{"next"}},
		{"newer x ", []string{"next"}},
		{"broken ", nil},
		{"self ", nil},
		{"self self self self self self self self self self ", nil},
		{"ping ", nil},
		{"ping a b c d e f g h i j k l ", nil},
		{"lost ", nil},
		{"lost x", nil},
		{"deep again again e", []string{"end"}},
		{"deep again again again again again again again again again e", nil},
		{"weird ", nil},
		{"say " + strings.Repeat("a ", 10_000), nil},
		{strings.Repeat("[", 10_000), nil},
		{"\"unended ", nil},
	} {
		// What it takes is bounded by the tree, not by the line: a message takes the rest
		// of the line at once, and redirections end.
		r, steps := d.complete(tt.line, []string{"Ana"})
		if steps > maxSteps {
			t.Errorf("%.40q took %d steps", tt.line, steps)
		}
		if !slices.Equal(r.Candidates.slice(), tt.want) {
			t.Errorf("%.40q: %q, want %q", tt.line, r.Candidates.slice(), tt.want)
		}
	}
	if r := d.Complete("future ", nil); r.Hint != "<thing>" {
		t.Errorf("future: %+v", r)
	}
	// What a client may get that is not well made.
	for _, broken := range []*Data{nil, {}, {Root: &Node{Children: []*Node{nil, {Name: "x", Literal: true, Redirect: []string{"x"}}}}},
		{Root: &Node{Children: []*Node{{Name: "x", Shape: "xyz", Values: "nowhere"}}}}} {
		broken.Complete("x x x ", nil)
		broken.Complete("", nil)
	}
	for _, bad := range []string{``, `[]`, `{"type": "root", "children": 5}`, `null`} {
		if _, err := Parse("1", []byte(bad), registries, nil); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if _, err := Parse("1", commands, []byte(`[`), nil); err == nil {
		t.Error("bad registries: no error")
	}
	if _, err := Parse("1", commands, registries, []byte(`[`)); err == nil {
		t.Error("bad pack: no error")
	}
}

// thingsRegistry is a registry of items with n entries.
func thingsRegistry(n int) []byte {
	var entries []string
	for i := range n {
		entries = append(entries, fmt.Sprintf(`"minecraft:thing_%05d": {"protocol_id": %d}`, i, i))
	}
	return []byte(`{"minecraft:item": {"entries": {` + strings.Join(entries, ",") + `}}}`)
}

// The candidates are walked when they are wanted, never all kept: a Tab takes as much
// memory with 10 000 of them as with 100, and only the window that is shown is made.
func TestCandidatesAreLazy(t *testing.T) {
	commands, _, _ := fixtures(t, "testdata")
	d, err := Parse("26.3", commands, thingsRegistry(10_000), nil)
	must(t, err)
	for _, line := range []string{"give Ana ", "give Ana thing_", "give Ana minecraft:", "give Ana minecraft:thing_"} {
		c := d.Complete(line, nil).Candidates
		if c.Len() != 10_000 || c.At(0) != "minecraft:thing_00000" || c.At(9_999) != "minecraft:thing_09999" || c.At(10_000) != "" {
			t.Errorf("%q: %d candidates, %q %q", line, c.Len(), c.At(0), c.At(9_999))
		}
		if got := c.Window(5_000, 3); !slices.Equal(got, []string{"minecraft:thing_05000", "minecraft:thing_05001", "minecraft:thing_05002"}) {
			t.Errorf("%q: window %q", line, got)
		}
	}
	if c := d.Complete("give Ana thing_0099", nil).Candidates; c.Len() != 10 || c.At(9) != "minecraft:thing_00999" {
		t.Errorf("thing_0099: %d %q", c.Len(), c.slice())
	}
	small, err := Parse("26.3", commands, thingsRegistry(100), nil)
	must(t, err)
	tab := func(d *Data) func() {
		return func() {
			c := d.Complete("give Ana thing_", []string{"Ana", "Luis"}).Candidates
			_ = c.Len()
			_ = c.At(c.Len() - 1)
			_ = c.Window(c.Len()-10, 10)
		}
	}
	// The race detector can add an allocation or two here and there; a list of the
	// candidates would add thousands.
	many, few := testing.AllocsPerRun(20, tab(d)), testing.AllocsPerRun(20, tab(small))
	if many > few+4 || many > 40 {
		t.Errorf("%v allocations with 10 000 candidates, %v with 100", many, few)
	}
	names := make([]string, 6000)
	for i := range names {
		names[i] = fmt.Sprintf("P%04d", i)
	}
	if c := d.Complete("give ", names).Candidates; c.Len() != 6004 || c.At(0) != "P0000" || c.At(6000) != "@p" {
		t.Errorf("players: %d", c.Len())
	}
}

// Several arguments with the same values give each one once, in order.
func TestCandidatesOfSeveralArguments(t *testing.T) {
	commands := []byte(`{"type": "root", "children": {"x": {"type": "literal", "children": {
		"zeta": {"type": "literal", "executable": true},
		"a": {"type": "argument", "parser": "minecraft:item_stack", "executable": true},
		"b": {"type": "argument", "parser": "minecraft:item_predicate", "executable": true},
		"c": {"type": "argument", "parser": "minecraft:block_state", "executable": true},
		"d": {"type": "argument", "parser": "minecraft:entity", "properties": {"type": "entities"}, "executable": true}}}}}`)
	registries := []byte(`{"minecraft:item": {"entries": {"minecraft:stone": {}, "minecraft:apple": {}}},
		"minecraft:block": {"entries": {"minecraft:stone": {}, "minecraft:dirt": {}, "other:apple": {}}}}`)
	d, err := Parse("1", commands, registries, nil)
	must(t, err)
	c := d.Complete("x ", []string{"Zed", "Ana"}).Candidates
	want := []string{"zeta", "Ana", "Zed", "minecraft:apple", "minecraft:dirt", "minecraft:stone", "other:apple", "@p", "@a", "@r", "@s", "@e", "@n"}
	if got := c.slice(); !slices.Equal(got, want) || c.Len() != len(want) {
		t.Errorf("%q, %d", got, c.Len())
	}
	if !c.Foreign() {
		t.Error("other:apple is not of minecraft")
	}
	if d.Complete("x minecraft:", nil).Candidates.Foreign() {
		t.Error("all of minecraft")
	}
	for i, w := range want {
		if got := c.At(i); got != w {
			t.Errorf("%d: %q", i, got)
		}
		if got := c.Window(i, 2); !slices.Equal(got, want[i:min(i+2, len(want))]) {
			t.Errorf("window %d: %q", i, got)
		}
	}
	var nothing *Candidates
	if nothing.Len() != 0 || nothing.At(0) != "" || nothing.slice() != nil || nothing.Window(0, 3) != nil || nothing.Foreign() {
		t.Error("nil candidates")
	}
}

// gameJar is a jar with some of the data of the game, as the generator extracts it.
func gameJar(t *testing.T, path string) {
	t.Helper()
	must(t, os.MkdirAll(filepath.Dir(path), 0o755))
	f, err := os.Create(path)
	must(t, err)
	z := zip.NewWriter(f)
	for name, text := range map[string]string{
		"data/minecraft/enchantment/":                       "",
		"data/minecraft/enchantment/sharpness.json":         "{}",
		"data/minecraft/enchantment/unbreaking.json":        "{}",
		"data/minecraft/worldgen/biome/plains.json":         "{}",
		"data/minecraft/worldgen/world_preset/normal.json":  `{"dimensions": {"minecraft:overworld": {}, "minecraft:the_nether": {}, "minecraft:the_end": {}}}`,
		"data/minecraft/worldgen/world_preset/flat.json":    `{"dimensions": {"minecraft:flat_only": {}}}`,
		"data/minecraft/advancement/story/mine_stone.json":  "{}",
		"data/minecraft/tags/enchantment/curse.json":        "{}",
		"data/minecraft/loot_table/chests/village.json":     "{}",
		"net/minecraft/server/Main.class":                   "",
		"data/minecraft/recipe/not_asked_for_anywhere.json": "{}",
	} {
		w, err := z.Create(name)
		must(t, err)
		_, err = w.Write([]byte(text))
		must(t, err)
	}
	must(t, z.Close())
	must(t, f.Close())
}

// fakeJava stands in for the report generator: it extracts the game jar where the
// bundler does, and writes the reports.
func fakeJava(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	inner := filepath.Join(dir, "inner.jar")
	gameJar(t, inner)
	commands := `{"type": "root", "children": {
		"enchant": {"type": "literal", "children": {"e": {"type": "argument", "parser": "minecraft:resource", "properties": {"registry": "minecraft:enchantment"}, "executable": true}}},
		"in": {"type": "literal", "children": {"d": {"type": "argument", "parser": "minecraft:dimension", "executable": true}}},
		"biome": {"type": "literal", "children": {"b": {"type": "argument", "argument": {"type": "minecraft:resource_or_tag", "registry": "minecraft:worldgen/biome"}, "executable": true}}},
		"give": {"type": "literal", "children": {"i": {"type": "argument", "parser": "minecraft:item_stack", "executable": true}}},
		"grant": {"type": "literal", "children": {"a": {"type": "argument", "parser": "minecraft:resource_key", "properties": {"registry": "minecraft:advancement"}, "executable": true}}}
	}}`
	must(t, os.WriteFile(filepath.Join(dir, "commands.json"), []byte(commands), 0o644))
	must(t, os.WriteFile(filepath.Join(dir, "registries.json"), []byte(`{"minecraft:item": {"entries": {"minecraft:stone": {}}}}`), 0o644))
	java := filepath.Join(dir, "java")
	script := `#!/bin/sh
while [ "$1" != "--output" ]; do shift; done
out=$2
mkdir -p libraries versions/26.3 "$out/reports"
cp ` + inner + ` versions/26.3/server-26.3.jar
cp ` + filepath.Join(dir, "commands.json") + ` ` + filepath.Join(dir, "registries.json") + ` "$out/reports/"
`
	must(t, os.WriteFile(java, []byte(script), 0o755))
	return java
}

// The ids of the registries that are data of the game come from the jar that the
// generator extracts: only those that some command uses.
func TestGenerateReadsTheData(t *testing.T) {
	work := t.TempDir()
	r, err := Generate(t.Context(), fakeJava(t), "/no/such.jar", work)
	must(t, err)
	var pack map[string]struct {
		Entries map[string]json.RawMessage `json:"entries"`
	}
	must(t, json.Unmarshal(r.Pack, &pack))
	got := map[string][]string{}
	for name, reg := range pack {
		got[name] = slices.Sorted(maps.Keys(reg.Entries))
	}
	want := map[string][]string{
		"minecraft:enchantment":    {"minecraft:sharpness", "minecraft:unbreaking"},
		"minecraft:dimension":      {"minecraft:overworld", "minecraft:the_end", "minecraft:the_nether"},
		"minecraft:worldgen/biome": {"minecraft:plains"},
		"minecraft:advancement":    {"minecraft:story/mine_stone"},
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("pack %q, want %q", got, want)
	}
	d, err := Parse("26.3", r.Commands, r.Registries, r.Pack)
	must(t, err)
	if c := d.Complete("in the_", nil).Candidates.slice(); !slices.Equal(c, []string{"minecraft:the_end", "minecraft:the_nether"}) {
		t.Errorf("in: %q", c)
	}
	if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
		t.Errorf("left in work: %v %v", left, err)
	}
}

// Without a jar to read, or with one that is not a zip, there is only less.
func TestGenerateWithoutData(t *testing.T) {
	java := fakeJava(t)
	script, err := os.ReadFile(java)
	must(t, err)
	broken := strings.Replace(string(script), "cp /", "echo not a zip > versions/26.3/server-26.3.jar; true /", 1)
	must(t, os.WriteFile(java, []byte(broken), 0o755))
	r, err := Generate(t.Context(), java, "/no/such.jar", t.TempDir())
	must(t, err)
	if len(r.Commands) == 0 || len(r.Registries) == 0 || r.Pack != nil {
		t.Errorf("%d %d %q", len(r.Commands), len(r.Registries), r.Pack)
	}
}

// It runs the generator of a real server jar, if there is one at MCSCTL_REAL_JAR.
func TestGenerate(t *testing.T) {
	jar := os.Getenv("MCSCTL_REAL_JAR")
	if jar == "" {
		t.Skip("MCSCTL_REAL_JAR is not set")
	}
	java := os.Getenv("MCSCTL_REAL_JAVA")
	if java == "" {
		java = "java"
	}
	work := t.TempDir()
	r, err := Generate(t.Context(), java, jar, work)
	must(t, err)
	d, err := Parse("real", r.Commands, r.Registries, r.Pack)
	must(t, err)
	if c := d.Complete("whitelist ", nil).Candidates.slice(); !slices.Contains(c, "add") {
		t.Errorf("whitelist: %q", c)
	}
	if c := d.Complete("enchant @p sharp", nil).Candidates.slice(); !slices.Contains(c, "minecraft:sharpness") {
		t.Errorf("enchant: %q", c)
	}
	if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
		t.Errorf("left in work: %v %v", left, err)
	}
}

// A generator that fails says why and leaves nothing.
func TestGenerateFails(t *testing.T) {
	work := t.TempDir()
	java := filepath.Join(t.TempDir(), "java")
	must(t, os.WriteFile(java, []byte("#!/bin/sh\nmkdir libraries\necho broken jar >&2\nexit 3\n"), 0o755))
	_, err := Generate(t.Context(), java, "/no/such.jar", work)
	if err == nil || !strings.Contains(err.Error(), "broken jar") {
		t.Errorf("got %v", err)
	}
	if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
		t.Errorf("left in work: %v %v", left, err)
	}
}

// The generator runs with the least priority and, on Linux, is the first to go if
// memory runs out. Cancelled, it ends at once and leaves nothing.
func TestGenerateCancelled(t *testing.T) {
	work := t.TempDir()
	java := filepath.Join(t.TempDir(), "java")
	must(t, os.WriteFile(java, []byte("#!/bin/sh\nmkdir libraries\necho $$ > pid\nexec sleep 60\n"), 0o755))
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() {
		_, err := Generate(ctx, java, "/no/such.jar", work)
		ended <- err
	}()
	var pid []byte
	for end := time.Now().Add(30 * time.Second); len(pid) == 0 || pid[len(pid)-1] != '\n'; time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("it never starts")
		}
		files, _ := filepath.Glob(filepath.Join(work, "*", "pid"))
		if len(files) > 0 {
			pid, _ = os.ReadFile(files[0])
		}
	}
	id := strings.TrimSpace(string(pid))
	out, err := exec.Command("ps", "-o", "ni=", "-p", id).Output()
	if err != nil || strings.TrimSpace(string(out)) != "19" {
		t.Errorf("nice %q, %v", out, err)
	}
	if runtime.GOOS == "linux" {
		// It is set just after the start.
		for end := time.Now().Add(10 * time.Second); ; time.Sleep(time.Millisecond) {
			adj, err := os.ReadFile("/proc/" + id + "/oom_score_adj")
			if err == nil && strings.TrimSpace(string(adj)) == "1000" {
				break
			}
			if time.Now().After(end) {
				t.Errorf("oom_score_adj %q, %v", adj, err)
				break
			}
		}
	}
	begin := time.Now()
	cancel()
	select {
	case err := <-ended:
		if err == nil || time.Since(begin) > 10*time.Second {
			t.Errorf("got %v after %v", err, time.Since(begin))
		}
	case <-time.After(30 * time.Second):
		t.Fatal("it does not end")
	}
	if left, err := os.ReadDir(work); err != nil || len(left) != 0 {
		t.Errorf("left in work: %v %v", left, err)
	}
}

func TestWorstLineStaysWithinTheBound(t *testing.T) {
	var args []string
	for i := range 100 {
		args = append(args, fmt.Sprintf(`"a%d": {"type": "argument", "parser": "minecraft:future_thing", "redirect": ["wide"]}`, i))
	}
	commands := fmt.Sprintf(`{"type": "root", "children": {"wide": {"type": "literal", "children": {%s}}}}`, strings.Join(args, ","))
	d, err := Parse("99.1", []byte(commands), []byte(`{}`), nil)
	must(t, err)
	r, steps := d.complete("wide "+strings.Repeat("x ", 20)+"y", nil)
	if steps > maxSteps {
		t.Errorf("took %d steps, the bound is %d", steps, maxSteps)
	}
	if r.Candidates.Len() != 0 {
		t.Errorf("the line has no candidates, got %q", r.Candidates.slice())
	}
}
