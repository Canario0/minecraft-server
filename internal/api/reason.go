// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// Invisible reports whether r is a control or formatting character, which can
// break a line or change how the rest of it looks.
func Invisible(r rune) bool {
	const zeroWidthJoiner = '\u200d' // part of many emoji
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp) && r != zeroWidthJoiner
}

// selector is what Minecraft changes for names, wherever it is in a reason.
var selector = regexp.MustCompile(`@[aeprsn]`)

// CheckReason lets through a reason that can be part of a console command.
func CheckReason(reason string) error {
	if utf8.RuneCountInString(reason) > MaxReason || strings.ContainsFunc(reason, Invisible) {
		return Fail(http.StatusBadRequest, "players.bad_reason", strconv.Itoa(MaxReason))
	}
	if selector.MatchString(reason) {
		return Fail(http.StatusBadRequest, "players.reason_selector")
	}
	return nil
}
