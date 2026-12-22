// SPDX-License-Identifier: GPL-3.0-only

package i18n

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strconv"
	"strings"
	"syscall"
)

// reasonPrefix marks the keys of the reasons, which M translates where they are an
// argument. Two of them carry more, after sep: os.other the number of an error that has
// no words of its own, and os.at a path and the reason.
const (
	reasonPrefix = "os."
	sep          = "\x1f"
	otherReason  = "os.other"
	atReason     = "os.at"
	// unexpectedReason is what Known gives for an error that has no words of its own.
	unexpectedReason = "os.unexpected"
)

// reasons are the errors of the system that a person can do something about.
var reasons = []struct {
	errno syscall.Errno
	key   string
}{
	{syscall.EROFS, "os.read_only"},
	{syscall.EACCES, "os.permission"},
	{syscall.EPERM, "os.permission"},
	{syscall.ENOSPC, "os.no_space"},
	{syscall.EDQUOT, "os.quota"},
	{syscall.ENOENT, "os.not_exist"},
	{syscall.ENOTDIR, "os.not_dir"},
	{syscall.EISDIR, "os.is_dir"},
	{syscall.EEXIST, "os.exists"},
	{syscall.ENOTEMPTY, "os.not_empty"},
	{syscall.EIO, "os.io"},
	{syscall.EMFILE, "os.too_many_files"},
	{syscall.ENFILE, "os.too_many_files"},
	{syscall.ELOOP, "os.loop"},
	{syscall.ENAMETOOLONG, "os.name_too_long"},
	{syscall.ECONNREFUSED, "os.refused"},
	{syscall.ECONNRESET, "os.reset"},
	{syscall.ENETUNREACH, "os.no_network"},
	{syscall.EHOSTUNREACH, "os.no_route"},
	{syscall.ETIMEDOUT, "os.timed_out"},
}

// Reason is why err happened, as the argument of a Message: the key of a translation
// for the usual errors of the system, which M translates, or else the text of the
// error without the path, which the message names already.
func Reason(err error) string {
	var errno syscall.Errno
	if errors.As(err, &errno) {
		for _, r := range reasons {
			if r.errno == errno {
				return r.key
			}
		}
		if errno != 0 {
			return otherReason + sep + strconv.Itoa(int(errno))
		}
	}
	var pe *fs.PathError
	var le *os.LinkError
	var se *os.SyscallError
	switch {
	case errors.As(err, &pe):
		return pe.Err.Error()
	case errors.As(err, &le):
		return le.Err.Error()
	case errors.As(err, &se):
		return se.Err.Error()
	}
	return err.Error()
}

// Known is Reason where the system has words of its own, and otherwise a reason that
// says only that something unexpected happened: never the text of the system. The
// caller keeps err for the log, where its text helps.
func Known(err error) string {
	if r := Reason(err); IsReason(r) {
		return r
	}
	return unexpectedReason
}

// ReasonAt is Reason with the path that the error names, for a message that does not.
func ReasonAt(err error) string {
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		return atReason + sep + pe.Path + sep + Reason(err)
	case errors.As(err, &le):
		return atReason + sep + le.New + sep + Reason(err)
	}
	return Reason(err)
}

// EmbedMark is how what Embed makes begins: an argument that holds messages. JSON
// never holds it raw, so a text can be cut where it starts.
const EmbedMark = "\x1e"

// Embed is msgs as one argument of another Message, which M translates where it is an
// argument: for why something failed, said by another part, kept to be said later.
func Embed(msgs ...Message) string {
	data, err := json.Marshal(msgs)
	if err != nil {
		return "" // a Message is only strings
	}
	return EmbedMark + string(data)
}

// Embedded is the messages in a, if it is what Embed makes.
func Embedded(a string) ([]Message, bool) {
	data, ok := strings.CutPrefix(a, EmbedMark)
	var msgs []Message
	if !ok || json.Unmarshal([]byte(data), &msgs) != nil {
		return nil, false
	}
	return msgs, true
}

// embedded is the translation of a, if it is what Embed makes.
func (p *Printer) embedded(a string) (string, bool) {
	msgs, ok := Embedded(a)
	if !ok {
		return "", false
	}
	said := make([]string, len(msgs))
	for i, m := range msgs {
		said[i] = p.M(m)
	}
	return strings.Join(said, "; "), true
}

// IsReason reports whether a is a reason that Reason or ReasonAt gives.
func IsReason(a string) bool {
	key, _, _ := strings.Cut(a, sep)
	_, ok := en[key]
	return ok && strings.HasPrefix(key, reasonPrefix)
}

// arg is a in the language of the catalogue if it is a reason, a Size or what Embed makes.
func (p *Printer) arg(a string) string {
	if text, ok := p.embedded(a); ok {
		return text
	}
	if n, ok := SizeOf(a); ok {
		return p.Bytes(n)
	}
	if !IsReason(a) {
		return a
	}
	key, rest, _ := strings.Cut(a, sep)
	switch key {
	case atReason:
		path, reason, _ := strings.Cut(rest, sep)
		return path + ": " + p.arg(reason)
	case otherReason:
		return fmt.Sprintf(p.cat[key], rest)
	}
	return p.cat[key]
}
