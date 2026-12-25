// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/settings"
)

// fakeSettings answers the requests about settings as the service does, with the
// settings of mcsctl in a real file.
type fakeSettings struct {
	values map[string]string
	config string // its path
	props  string // the content of server.properties, which is not checked
}

func (f *fakeSettings) Settings() (api.Settings, error) {
	s := api.Settings{Config: "c1", Properties: "p1"}
	for _, it := range settings.Catalog {
		if v, ok := f.values[it.Key]; ok {
			item := api.Setting{Key: it.Key, Value: v, Pending: it.Restart && it.Key != "server-port"}
			if it.Key == "white-list" {
				item.Note = i18n.Message{Key: "settings.enforced"}
			}
			if it.Key == "motd" {
				item.Error = i18n.Message{Key: "settings.not_applied", Args: []string{"motd", "New", "disk full"}}
			}
			s.Items = append(s.Items, item)
		}
	}
	if v, ok := f.values["backups.dir"]; ok {
		s.Items = append(s.Items, api.Setting{Key: "backups.dir", Value: v})
	}
	return s, nil
}

func (f *fakeSettings) SetSetting(_ string, ch api.SettingChange) error {
	if ch.Key == "backups.dir" {
		f.values[ch.Key] = ch.Value
		return nil
	}
	it, ok := settings.Find(ch.Key)
	if !ok {
		return &api.Error{Code: 400, Msgs: api.Messages(settings.Unknown(ch.Key))}
	}
	if err := it.Check(ch.Value, 0); err != nil {
		return &api.Error{Code: 400, Msgs: api.Messages(err)}
	}
	if want := map[string]string{settings.Config: "c1", settings.Properties: "p1"}[it.File]; ch.Revision != want {
		return api.ErrSettingsChanged
	}
	f.values[ch.Key] = ch.Value
	return nil
}

func (f *fakeSettings) SettingsFile(name string) (api.SettingsFile, error) {
	if name == api.SettingsProperties {
		return api.SettingsFile{Name: name, Content: f.props, Revision: "p1"}, nil
	}
	data, rev, err := config.Read(f.config)
	return api.SettingsFile{Name: name, Content: string(data), Revision: string(rev)}, err
}

func (f *fakeSettings) SaveSettingsFile(_ string, file api.SettingsFile) error {
	if file.Name == api.SettingsProperties {
		f.props = file.Content
		return nil
	}
	err := config.Replace(f.config, config.Revision(file.Revision), []byte(file.Content))
	if errors.Is(err, config.ErrChanged) {
		return api.ErrSettingsChanged
	}
	if err != nil {
		return &api.Error{Code: 400, Msgs: api.Messages(err)}
	}
	return nil
}

func configGolden(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "config", name+".txt"))
	must(t, err)
	return string(data)
}

func settingsBackend(t *testing.T) (*fakeBackend, string) {
	t.Helper()
	p := place(t)
	b := &fakeBackend{settings: &fakeSettings{config: p.Config, values: map[string]string{
		"server.memory": "6G", "max-players": "20", "white-list": "true", "motd": "Café \x1b[2J", "difficulty": "easy",
		"gamemode": "survival", "view-distance": "10", "simulation-distance": "8", "server-port": "25565", "online-mode": "true",
		"server.stop_timeout": "1m", "server.warn_players": "10s", "ui.language": "auto", "ui.mouse": "true",
	}}}
	serve(t, p, b)
	return b, p.Config
}

