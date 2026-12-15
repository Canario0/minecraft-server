package complete

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// fixtures are part of what Minecraft 26.3 reports.
func fixtures(t *testing.T) (commands, registries []byte) {
	t.Helper()
	commands, err := os.ReadFile(filepath.Join("testdata", "commands.json"))
	must(t, err)
	registries, err = os.ReadFile(filepath.Join("testdata", "registries.json"))
	must(t, err)
	return commands, registries
}

func parsed(t *testing.T) *Data {
	t.Helper()
	commands, registries := fixtures(t)
	d, err := Parse("26.3", commands, registries)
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
	commands, registries := fixtures(t)
	// A registry that no command uses.
	var all map[string]json.RawMessage
	must(t, json.Unmarshal(registries, &all))
	all["minecraft:villager_type"] = json.RawMessage(`{"default": "minecraft:plains", "entries": {"minecraft:plains": {"protocol_id": 0}}, "protocol_id": 9}`)
	registries, err := json.Marshal(all)
	must(t, err)

	d, err := Parse("26.3", commands, registries)
	must(t, err)
	if d.Game != "26.3" {
		t.Errorf("game %q", d.Game)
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
	if count := targets.Children[0].Children[0]; count.Values != "" {
		t.Errorf("count %+v", count)
	}
	keys := slices.Sorted(func(yield func(string) bool) {
		for k := range d.Registries {
			if !yield(k) {
				return
			}
		}
	})
	// execute summon names an entity_type.
	if !slices.Equal(keys, []string{"minecraft:entity_type", "minecraft:item"}) {
		t.Errorf("registries %q", keys)
	}
	if items := d.Registries["minecraft:item"]; !slices.IsSorted(items) || !slices.Contains(items, "minecraft:diamond") {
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
	if start, got := back.Complete("execute run li", nil); start != 12 || !slices.Equal(got, []string{"list"}) {
		t.Errorf("after JSON: %d %q", start, got)
	}
}

func TestComplete(t *testing.T) {
	d := parsed(t)
	players := []string{"Ana", "Luis"}
	for _, tt := range []struct {
		line  string
		start int
		want  []string // the first ones
	}{
		{"wh", 0, []string{"whitelist"}},
		{"whitelist ", 10, []string{"add", "list", "off", "on", "reload", "remove"}},
		{"give A", 5, []string{"Ana"}},
		{"give a", 5, []string{"Ana"}},
		{"give Ana dia", 9, []string{"diamond"}},
		{"give Ana minecraft:dia", 9, []string{"minecraft:diamond"}},
		{"execute run li", 12, []string{"list"}},
		{"execute as Ana run li", 19, []string{"list"}},
		{"/wh", 1, []string{"whitelist"}},
		{"tp Lu", 3, []string{"Luis"}},
		{"gamemode ", 9, nil}, // its parser gives nothing
		{"zzz ", 4, nil},
		{"list zzz ", 9, nil},
		{"say hello wor", 10, nil},
	} {
		start, got := d.Complete(tt.line, players)
		if tt.want == nil {
			if got != nil {
				t.Errorf("%q: %d %q, want nothing", tt.line, start, got)
			}
			continue
		}
		if start != tt.start || len(got) < len(tt.want) || !slices.Equal(got[:len(tt.want)], tt.want) {
			t.Errorf("%q: %d %q, want %d %q…", tt.line, start, got, tt.start, tt.want)
		}
	}
	// Whole words only, and literals before values.
	if _, got := d.Complete("whitelist ", players); len(got) != 6 {
		t.Errorf("whitelist: %q", got)
	}
	if _, got := d.Complete("give Ana dia", players); slices.ContainsFunc(got, func(s string) bool { return !strings.HasPrefix(s, "dia") }) {
		t.Errorf("give: %q", got)
	}
	if _, got := d.Complete("give A", nil); got != nil {
		t.Errorf("without players: %q", got)
	}
}

func TestCompleteUnknownParsersAndLoops(t *testing.T) {
	commands := []byte(`{"type": "root", "children": {
		"future": {"type": "literal", "children": {"thing": {"type": "argument", "parser": "minecraft:future_thing", "properties": {"shape": [1, {"x": null}]},
			"children": {"next": {"type": "literal", "executable": true}}}}},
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
	d, err := Parse("99.1", commands, registries)
	must(t, err)
	for _, tt := range []struct {
		line string
		want []string
	}{
		{"future ", nil},
		{"future x ", []string{"next"}},
		{"future x n", []string{"next"}},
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
		begin := time.Now()
		_, got := d.Complete(tt.line, []string{"Ana"})
		if took := time.Since(begin); took > 10*time.Millisecond {
			t.Errorf("%.40q took %v", tt.line, took)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("%.40q: %q, want %q", tt.line, got, tt.want)
		}
	}
	// What a client may get that is not well made.
	for _, broken := range []*Data{nil, {}, {Root: &Node{Children: []*Node{nil, {Name: "x", Literal: true, Redirect: []string{"x"}}}}}} {
		broken.Complete("x x x ", nil)
		broken.Complete("", nil)
	}
	for _, bad := range []string{``, `[]`, `{"type": "root", "children": 5}`, `null`} {
		if _, err := Parse("1", []byte(bad), registries); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
	if _, err := Parse("1", commands, []byte(`[`)); err == nil {
		t.Error("bad registries: no error")
	}
}

func TestCompleteIsBounded(t *testing.T) {
	var entries []string
	for i := range 10_000 {
		entries = append(entries, fmt.Sprintf(`"minecraft:thing_%05d": {"protocol_id": %d}`, i, i))
	}
	registries := []byte(`{"minecraft:item": {"entries": {` + strings.Join(entries, ",") + `}}}`)
	commands, _ := fixtures(t)
	d, err := Parse("26.3", commands, registries)
	must(t, err)
	for _, line := range []string{"give Ana ", "give Ana thing_", "give Ana minecraft:"} {
		_, got := d.Complete(line, nil)
		if len(got) == 0 || len(got) > 200 {
			t.Errorf("%q: %d candidates", line, len(got))
		}
	}
	many := make([]string, 5000)
	for i := range many {
		many[i] = fmt.Sprintf("P%04d", i)
	}
	if _, got := d.Complete("give ", many); len(got) != 200 || got[0] != "P0000" {
		t.Errorf("players: %d", len(got))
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
	commands, registries, err := Generate(t.Context(), java, jar, work)
	must(t, err)
	d, err := Parse("real", commands, registries)
	must(t, err)
	if _, got := d.Complete("whitelist ", nil); !slices.Contains(got, "add") {
		t.Errorf("whitelist: %q", got)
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
	_, _, err := Generate(t.Context(), java, "/no/such.jar", work)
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
		_, _, err := Generate(ctx, java, "/no/such.jar", work)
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
