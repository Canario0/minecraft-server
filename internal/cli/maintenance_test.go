// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

func TestMaintenanceCommand(t *testing.T) {
	b := &fakeBackend{}
	var planned []bool
	b.maintenancePlan = func(on bool) (api.MaintenancePlan, error) {
		planned = append(planned, on)
		return api.MaintenancePlan{}, nil
	}
	b.setMaintenance = func(r api.MaintenanceRequest, on func(api.Progress)) error {
		if r.On {
			on(api.Progress{Warning: msg("maintenance.players_unknown")})
			on(api.Progress{Step: msg("maintenance.closed")})
		} else {
			on(api.Progress{Step: msg("maintenance.opened")})
		}
		return nil
	}
	p := place(t)
	serve(t, p, b)
	warn := func(d time.Duration) *time.Duration { return &d }
	const closed = "! it cannot be known who is playing, so somebody who is not an administrator may still be in\n" +
		"Only administrators can join now\n"
	const opened = "Maintenance is over: the whitelist is as it was\n"
	for args, want := range map[string]api.MaintenanceRequest{
		"on":                     {On: true},
		"on disk change":         {On: true, Reason: "disk change"},
		"on --warn 90s new disk": {On: true, Reason: "new disk", Warn: warn(90 * time.Second)},
		"on --warn 0":            {On: true, Warn: warn(0)},
		"on --now":               {On: true, Now: true},
		"on --yes":               {On: true, Agreed: true},
		"off":                    {},
		"off --yes":              {Agreed: true},
	} {
		planned, b.maintaining = nil, nil
		code, out, errOut := call(append([]string{"maintenance"}, strings.Fields(args)...)...)
		output := opened
		if want.On {
			output = closed
		}
		if code != 0 || out != output || errOut != "" || !slices.Equal(planned, []bool{want.On}) || len(b.maintaining) != 1 {
			t.Fatalf("%s: %d %q %q %v %+v", args, code, out, errOut, planned, b.maintaining)
		}
		got := b.maintaining[0]
		if got.ID == "" {
			t.Errorf("%s: no id", args)
		}
		got.ID = ""
		a, _ := json.Marshal(got)
		w, _ := json.Marshal(want)
		if string(a) != string(w) {
			t.Errorf("%s: %s, want %s", args, a, w)
		}
	}

	planned, b.maintaining = nil, nil
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		for args, want := range map[string]map[string]string{
			"on --warn 1m --now": {"en": "--warn and --now cannot be used together", "es": "--warn y --now no se pueden usar a la vez"},
			"on --warn soon":     {"en": "soon is not a valid value for --warn", "es": "--warn"},
			"off --now":          {"en": "--now", "es": "--now"},
			"off --warn 1m":      {"en": "--warn", "es": "--warn"},
			"off disk":           {"en": "disk", "es": "disk"},
			"nonsense":           {"en": "nonsense", "es": "nonsense"},
		} {
			code, _, errOut := call(append([]string{"maintenance"}, strings.Fields(args)...)...)
			if code != 1 || !strings.Contains(errOut, want[lang]) || len(planned) != 0 || len(b.maintaining) != 0 {
				t.Errorf("%s %s: %d %q %v", lang, args, code, errOut, planned)
			}
		}
	}

	// There is nothing to do: said, and it is not a failure.
	t.Setenv("LC_ALL", "C")
	for _, tt := range []struct {
		args, want string
		err        error
	}{
		{"on", "the server is in maintenance already\n", api.ErrMaintenanceAlready},
		{"off", "the server is not in maintenance\n", api.ErrMaintenanceNone},
	} {
		b.maintenancePlan = func(bool) (api.MaintenancePlan, error) { return api.MaintenancePlan{}, tt.err }
		b.maintaining = nil
		code, out, errOut := call("maintenance", tt.args)
		if code != 0 || out != tt.want || errOut != "" || len(b.maintaining) != 0 {
			t.Errorf("%s: %d %q %q %+v", tt.args, code, out, errOut, b.maintaining)
		}
		// Somebody else did it between the plan and the request.
		b.maintenancePlan = nil
		b.setMaintenance = func(api.MaintenanceRequest, func(api.Progress)) error { return tt.err }
		code, out, errOut = call("maintenance", tt.args)
		if code != 0 || out != tt.want || errOut != "" {
			t.Errorf("%s later: %d %q %q", tt.args, code, out, errOut)
		}
	}
	b.setMaintenance = func(api.MaintenanceRequest, func(api.Progress)) error {
		return api.Fail(409, "supervisor.not_running")
	}
	if code, _, errOut := call("maintenance", "on"); code != 1 || errOut != "Error: the server is not running\n" {
		t.Errorf("refused: %d %q", code, errOut)
	}

	if _, out, _ := call("__complete", "maintenance", "on", ""); !strings.HasPrefix(out, ":4\n") {
		t.Errorf("completion of the reason: %q", out)
	}
	for _, lang := range []string{"en", "es"} {
		t.Setenv("LC_ALL", lang)
		for args, words := range map[string][]string{
			"":    {" on ", " off "},
			"on":  {"[REASON...]", "--warn", "server.warn_players", "--now", "--yes"},
			"off": {"--yes"},
		} {
			line := []string{"maintenance"}
			if args != "" {
				line = append(line, args, "--help")
			}
			code, out, errOut := call(line...)
			if code != 0 || errOut != "" || strings.Contains(out, "cli.") {
				t.Errorf("%s %v: %d %q\n%s", lang, line, code, errOut, out)
			}
			for _, w := range words {
				if !strings.Contains(out, w) {
					t.Errorf("%s %v: no %q in\n%s", lang, line, w, out)
				}
			}
			for _, l := range strings.Split(out, "\n") {
				if len([]rune(l)) > 100 {
					t.Errorf("%s %v: too long: %q", lang, line, l)
				}
			}
		}
	}
}