func TestConfigCLI(t *testing.T) {
	b, _ := settingsBackend(t)
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		if code, out, errOut := call("config", "get"); code != 0 || out != configGolden(t, "get."+lang) || errOut != "" {
			t.Errorf("%s: %d %q %q", lang, code, out, errOut)
		}
	}
	t.Setenv("LC_ALL", "C")
	if code, out, errOut := call("config", "get", "server.memory"); code != 0 || out != "6G\n" || errOut != "" {
		t.Errorf("one: %d %q %q", code, out, errOut)
	}
	if code, out, errOut := call("config", "set", "max-players", "10"); code != 0 || out != "Max players: 10 (needs restart)\n" || errOut != "" {
		t.Errorf("set: %d %q %q", code, out, errOut)
	}
	if code, out, _ := call("config", "set", "server.stop_timeout", "90s"); code != 0 || out != "Time to stop before offering to force: 90s\n" {
		t.Errorf("set: %d %q", code, out)
	}
	// What lets in whoever finds the server is done, and said.
	for key, warning := range map[string]string{
		"online-mode": "Warning: Without checking accounts, anyone can join with someone else's name, an administrator's too.\n",
		"white-list":  "Warning: Without the whitelist, anyone who finds the server can join.\n",
	} {
		code, out, errOut := call("config", "set", key, "false")
		if code != 0 || !strings.Contains(out, ": false") || errOut != warning || b.settings.values[key] != "false" {
			t.Errorf("%s: %d %q %q", key, code, out, errOut)
		}
		if code, _, errOut := call("config", "set", key, "true"); code != 0 || errOut != "" {
			t.Errorf("%s on: %d %q", key, code, errOut)
		}
	}
	if v := b.settings.values["max-players"]; v != "10" {
		t.Errorf("max-players = %q", v)
	}
	for _, args := range [][]string{{"set", "nope", "1"}, {"get", "nope"}} {
		code, out, errOut := call(append([]string{"config"}, args...)...)
		if code != 1 || out != "" || !strings.Contains(errOut, "nope is not a setting") || !strings.Contains(errOut, "server.memory, server.stop_timeout,") {
			t.Errorf("%v: %d %q %q", args, code, out, errOut)
		}
	}
	if code, _, errOut := call("config", "set", "max-players", "0"); code != 1 || !strings.Contains(errOut, "max-players must be a whole number from 1 to 1000") {
		t.Errorf("invalid: %d %q", code, errOut)
	}
	if code, _, errOut := call("config", "set", "max-players"); code != 1 || errOut == "" {
		t.Errorf("without a value: %d %q", code, errOut)
	}
}

func TestConfigSaysWhoTheWhitelistLeavesOut(t *testing.T) {
	b, _ := settingsBackend(t)
	marta, eva := api.Player{Name: "Marta", Online: true}, api.Player{Name: "Eva", Online: true}
	in := []api.Player{{Name: "Ana", Online: true, Level: 1}, {Name: "Luis", Online: true, Listed: true}, {Name: "Pepe"}}
	for name, tt := range map[string]struct {
		was, value string
		roster     api.PlayerList
		fails      error
		en, es     string
	}{
		"two": {"false", "true", api.PlayerList{OnlineKnown: true, Players: append(in, marta, eva)}, nil,
			"Warning: playing without being in the whitelist, so they cannot join again once it applies: Marta, Eva\n",
			"Aviso: juegan sin estar en la whitelist, así que no podrán volver a entrar cuando se aplique: Marta, Eva\n"},
		"nobody":        {"false", "true", api.PlayerList{OnlineKnown: true, Players: in}, nil, "", ""},
		"not known":     {"false", "true", api.PlayerList{Players: []api.Player{marta}}, nil, "", ""},
		"a broken file": {"false", "true", api.PlayerList{OnlineKnown: true, Players: []api.Player{marta}, Problems: []i18n.Message{{Key: "players.unreadable", Args: []string{"/srv/ops.json", "x"}}}}, nil, "", ""},
		"no answer":     {"false", "true", api.PlayerList{}, errors.New("no"), "", ""},
		"on already":    {"true", "true", api.PlayerList{OnlineKnown: true, Players: []api.Player{marta}}, nil, "", ""},
	} {
		for lang, want := range map[string]string{"C": tt.en, "es": tt.es} {
			t.Setenv("LC_ALL", lang)
			b.settings.values["white-list"], b.roster, b.err = tt.was, tt.roster, tt.fails
			if code, _, errOut := call("config", "set", "white-list", tt.value); code != 0 || errOut != want {
				t.Errorf("%s %s: %d %q", name, lang, code, errOut)
			}
		}
	}
}

