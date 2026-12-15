package i18n

import (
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

// IsReason reports whether a is a reason that Reason or ReasonAt gives.
func IsReason(a string) bool {
	key, _, _ := strings.Cut(a, sep)
	_, ok := en[key]
	return ok && strings.HasPrefix(key, reasonPrefix)
}

// arg is a in the language of the catalogue if it is a reason.
func (p *Printer) arg(a string) string {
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
