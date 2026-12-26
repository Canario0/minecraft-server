// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/present"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// Exit codes of status. Bad arguments give 1, as in the other commands.
const (
	exitNotRunning = 3
	exitFailed     = 4
)

// statusTimeout is much longer than the service needs.
const statusTimeout = 3 * time.Second

func (a *app) status() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use: "status", Short: a.text.T("cli.status"), Long: a.text.T("cli.status_codes"), Args: noArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx, cancel := context.WithTimeout(cmd.Context(), statusTimeout)
			defer cancel()
			c := api.Dial(a.p.Socket)
			st, err := c.StatusWithPlayers(ctx)
			if errors.Is(err, context.DeadlineExceeded) {
				err = fail("cli.no_answer")
			}
			if err != nil {
				return &exitError{exitFailed, err}
			}
			if asJSON {
				if err := a.printJSON(st); err != nil {
					return &exitError{exitFailed, err}
				}
			} else {
				a.printStatus(st)
				if names := rootJars(ctx, c, st); len(names) > 0 {
					a.rootJarsLine(names)
				}
			}
			if code := statusCode(st); code != 0 {
				return &exitError{code, nil}
			}
			return nil
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, a.text.T("cli.flag.json"))
	return cmd
}

func statusCode(st api.Status) int {
	if present.Broken(st) {
		return exitFailed
	}
	switch supervisor.Phase(st.Phase) {
	case supervisor.Running:
		return 0
	case supervisor.Stopped, supervisor.Starting, supervisor.Stopping:
		return exitNotRunning
	}
	return exitFailed
}

// printJSON writes st, what the service said, as it is.
func (a *app) printJSON(st any) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	_, err = fmt.Fprintln(a.out, escaped(data))
	return err
}

// escaped is JSON where what could control the terminal goes as \u escapes, which mean
// the same.
func escaped(data []byte) string {
	var b strings.Builder
	for _, r := range string(data) {
		if r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			for _, unit := range utf16.Encode([]rune{r}) {
				fmt.Fprintf(&b, `\u%04x`, unit)
			}
			continue
		}
		b.WriteRune(r)
	}
	return b.String()
}

// rootJars are the names of the jars of the server that belong to root, or nil if it cannot tell.
func rootJars(ctx context.Context, c *api.Client, st api.Status) []string {
	if st.Loader != "fabric" && st.Loader != "paper" {
		return nil
	}
	m, err := c.Mods(ctx)
	if err != nil {
		return nil
	}
	var names []string
	for _, j := range m.Installed {
		if j.Root {
			names = append(names, j.File)
		}
	}
	return names
}

// maxRootJars is how many jars status names.
const maxRootJars = 5

func (a *app) rootJarsLine(names []string) {
	shown := names[:min(len(names), maxRootJars)]
	list := strings.Join(shown, ", ")
	if more := len(names) - len(shown); more > 0 {
		list += " " + a.text.T("cli.status_and_more", strconv.Itoa(more))
	}
	a.line(a.text.T("cli.status_root_jars", list))
}