func TestConfigBackupsDir(t *testing.T) {
	settingsBackend(t)
	t.Setenv("LC_ALL", "en")
	dir := t.TempDir()
	if code, out, errOut := call("config", "set", "backups.dir", dir); code != 0 || out != "Backups folder: "+dir+"\n" || errOut != "" {
		t.Errorf("set: %d %q %q", code, out, errOut)
	}
	if code, out, _ := call("config", "get", "backups.dir"); code != 0 || out != dir+"\n" {
		t.Errorf("get: %d %q", code, out)
	}
	if code, out, _ := call("config", "get"); code != 0 || !strings.Contains(out, "Backups folder") || !strings.Contains(out, dir) {
		t.Errorf("list: %d %q", code, out)
	}
}

func TestConfigWithoutServer(t *testing.T) {
	b, _ := settingsBackend(t)
	for k := range b.settings.values {
		if !strings.Contains(k, ".") {
			delete(b.settings.values, k)
		}
	}
	code, out, _ := call("config", "get")
	if code != 0 || !strings.Contains(out, "ui.mouse") || strings.Contains(out, "motd") || !strings.Contains(out, "mcsctl setup") {
		t.Errorf("%d %q", code, out)
	}
	if code, _, errOut := call("config", "get", "motd"); code != 1 || !strings.Contains(errOut, "mcsctl setup") {
		t.Errorf("%d %q", code, errOut)
	}
}

// useEditor makes EDITOR a script with that body, which gets the file in $1.
func useEditor(t *testing.T, body string) {
	t.Helper()
	script := filepath.Join(t.TempDir(), "edit")
	must(t, os.WriteFile(script, []byte("#!/bin/sh\nset -e\n"+body+"\n"), 0o755))
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", script)
}

const configBody = "# mine\n[server]\nmemory = \"1G\"\n"

// kept returns the copy that config edit has kept, and removes it.
func kept(t *testing.T, out string) string {
	t.Helper()
	lines := strings.Split(strings.TrimSpace(out), "\n")
	_, path, ok := strings.Cut(lines[len(lines)-1], " kept in ")
	if !ok {
		t.Fatalf("nothing kept: %q", out)
	}
	data, err := os.ReadFile(path)
	must(t, err)
	must(t, os.RemoveAll(filepath.Dir(path)))
	return string(data)
}

