// SPDX-License-Identifier: GPL-3.0-only

package complete

import (
	"archive/zip"
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestWords(t *testing.T) {
	for line, want := range map[string][]string{
		"":                        {""},
		"give":                    {"give"},
		"give ":                   {"give", ""},
		"a  b":                    {"a", "", "b"},
		"kill @e[tag=x, limit=1]": {"kill", "@e[tag=x, limit=1]"},
		`say {a: [1, 2]} b`:       {"say", "{a: [1, 2]}", "b"},
		`a "b c" d`:               {"a", `"b c"`, "d"},
		`a 'b c' d`:               {"a", `'b c'`, "d"},
		`a "b 'c" d`:              {"a", `"b 'c"`, "d"},
		`a "b\" c" d`:             {"a", `"b\" c"`, "d"},
		`a "[" b`:                 {"a", `"["`, "b"},
		"a ] b":                   {"a", "]", "b"},
		"a } b [c d":              {"a", "}", "b", "[c d"},
		`a "b c`:                  {"a", `"b c`},
		`a "b\`:                   {"a", `"b\`},
	} {
		var got []string
		for _, w := range words(line) {
			got = append(got, w.text)
			if !strings.HasPrefix(line[w.start:], w.text) {
				t.Errorf("%q: %q does not begin at %d", line, w.text, w.start)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", line, got, want)
		}
	}
}

func TestHasPrefixFold(t *testing.T) {
	for _, tt := range []struct {
		s, prefix string
		want      bool
	}{{"Ana", "", true}, {"Ana", "aN", true}, {"Ana", "ANA", true}, {"Ana", "Anabel", false}, {"Ana", "b", false}, {"", "a", false}} {
		if got := hasPrefixFold(tt.s, tt.prefix); got != tt.want {
			t.Errorf("%q %q: %v", tt.s, tt.prefix, got)
		}
	}
}

func TestWindowOutOfTheCandidates(t *testing.T) {
	c := &Candidates{literals: []string{"a", "b", "c"}}
	c.count()
	for _, w := range [][2]int{{-1, 1}, {0, 0}, {0, -1}, {3, 1}, {9, 1}} {
		if got := c.Window(w[0], w[1]); got != nil {
			t.Errorf("%v: %q", w, got)
		}
	}
	if got := c.Window(1, 9); !slices.Equal(got, []string{"b", "c"}) {
		t.Errorf("%q", got)
	}
	if c.At(2) != "c" || c.At(3) != "" || c.At(-1) != "" {
		t.Errorf("%q %q %q", c.At(2), c.At(3), c.At(-1))
	}
}

// The merge of more registries than an argument has, some with the same ids.
func TestCandidatesOfManySources(t *testing.T) {
	c := &Candidates{}
	for _, s := range []string{"j", "i", "h", "g", "f", "e", "d", "c", "b", "a"} {
		c.sources = append(c.sources, []string{"minecraft:" + s, "minecraft:z"})
	}
	c.count()
	var got strings.Builder
	for _, s := range c.slice() {
		got.WriteString(strings.TrimPrefix(s, "minecraft:"))
	}
	if got.String() != "abcdefghijz" || c.Foreign() {
		t.Errorf("%q, foreign %v", got.String(), c.Foreign())
	}
	c = &Candidates{sources: [][]string{{"minecraft:a", "mymod:a"}}}
	if c.count(); !c.Foreign() || c.Len() != 2 {
		t.Errorf("foreign %v of %d", c.Foreign(), c.Len())
	}
}

func TestWanted(t *testing.T) {
	commands := `{"type": "root", "children": {"x": {"type": "literal", "children": {
		"item": {"type": "argument", "parser": "minecraft:item_stack"},
		"biome": {"type": "argument", "parser": "minecraft:resource", "properties": {"registry": "minecraft:worldgen/biome"}},
		"unnamed": {"type": "argument", "parser": "minecraft:resource"},
		"who": {"type": "argument", "parser": "minecraft:entity"},
		"player": {"type": "argument", "parser": "minecraft:game_profile"},
		"number": {"type": "argument", "parser": "brigadier:integer"},
		"block": {"type": "argument", "argument": {"type": "minecraft:block_state"}},
		"minecraft:particle": {"type": "literal"},
		"nothing": null}}}}`
	got := wanted([]byte(commands), []byte(`{"minecraft:item": {}}`))
	if want := map[string]bool{"minecraft:worldgen/biome": true, "minecraft:block": true}; !maps.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got := wanted([]byte("{"), []byte("{}")); got != nil {
		t.Errorf("bad commands: %v", got)
	}
	if got := wanted([]byte(commands), []byte("{")); got != nil {
		t.Errorf("bad registries: %v", got)
	}
}

func TestReadPack(t *testing.T) {
	jar := filepath.Join(t.TempDir(), "game.jar")
	f, err := os.Create(jar)
	must(t, err)
	z := zip.NewWriter(f)
	for name, text := range map[string]string{
		"data/minecraft/enchantment/sharpness.json":        "{}",
		"data/minecraft/enchantment/deep/one.json":         "{}",
		"data/minecraft/enchantment/.json":                 "{}",
		"data/mymod/enchantment/own.json":                  "{}",
		"data//enchantment/nobody.json":                    "{}",
		"data/minecraft/enchantment/readme.txt":            "",
		"assets/minecraft/enchantment/asset.json":          "{}",
		"data/minecraft/recipe/unasked.json":               "{}",
		"data/minecraft/worldgen/biome/plains.json":        "{}",
		"data/minecraft/worldgen/world_preset/normal.json": `{"dimensions": {"minecraft:overworld": {}}}`,
		"data/enchantment.json":                            "{}",
	} {
		w, err := z.Create(name)
		must(t, err)
		_, err = w.Write([]byte(text))
		must(t, err)
	}
	must(t, z.Close())
	must(t, f.Close())
	read := func(want ...string) map[string][]string {
		all := map[string]bool{}
		for _, w := range want {
			all[w] = true
		}
		data := readPack(jar, all)
		if data == nil {
			return nil
		}
		var pack map[string]struct{ Entries map[string]struct{} }
		must(t, json.Unmarshal(data, &pack))
		got := map[string][]string{}
		for name, r := range pack {
			got[name] = slices.Sorted(maps.Keys(r.Entries))
		}
		return got
	}
	same := func(a, b map[string][]string) bool { return maps.EqualFunc(a, b, slices.Equal[[]string]) }
	if got, want := read("minecraft:enchantment", "minecraft:worldgen/biome"), (map[string][]string{
		"minecraft:enchantment":    {"minecraft:deep/one", "minecraft:sharpness", "mymod:own"},
		"minecraft:worldgen/biome": {"minecraft:plains"},
	}); !same(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	if got, want := read(dimensions), (map[string][]string{dimensions: {"minecraft:overworld"}}); !same(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
	for _, want := range [][]string{nil, {"minecraft:absent"}} {
		if got := read(want...); got != nil {
			t.Errorf("%v: %v", want, got)
		}
	}
}

func TestTailKeepsTheEnd(t *testing.T) {
	w := &tail{max: 6}
	for _, s := range []string{"abc", "def", "\ngh\n"} {
		if n, err := w.Write([]byte(s)); n != len(s) || err != nil {
			t.Errorf("%d %v", n, err)
		}
	}
	if string(w.b) != "ef\ngh\n" || w.lastLine() != "gh" {
		t.Errorf("%q, %q", w.b, w.lastLine())
	}
}

// A greedy string takes the rest of the line, and the others one word.
func TestStrings(t *testing.T) {
	commands := `{"type": "root", "children": {
		"all": {"type": "literal", "children": {"text": {"type": "argument", "parser": "brigadier:string", "properties": {"type": "greedy"}, "executable": true,
			"children": {"after": {"type": "literal", "executable": true}}}}},
		"one": {"type": "literal", "children": {"text": {"type": "argument", "parser": "brigadier:string", "properties": {"type": "word"},
			"children": {"after": {"type": "literal", "executable": true}}}}}}}`
	d, err := Parse("26.3", []byte(commands), []byte("{}"), nil)
	must(t, err)
	if got := d.Complete("one x ", nil).Candidates.slice(); !slices.Equal(got, []string{"after"}) {
		t.Errorf("after one word: %q", got)
	}
	if got := d.Complete("all x ", nil).Candidates.slice(); got != nil {
		t.Errorf("after a greedy string: %q", got)
	}
}