func (a *app) printStatus(st api.Status) {
	running, unconfigured := st.Phase == string(supervisor.Running), present.Unconfigured(st)
	mark, title := present.Phase(a.text, st)
	rows := [][2]string{{mark + " " + title, ""}}
	if st.Configured {
		rows[0][1] = present.Server(st)
		if !st.Since.IsZero() {
			rows[0][1] += "   " + present.Duration(time.Since(st.Since), "")
		}
	}
	if running {
		rows = append(rows, [2]string{a.text.T("cli.players"), a.players(st.Players)}, [2]string{a.text.T("cli.memory"), a.memory(st)})
	}
	if st.Reason.Key != "" {
		rows = append(rows, [2]string{a.text.T("cli.reason"), a.text.M(st.Reason)})
	}
	if st.Configured {
		rows = append(rows, [2]string{a.text.T("tui.backup"), a.lastBackup(st)})
	}
	if st.Updates != nil {
		rows = append(rows, [2]string{a.text.T("cli.updates_label"), a.updatesBrief(*st.Updates)})
	}
	width := 13
	if !unconfigured {
		for _, r := range rows {
			width = max(width, utf8.RuneCountInString(r[0])+2)
		}
	}
	for i, r := range rows {
		a.line(fmt.Sprintf("%-*s%s", width, r[0], r[1]))
		if i == 0 && st.Maintenance != nil {
			a.maintenanceLine(st)
		}
	}
	switch {
	case st.Setup == api.SetupForeign:
		a.line(a.text.T("cli.setup_foreign"))
	case st.Setup == api.SetupInterrupted:
		a.line(a.text.T("cli.setup_interrupted"))
	case unconfigured:
		a.line(a.text.T("daemon.not_configured"))
	case st.Setup == api.SetupRecover:
		a.line("! " + a.text.T("cli.setup_recover"))
	}
	if left, ok := present.Countdown(st, time.Now()); ok {
		a.line(a.text.T("cli."+st.Operation.Name+"_in", left))
	}
	for _, w := range st.Warnings {
		if w.Key == "" {
			continue
		}
		a.line("! " + a.text.M(w))
	}
	if st.BlamedNote.Key != "" {
		a.line("! " + a.text.M(st.BlamedNote))
	}
	for _, b := range st.Blamed {
		if b.Offer {
			a.line("  " + a.disableHint(b))
		}
	}
	if present.OlderVersion(st.Version, a.version) {
		a.line("! " + a.text.T("cli.old_service", st.Version, a.version))
	}
}

func (a *app) line(text string) { fmt.Fprintln(a.out, strings.TrimRight(logs.Sanitize(text), " ")) }

// block writes text one line of it per line: the first after lead, the rest under it.
func (a *app) block(lead, text string) {
	for l := range strings.SplitSeq(text, "\n") {
		a.line(lead + l)
		lead = strings.Repeat(" ", ansi.StringWidth(lead))
	}
}

func (a *app) players(p *api.Players) string {
	if p == nil {
		return a.text.T("cli.no_data")
	}
	text := fmt.Sprintf("%d/%d", p.Online, p.Max)
	if len(p.Names) > 0 {
		text += "   " + strings.Join(p.Names, ", ")
	}
	return text
}

func (a *app) memory(st api.Status) string {
	used := a.text.T("cli.no_data")
	if st.RSSBytes > 0 {
		used = present.Gigabytes(a.text, st.RSSBytes)
	}
	if st.MaxHeapBytes == 0 { // not known
		if st.RSSBytes > 0 {
			used += " " + a.text.T("unit.gb")
		}
		return used
	}
	return used + " / " + present.Gigabytes(a.text, st.MaxHeapBytes) + " " + a.text.T("unit.gb")
}

// lastBackup is when the last backup was made, and when is the next one.
func (a *app) lastBackup(st api.Status) string {
	if st.LastBackup == nil {
		return a.text.T("tui.backup.none")
	}
	text := a.text.T("tui.backup.ago", present.Duration(time.Since(st.LastBackup.At), " "))
	if left := time.Until(st.NextBackup); !st.NextBackup.IsZero() && left > 0 {
		text += " · " + a.text.T("tui.backups.next", present.Duration(left, " "))
	}
	return text
}

// updatesBrief says what the last look found, and where to see more.
func (a *app) updatesBrief(u api.UpdatesBrief) string {
	found := strings.Join(present.UpdatesFound(a.text, u), ", ")
	switch {
	case u.Failed && found != "":
		found += "; " + a.text.T("cli.updates_look_failed")
	case u.Failed:
		found = a.text.T("cli.updates_look_failed")
	case found == "":
		return a.text.T("cli.updates_none_brief")
	}
	return a.text.T("cli.updates_brief", found)
}