func TestConfigEdit(t *testing.T) {
	b, path := settingsBackend(t)
	t.Setenv("TMPDIR", t.TempDir()) // after the socket, whose path must be short
	must(t, os.WriteFile(path, []byte(configBody), 0o664))

	useEditor(t, `sed 's/1G/2G/' "$1" > "$1.new"; mv "$1.new" "$1"`)
	if code, out, errOut := answering("", "config", "edit"); code != 0 || !strings.Contains(out, "Saved") || errOut != "" {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if got, _ := os.ReadFile(path); string(got) != strings.Replace(configBody, "1G", "2G", 1) {
		t.Errorf("%q", got)
	}

	// Broken, and the person does not want to go on.
	must(t, os.WriteFile(path, []byte(configBody), 0o664))
	useEditor(t, `printf '[server\n' >> "$1"`)
	code, out, errOut := answering("n\n", "config", "edit")
	if code != 1 || !strings.Contains(errOut, "line ") || !strings.Contains(out, "Edit it again? [y/N]") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if got, _ := os.ReadFile(path); string(got) != configBody {
		t.Errorf("changed: %q", got)
	}
	if got := kept(t, out); got != configBody+"[server\n" {
		t.Errorf("kept %q", got)
	}

	// Broken, and fixed in the second go, with what was written the first time.
	count := filepath.Join(t.TempDir(), "count")
	useEditor(t, `if [ -e `+count+` ]; then grep -q broken "$1"; sed 's/^\[server$/# broken, fixed/' "$1" > "$1.new"; mv "$1.new" "$1"; else touch `+count+`; printf '[server\n# broken\n' >> "$1"; fi`)
	t.Setenv("LC_ALL", "es_ES.UTF-8")
	code, out, errOut = answering("sí\n", "config", "edit")
	if code != 0 || !strings.Contains(out, "¿Editarlo otra vez? [s/N]") || !strings.Contains(out, "Guardado") || !strings.Contains(errOut, "línea") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if got, _ := os.ReadFile(path); string(got) != configBody+"# broken, fixed\n# broken\n" {
		t.Errorf("%q", got)
	}

	// Nothing changed, nothing is sent.
	useEditor(t, "true")
	if code, out, _ := answering("", "config", "edit"); code != 0 || !strings.Contains(out, "No hay cambios") {
		t.Errorf("%d %q", code, out)
	}

	// What lets in whoever finds the server is saved, and said.
	t.Setenv("LC_ALL", "C")
	b.settings.props = "white-list=true\nonline-mode=true\n"
	useEditor(t, `printf 'white-list=false\nonline-mode=false\n' > "$1"`)
	code, out, errOut = answering("", "config", "edit", "--properties")
	if code != 0 || !strings.Contains(out, "Saved") || !strings.Contains(errOut, "Warning: Without the whitelist") ||
		!strings.Contains(errOut, "Warning: Without checking accounts") || b.settings.props != "white-list=false\nonline-mode=false\n" {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	leftovers, _ := filepath.Glob(filepath.Join(os.TempDir(), "mcsctl-edit-*"))
	if len(leftovers) != 0 {
		t.Errorf("left behind: %v", leftovers)
	}
}

// When the file has changed meanwhile, what the person wrote is not lost.
func TestConfigEditKeepsTheTextOnAConflict(t *testing.T) {
	_, path := settingsBackend(t)
	t.Setenv("TMPDIR", t.TempDir()) // after the socket, whose path must be short
	must(t, os.WriteFile(path, []byte(configBody), 0o664))
	useEditor(t, `printf '# someone else\n' >> `+path+`; printf '# my long work\n' >> "$1"`)
	code, out, errOut := answering("", "config", "edit")
	if code != 1 || !strings.Contains(errOut, "has changed") {
		t.Errorf("%d %q %q", code, out, errOut)
	}
	if got := kept(t, out); got != configBody+"# my long work\n" {
		t.Errorf("kept %q", got)
	}
	if got, _ := os.ReadFile(path); string(got) != configBody+"# someone else\n" {
		t.Errorf("%q", got)
	}
}

// An editor that is not there, or that ends with an error, is said in the words of the
// person, not of the shell.
func TestConfigEditSaysWhyTheEditorFailed(t *testing.T) {
	_, path := settingsBackend(t)
	t.Setenv("TMPDIR", t.TempDir()) // after the socket, whose path must be short
	must(t, os.WriteFile(path, []byte(configBody), 0o664))
	t.Setenv("LC_ALL", "es_ES.UTF-8")

	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "mcsctl-no-such-editor")
	code, _, errOut := answering("", "config", "edit")
	if code != 1 || !strings.Contains(errOut, "no se encuentra el editor mcsctl-no-such-editor") || strings.Contains(errOut, "exit status") {
		t.Errorf("%d %q", code, errOut)
	}

	useEditor(t, "exit 3")
	code, _, errOut = answering("", "config", "edit")
	if code != 1 || !strings.Contains(errOut, "ha terminado con el código de error 3") || strings.Contains(errOut, "exit status") {
		t.Errorf("%d %q", code, errOut)
	}
	if got, _ := os.ReadFile(path); string(got) != configBody {
		t.Errorf("changed: %q", got)
	}
}

func TestAskReadsEveryPipedAnswer(t *testing.T) {
	a := newApp("9.9", io.Discard, io.Discard)
	a.in = strings.NewReader("bad\n4G\n")
	if first, second := a.ask("cli.restore_type"), a.ask("cli.restore_type"); first != "bad" || second != "4G" {
		t.Errorf("%q %q", first, second)
	}
}