func TestMaintenanceAsks(t *testing.T) {
	b := &fakeBackend{}
	asks := func(m ...i18n.Message) func(bool) (api.MaintenancePlan, error) {
		return func(bool) (api.MaintenancePlan, error) { return api.MaintenancePlan{Asks: m}, nil }
	}
	b.maintenancePlan = asks(msg("maintenance.no_admins"))
	b.setMaintenance = func(api.MaintenanceRequest, func(api.Progress)) error { return nil }
	serve(t, place(t), b)
	const nobody = "! there is no administrator, so nobody will be able to join\n"

	code, out, errOut := call("maintenance", "on")
	if code != 1 || out != nobody || !strings.Contains(errOut, "--yes") || len(b.maintaining) != 0 {
		t.Errorf("no terminal: %d %q %q %+v", code, out, errOut, b.maintaining)
	}
	code, out, errOut = typing("n\n", "maintenance", "on")
	if code != 1 || out != nobody+"Close it anyway? [y/N] " || errOut != "Nothing was changed\n" || len(b.maintaining) != 0 {
		t.Errorf("no: %d %q %q %+v", code, out, errOut, b.maintaining)
	}
	code, _, errOut = typing("y\n", "maintenance", "on")
	if code != 0 || len(b.maintaining) != 1 || !b.maintaining[0].Agreed {
		t.Errorf("yes: %d %q %+v", code, errOut, b.maintaining)
	}
	b.maintaining = nil
	code, out, errOut = call("maintenance", "on", "--yes")
	if code != 0 || out != nobody || len(b.maintaining) != 1 || !b.maintaining[0].Agreed {
		t.Errorf("--yes: %d %q %q %+v", code, out, errOut, b.maintaining)
	}

	t.Setenv("LC_ALL", "es")
	b.maintenancePlan, b.maintaining = asks(msg("maintenance.admins_out", "Ana")), nil
	_, out, errOut = typing("n\n", "maintenance", "off")
	if out != "! Minecraft desconectará a estos administradores, que no están en la whitelist: Ana\n¿Abrirlo de todos modos? [s/N] " ||
		errOut != "No se ha cambiado nada\n" || len(b.maintaining) != 0 {
		t.Errorf("off: %q %q %+v", out, errOut, b.maintaining)
	}

	// Something new to agree to comes up between the plan and the request.
	t.Setenv("LC_ALL", "C")
	shown := 0
	b.maintenancePlan = func(bool) (api.MaintenancePlan, error) {
		shown++
		if shown == 1 {
			return api.MaintenancePlan{}, nil
		}
		return api.MaintenancePlan{Asks: []i18n.Message{msg("maintenance.no_admins")}}, nil
	}
	b.setMaintenance = func(r api.MaintenanceRequest, _ func(api.Progress)) error {
		if !r.Agreed {
			return api.ErrMaintenanceAsks
		}
		return nil
	}
	code, out, errOut = typing("y\n", "maintenance", "on")
	if r := b.maintaining; code != 0 || shown != 2 || len(r) != 2 || r[0].Agreed || !r[1].Agreed || r[0].ID == r[1].ID ||
		out != "! that has to be agreed to first\n"+nobody+"Close it anyway? [y/N] " {
		t.Errorf("new: %d %q %q %+v", code, out, errOut, r)
	}
	shown, b.maintaining = 0, nil
	code, out, errOut = call("maintenance", "on")
	if code != 1 || !strings.Contains(errOut, "--yes") || len(b.maintaining) != 1 {
		t.Errorf("new without a terminal: %d %q %q", code, out, errOut)
	}
}

