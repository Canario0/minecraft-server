package i18n

import (
	"math"
	"strconv"
	"strings"
)

// sizePrefix begins an argument that is a number of bytes, which Size makes.
const sizePrefix = "\x1d"

// Size is n bytes as the argument of a Message: M writes it as Bytes does, in the
// language of whoever reads it.
func Size(n int64) string { return sizePrefix + strconv.FormatInt(n, 10) }

// SizeOf is the number of bytes of an argument that Size made.
func SizeOf(a string) (int64, bool) {
	digits, ok := strings.CutPrefix(a, sizePrefix)
	if !ok {
		return 0, false
	}
	n, err := strconv.ParseInt(digits, 10, 64)
	return n, err == nil
}

// Bytes writes n in binary units: whole MB under a gigabyte, and GB with one decimal,
// with the decimal mark of the language. Something is never shown as nothing.
func (p *Printer) Bytes(n int64) string {
	const mb, gb = 1 << 20, 1 << 30
	switch {
	case n <= 0:
		return "0 MB"
	case n < gb:
		whole := int64(math.Round(float64(n) / mb))
		if whole == 0 {
			return "<1 MB"
		}
		return strconv.FormatInt(whole, 10) + " MB"
	}
	text := strings.TrimSuffix(strconv.FormatFloat(float64(n)/gb, 'f', 1, 64), ".0")
	return strings.Replace(text, ".", p.T("cli.decimal"), 1) + " GB"
}
