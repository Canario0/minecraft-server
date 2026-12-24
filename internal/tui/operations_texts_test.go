// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

// operations are the names of those of the service, read from its source, so that a new
// one is here too.
func operations(t *testing.T) []string {
	t.Helper()
	files, err := parser.ParseDir(token.NewFileSet(), "../daemon", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, f := range files["daemon"].Files {
		ast.Inspect(f, func(n ast.Node) bool {
			spec, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, id := range spec.Names {
				if rest, ok := strings.CutPrefix(id.Name, "op"); !ok || rest == "" || !unicode.IsUpper(rune(rest[0])) || i >= len(spec.Values) {
					continue
				}
				if lit, ok := spec.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					name, _ := strconv.Unquote(lit.Value)
					names = append(names, name)
				}
			}
			return true
		})
	}
	if len(names) < 10 || !slices.Contains(names, "players") || !slices.Contains(names, "delete") {
		t.Fatalf("operations of the service: %q", names)
	}
	return names
}

// Every operation has its texts, and the panel says those that go on for a while.
func TestEveryOperationHasItsTexts(t *testing.T) {
	t.Parallel()
	var (
		unseen  = []string{"setup", "reload", "logs"} // setup has its own screen; the others are over at once
		silent  = []string{"start"}                   // nobody is warned before it
		missing = func(p *i18n.Printer, key string) bool { return p.T(key) == key }
	)
	for _, lang := range []string{"en", "es"} {
		m := newModel(t.Context(), newService(), i18n.New(lang), true)
		m.known = true
		for _, name := range operations(t) {
			keys := []string{"daemon.busy_" + name}
			if !slices.Contains(unseen, name) {
				keys = append(keys, "tui.state."+name)
				if !slices.Contains(silent, name) {
					keys = append(keys, "tui.state."+name+"_in", "cli."+name+"_in")
				}
			}
			for _, key := range keys {
				if missing(m.p, key) {
					t.Errorf("%s: no text for %s", lang, key)
				}
			}
			if slices.Contains(unseen, name) {
				continue
			}
			m.st = api.Status{Configured: true, Phase: "running", Operation: &api.Operation{Name: name, Step: api.StepStopping}}
			if _, words, _ := m.state(); words != m.p.T("tui.state."+name) && !slices.Contains(silent, name) {
				t.Errorf("%s: the state during %s is %q", lang, name, words)
			}
			if a, ok := m.activity(); !ok || a.name != m.p.T("tui.state."+name) {
				t.Errorf("%s: what goes on during %s is %q", lang, name, a.name)
			}
		}
	}
}
