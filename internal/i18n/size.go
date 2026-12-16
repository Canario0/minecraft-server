package i18n

import (
	"math"
	"strconv"
	"strings"
)

const sizePrefix = "\x1d"

// Size is n bytes as an argument of a Message, written by M in the reader's language.
func Size(n int64) string { return sizePrefix + strconv.FormatInt(n, 10) }

// SizeOf reads what Size made.
func SizeOf(a string) (int64, bool) {
	digits, ok := strings.CutPrefix(a, sizePrefix)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	return n, err == nil
}

// Bytes is in binary units: whole MB under a GB, GB with one decimal.
func (p *Printer) Bytes(n int64) string {
	const mb, gb = 1 << 20, 1 << 30
	if n <= 0 {
		return "0 MB"
	}
	if whole := int64(math.Round(float64(n) / mb)); whole < 1024 {
		if whole == 0 {
			return "<1 MB"
		}
		return strconv.FormatInt(whole, 10) + " MB"
	}
	text := strings.TrimSuffix(strconv.FormatFloat(float64(n)/gb, 'f', 1, 64), ".0")
	return strings.Replace(text, ".", p.T("cli.decimal"), 1) + " GB"
}
