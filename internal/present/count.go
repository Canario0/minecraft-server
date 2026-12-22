// SPDX-License-Identifier: GPL-3.0-only

package present

import (
	"strconv"

	"github.com/Canario0/minecraft-server/internal/i18n"
)

// Downloads is n short: 999, 12K, 1.2M, with the decimal mark of the language.
func Downloads(p *i18n.Printer, n int64) string {
	for _, u := range []struct {
		size   int64
		suffix string
	}{{1_000_000_000, "G"}, {1_000_000, "M"}, {1_000, "K"}} {
		if n < u.size {
			continue
		}
		tenths := (n*10 + u.size/2) / u.size
		if tenths >= 100 {
			return strconv.FormatInt((tenths+5)/10, 10) + u.suffix
		}
		return strconv.FormatInt(tenths/10, 10) + p.T("cli.decimal") + strconv.FormatInt(tenths%10, 10) + u.suffix
	}
	return strconv.FormatInt(max(n, 0), 10)
}
