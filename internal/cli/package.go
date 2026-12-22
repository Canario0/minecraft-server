// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// packageNotes are the texts that the scripts of the package print, and how many values
// each one takes. The scripts run as root while the package is installed or upgraded.
var packageNotes = map[string]int{
	"java": 1, "user_created": 0, "user_existed": 0, "permission": 0, "relogin": 0, "next": 0,
	"not_started": 0, "systemd_failed": 1, "taken": 1, "not_taken": 1, "reload_failed": 1, "unit_changed": 0,
}

// packageNote prints one of them in the language of the person, as every other text.
func (a *app) packageNote() *cobra.Command {
	return &cobra.Command{
		Use: "package-note NOTE [VALUE]", Hidden: true,
		RunE: func(_ *cobra.Command, args []string) error {
			if len(args) == 0 {
				return fail("cli.unknown", "package-note")
			}
			n, ok := packageNotes[args[0]]
			if !ok || len(args)-1 != n {
				return fail("cli.unknown", "package-note "+strings.Join(args, " "))
			}
			values := make([]any, n)
			for i, v := range args[1:] {
				values[i] = v
			}
			for line := range strings.Lines(a.text.T("package."+args[0], values...)) {
				fmt.Fprintln(a.out, logs.Sanitize(strings.TrimSuffix(line, "\n")))
			}
			return nil
		},
	}
}