// What the service would refuse is refused before anything is asked.
func TestMaintenanceRefusesBeforeAsking(t *testing.T) {
	planned := 0
	b := &fakeBackend{maintenancePlan: func(bool) (api.MaintenancePlan, error) {
		planned++
		return api.MaintenancePlan{Asks: []i18n.Message{msg("maintenance.no_admins")}}, nil
	}}
	serve(t, place(t), b)
	warn := map[string]string{
		"en": "Error: --warn must be 0, for no warning, or at least 1s, like 30s or 1m\n",
		"es": "Error: --warn tiene que ser 0, sin aviso, o al menos 1s, como 30s o 1m\n",
	}
	long := map[string]string{
		"en": "Error: a reason is one line of at most 100 characters, without control characters\n",
		"es": "Error: un motivo es una línea de como mucho 100 caracteres, sin caracteres de control\n",
	}
	selector := map[string]string{"en": "@", "es": "@"} // whatever it says
	for _, tt := range []struct {
		args []string
		want map[string]string
	}{
		{[]string{"--warn", "-5s"}, warn},
		{[]string{"--warn", "500ms"}, warn},
		{[]string{"--warn=-5s", "--yes"}, warn},
		{[]string{strings.Repeat("x", 101)}, long},
		{[]string{"one\ntwo"}, long},
		{[]string{"ask", "@a"}, selector},
	} {
		for _, lang := range []string{"en", "es"} {
			t.Setenv("LC_ALL", lang)
			code, out, errOut := typing("y\n", append([]string{"maintenance", "on"}, tt.args...)...)
			if code != 1 || out != "" || !strings.Contains(errOut, tt.want[lang]) || planned != 0 || len(b.maintaining) != 0 {
				t.Errorf("%s %q: %d %q %q, %d plans", lang, tt.args, code, out, errOut, planned)
			}
		}
	}
}

// The descriptions of the commands are in a column, after the longest name.
func TestHelpColumns(t *testing.T) {
	place(t)
	for lang, title := range map[string]string{"en_US.UTF-8": "Commands:\n", "es_ES.UTF-8": "Comandos:\n"} {
		t.Setenv("LC_ALL", lang)
		_, out, _ := call("--help")
		_, list, _ := strings.Cut(out, title)
		list, _, _ = strings.Cut(list, "\n\n")
		columns := map[int]bool{}
		for line := range strings.SplitSeq(list, "\n") {
			name, rest, _ := strings.Cut(strings.TrimSpace(line), " ")
			columns[len(line)-len(strings.TrimLeft(rest, " "))] = true
			if n := utf8.RuneCountInString(line); n > 100 {
				t.Errorf("%s, %s: %d characters", lang, name, n)
			}
		}
		if len(columns) != 1 || !strings.Contains(list, "maintenance") {
			t.Errorf("%v\n%s", columns, out)
		}
	}
}

