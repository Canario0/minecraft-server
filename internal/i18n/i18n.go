// SPDX-License-Identifier: GPL-3.0-only

// Package i18n translates user-facing text. Keys that travel between processes
// (as Message) take only %s arguments.
package i18n

import (
	"fmt"
	"strings"
)

// Message is a translatable text that can cross the wire as JSON.
type Message struct {
	Key  string   `json:"key"`
	Args []string `json:"args,omitempty"`
}

// forceTail ends the texts that offer to force a stop.
const forceTail = ": mcsctl stop --force"

var catalogues = map[string]map[string]string{"en": en, "es": es}

type Printer struct{ cat map[string]string }

// Detect resolves the language setting ("auto", "en" or "es") to "en" or "es".
// In auto mode the first of LC_ALL, LC_MESSAGES and LANG that is set decides.
func Detect(setting string, env func(string) string) string {
	if setting == "en" || setting == "es" {
		return setting
	}
	for _, k := range []string{"LC_ALL", "LC_MESSAGES", "LANG"} {
		if v := env(k); v != "" {
			if strings.HasPrefix(strings.ToLower(v), "es") {
				return "es"
			}
			return "en"
		}
	}
	return "en"
}

// New returns a printer for lang, falling back to English.
func New(lang string) *Printer {
	cat, ok := catalogues[lang]
	if !ok {
		cat = en
	}
	return &Printer{cat: cat}
}

// T formats the text for key. An unknown key is returned as is.
func (p *Printer) T(key string, args ...any) string {
	format, ok := p.cat[key]
	if !ok {
		return key
	}
	return fmt.Sprintf(format, args...)
}

// M formats m. The arguments that are reasons (see Reason) are translated too.
func (p *Printer) M(m Message) string {
	args := make([]any, len(m.Args))
	for i, a := range m.Args {
		args[i] = p.arg(a)
	}
	return p.T(m.Key, args...)
}
