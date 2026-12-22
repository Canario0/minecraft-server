// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"encoding/json"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/Canario0/minecraft-server/internal/logs"
)

// NameMost is the most characters of the name of a backup.
const NameMost = 60

const zeroWidthJoiner = '‍' // part of many emoji

// CleanName is name without the spaces that say nothing, or why it cannot be one. An empty
// one is no name.
func CleanName(name string) (string, error) {
	hidden := func(r rune) bool { return !unicode.IsPrint(r) && r != zeroWidthJoiner && !unicode.Is(unicode.Zs, r) }
	clean := strings.Join(strings.Fields(name), " ")
	if logs.Sanitize(name) != name || strings.ContainsFunc(name, hidden) || utf8.RuneCountInString(clean) > NameMost ||
		clean != "" && !strings.ContainsFunc(clean, seen) {
		return "", fail(nil, "backup.bad_name", strconv.Itoa(NameMost))
	}
	return clean, nil
}

// seen reports whether r shows something by itself, unlike a joiner or a variant.
func seen(r rune) bool { return unicode.In(r, unicode.L, unicode.N, unicode.P, unicode.S) }

// recordedName is the name in a record, which a person may have written: what cannot be
// shown is left out, and what is not a text is no name.
func recordedName(raw json.RawMessage) string {
	var name string
	if len(raw) == 0 || json.Unmarshal(raw, &name) != nil {
		return ""
	}
	name = strings.Map(func(r rune) rune {
		if unicode.IsPrint(r) || r == zeroWidthJoiner || unicode.IsSpace(r) {
			return r
		}
		return -1
	}, logs.Sanitize(name))
	if r := []rune(strings.Join(strings.Fields(name), " ")); len(r) > NameMost {
		name = string(r[:NameMost])
	}
	name, _ = CleanName(name)
	return name
}

// Rename gives a backup a name, or takes it away if it is empty. Nothing else changes.
func (s Store) Rename(id, name string) (Info, error) {
	name, err := CleanName(name)
	if err != nil {
		return Info{}, err
	}
	return s.change(id, "name", func(i *Info) any { i.Name = name; return name })
}
