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

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/api"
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
			st, err := api.Dial(a.p.Socket).StatusWithPlayers(ctx)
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

// broken reports whether there is a server that cannot be used as it is.
func broken(st api.Status) bool {
	return st.Phase == string(supervisor.Failed) ||
		st.Phase == string(supervisor.Stopped) && !st.Configured && st.Reason.Key != ""
}

func statusCode(st api.Status) int {
	if broken(st) {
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

// printJSON writes st as it is. What could control the terminal goes as \u escapes,
// which mean the same.
func (a *app) printJSON(st api.Status) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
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
	_, err = fmt.Fprintln(a.out, b.String())
	return err
}

func (a *app) printStatus(st api.Status) {
	phase := supervisor.Phase(st.Phase)
	unconfigured := phase == supervisor.Stopped && !st.Configured && st.Reason.Key == ""
	mark, word := "○", "cli.phase."+st.Phase
	switch {
	case broken(st):
		mark, word = "✗", "cli.phase.failed"
	case unconfigured:
		word = "cli.phase.unconfigured"
	case phase == supervisor.Running:
		mark = "●"
	}

	title := a.text.T(word)
	if title == word { // a phase of a newer service
		title = st.Phase
	}
	rows := [][2]string{{mark + " " + title, ""}}
	if st.Configured {
		rows[0][1] = capital(clean(st.Loader)) + " " + st.GameVersion
		if !st.Since.IsZero() {
			rows[0][1] += "   " + duration(time.Since(st.Since))
		}
	}
	if phase == supervisor.Running {
		rows = append(rows, [2]string{a.text.T("cli.players"), a.players(st.Players)}, [2]string{a.text.T("cli.memory"), a.memory(st)})
	}
	if st.Reason.Key != "" {
		rows = append(rows, [2]string{a.text.T("cli.reason"), a.text.M(st.Reason)})
	}
	width := 13
	if !unconfigured {
		for _, r := range rows {
			width = max(width, utf8.RuneCountInString(r[0])+2)
		}
	}
	for _, r := range rows {
		a.line(fmt.Sprintf("%-*s%s", width, r[0], r[1]))
	}
	if unconfigured {
		a.line(a.text.T("daemon.not_configured"))
	}
	for _, w := range st.Warnings {
		a.line("! " + a.text.M(w))
	}
	if olderVersion(st.Version, a.version) {
		a.line("! " + a.text.T("cli.old_service", st.Version, a.version))
	}
}

func (a *app) line(text string) { fmt.Fprintln(a.out, strings.TrimRight(clean(text), " ")) }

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
		used = a.gigabytes(st.RSSBytes)
	}
	return used + " / " + a.gigabytes(st.MaxHeapBytes) + " GB"
}

func (a *app) gigabytes(n uint64) string {
	text := strings.TrimSuffix(strconv.FormatFloat(float64(n)/(1<<30), 'f', 1, 64), ".0")
	return strings.Replace(text, ".", a.text.T("cli.decimal"), 1)
}

func capital(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// duration writes the two biggest units of d, or only one if it is under an hour.
func duration(d time.Duration) string {
	days, hours, minutes := int(d.Hours())/24, int(d.Hours())%24, int(d.Minutes())%60
	pair := func(a int, unitA string, b int, unitB string) string {
		if b == 0 {
			return strconv.Itoa(a) + unitA
		}
		return strconv.Itoa(a) + unitA + " " + strconv.Itoa(b) + unitB
	}
	switch {
	case d >= 24*time.Hour:
		return pair(days, "d", hours, "h")
	case d >= time.Hour:
		return pair(hours, "h", minutes, "m")
	case d >= time.Minute:
		return strconv.Itoa(minutes) + "m"
	}
	return strconv.Itoa(max(0, int(d.Seconds()))) + "s" // the clock may go back
}

// olderVersion reports whether the service is an older release than the command.
// What is not a release, like a development build, cannot be compared.
func olderVersion(service, command string) bool {
	s, ok1 := release(service)
	c, ok2 := release(command)
	if !ok1 || !ok2 {
		return false
	}
	for i := range s {
		if s[i] != c[i] {
			return s[i] < c[i]
		}
	}
	return false
}

// release reads a version like v1.2.3 or 1.2.3.
func release(version string) (v [3]uint64, ok bool) {
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) != len(v) {
		return v, false
	}
	for i, p := range parts {
		n, err := strconv.ParseUint(p, 10, 32)
		if err != nil {
			return v, false
		}
		v[i] = n
	}
	return v, true
}