func TestMaintenanceCtrlC(t *testing.T) {
	testutil.NotAsRoot(t)
	p := place(t)
	t.Setenv("TERM", "xterm")
	installServer(t, p.ServerDir)
	// Nobody answers there, so it is not known whether anybody plays.
	must(t, os.WriteFile(filepath.Join(p.ServerDir, "server.properties"), []byte("server-ip=127.0.0.1\nserver-port=1\n"), 0o644))
	must(t, os.WriteFile(filepath.Join(p.ServerDir, "ops.json"), []byte(`[{"uuid":"00000000-0000-0000-0000-000000000001","name":"Ana","level":4}]`), 0o644))
	must(t, os.WriteFile(p.Config, []byte("[server]\nwarn_players = \"60s\"\n"), 0o644))
	startService(t, p)
	s := inTerminal(t, "maintenance", "on", "new", "disk")
	s.shows("Warning the players: 60 s. Ctrl+C cancels it")
	io.WriteString(s.keys, "\x03")
	s.shows("exit code 130")
	s.shows("Minecraft has been left as it was")
	st, err := api.Dial(p.Socket).Status(t.Context())
	must(t, err)
	if st.Maintenance != nil || st.Operation != nil || st.Phase != "running" {
		t.Errorf("%+v", st)
	}
	if _, err := os.Stat(filepath.Join(p.ServerDir, ".mcsctl", "maintenance.json")); !os.IsNotExist(err) {
		t.Errorf("a file was left: %v", err)
	}
}

func TestStatusLineOfMaintenance(t *testing.T) {
	now := time.Now()
	since := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	other := time.Date(2026, 1, 2, 9, 5, 0, 0, time.Local)
	var m api.Maintenance
	var warnings []i18n.Message
	b := &fakeBackend{status: func() api.Status {
		maintenance := m
		return api.Status{Phase: "running", Configured: true, Loader: "fabric", GameVersion: "26.3", Maintenance: &maintenance, Warnings: warnings}
	}}
	serve(t, place(t), b)
	for _, tt := range []struct {
		name, lang string
		m          api.Maintenance
		warning    string
		want       string
	}{
		{"closed", "en", api.Maintenance{Since: since, User: "ana", Reason: "new disk"}, "",
			"Maintenance since 00:00 (ana) · administrators only · new disk"},
		{"closed", "es", api.Maintenance{Since: since, User: "ana", Reason: "cambio de disco"}, "",
			"Mantenimiento desde las 00:00 (ana) · solo administradores · cambio de disco"},
		{"another day", "en", api.Maintenance{Since: other, User: "ana"}, "",
			"Maintenance since 2026-01-02 09:05 (ana) · administrators only"},
		{"another day", "es", api.Maintenance{Since: other, User: "ana"}, "",
			"Mantenimiento desde el 2026-01-02 09:05 (ana) · solo administradores"},
		{"open", "en", api.Maintenance{Since: since, User: "ana", Reason: "x", Open: true}, "",
			"Maintenance: the server is OPEN, somebody used /whitelist off. Close it with: mcsctl maintenance on"},
		{"open", "es", api.Maintenance{Since: since, User: "ana", Open: true}, "",
			"Mantenimiento: el servidor está ABIERTO, alguien usó /whitelist off. Ciérralo con: mcsctl maintenance on"},
		{"half closed", "en", api.Maintenance{Since: since, User: "ana", Reason: "x", Open: true}, "maintenance.left_closing",
			"Maintenance since 00:00 (ana) · x"},
		{"half open", "es", api.Maintenance{Since: since, User: "ana"}, "maintenance.left_opening",
			"Mantenimiento desde las 00:00 (ana)"},
		{"controls", "en", api.Maintenance{Since: since, User: "a\x1b[31mna", Reason: "a\x1b[2Jb\nc\u202e\x07"}, "",
			"Maintenance since 00:00 (ana) · administrators only · abc"},
		{"nothing to read", "en", api.Maintenance{Since: since, User: "ana", Reason: "\x1b[2J"}, "",
			"Maintenance since 00:00 (ana) · administrators only"},
	} {
		t.Setenv("LC_ALL", tt.lang)
		m, warnings = tt.m, nil
		if tt.warning != "" {
			warnings = []i18n.Message{msg(tt.warning)}
		}
		code, out, errOut := call("status")
		lines := strings.Split(out, "\n")
		if code != 0 || errOut != "" || len(lines) < 2 || lines[1] != tt.want {
			t.Errorf("%s %s: %d %q\n%s\nwant %s", tt.name, tt.lang, code, errOut, out, tt.want)
		}
	}
	m, warnings = api.Maintenance{Since: other, User: "ana", Reason: "a\x1b[2J\u202eb"}, nil
	code, out, _ := call("status", "--json")
	var st api.Status
	must(t, json.Unmarshal([]byte(out), &st))
	if code != 0 || st.Maintenance == nil || st.Maintenance.Reason != m.Reason || strings.ContainsAny(out, "\x1b\u202e") {
		t.Errorf("--json: %d %s", code, out)
	}
}
