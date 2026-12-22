// SPDX-License-Identifier: GPL-3.0-only

// Package handoff replaces the running process with another binary while its
// child process and open files stay alive.
package handoff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	envVar = "MCSCTL_HANDOFF"
	// offerVar has the payload for the new binary to look at it in a check.
	offerVar = "MCSCTL_HANDOFF_CHECK"
	// accepted is what the new binary prints if it understands an offer. Without it
	// a binary that knows nothing about handoffs would seem to be fine.
	accepted = "mcsctl: handoff accepted"

	// maxVar is what Linux allows for a variable with its name and the final zero.
	maxVar = 128 << 10

	// Base64 turns this into 86 KiB, which leaves room for the rest of Payload.
	maxPending = 64 << 10

	// CheckTimeout is how long Check waits for the program.
	CheckTimeout = 10 * time.Second
	maxOutput    = 1 << 10 // of a check
)

// Payload is what the old process tells the new one, which can be a newer or an
// older version: the fields that are here cannot change. It can take 128 KiB once
// encoded, so Data has to stay small; Exec fails if it does not fit.
type Payload struct {
	Files    map[string]uintptr `json:"files"`
	ChildPID int                `json:"child_pid"`
	GuardPID int                `json:"guard_pid"` // filled in by Exec
	Pending  []byte             `json:"pending"`   // bytes read from stdout without a newline yet
	Data     json.RawMessage    `json:"data"`      // owned by the caller

	Guard *Guard `json:"-"` // of the child, set by Inherited; may be nil
}

// encode returns the payload as the value of the variable called name.
func (p Payload) encode(name string) (string, error) {
	data, err := json.Marshal(p)
	if err != nil {
		return "", fmt.Errorf("handoff: encode payload: %w", err)
	}
	if v := name + "=" + string(data); len(v) < maxVar {
		return v, nil
	}
	return "", fmt.Errorf("handoff: the payload takes %d bytes, the limit is %d: %w", len(data), maxVar, ErrTooBig)
}

func checkAbsolute(binary string) error {
	if !filepath.IsAbs(binary) {
		return fmt.Errorf("handoff: %q is not an absolute path", binary)
	}
	return nil
}

// Exec replaces the current process with binary, an absolute path, which finds
// files and p through Inherited. args does not include the program name. p.Files is
// filled in here. sig, which may be nil, is suspended on the way.
//
// If there is a child, a Guard goes with it until the new process dismisses it.
//
// It only returns on failure, and then the process can carry on as before. If sig
// was told to exit meanwhile, the error is the cause of its context.
// The caller must have stopped reading from files: bytes that a goroutine has
// read and not put in p.Pending are lost.
func Exec(binary string, args []string, files map[string]*os.File, p Payload, sig *Signals) (err error) {
	if err := checkAbsolute(binary); err != nil {
		return err
	}
	if len(p.Pending) > maxPending {
		return fmt.Errorf("handoff: %d pending bytes, the limit is %d: %w", len(p.Pending), maxPending, ErrTooBig)
	}

	if p.ChildPID != 0 {
		guard, err := startGuard(p.ChildPID)
		if err != nil {
			return fmt.Errorf("handoff: start the guard: %w", err)
		}
		defer guard.Dismiss()
		all := map[string]*os.File{guardFile: guard.file}
		maps.Copy(all, files)
		files, p.GuardPID = all, guard.pid
	}

	// No other goroutine may start a process while the files are inheritable,
	// or that process would get them too.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	p.Files = make(map[string]uintptr, len(files))
	for name, f := range files {
		fd, err2 := setCloseOnExec(f, false)
		if err2 != nil {
			return fmt.Errorf("handoff: keep %s open: %w", name, err2)
		}
		defer func() {
			if _, err2 := setCloseOnExec(f, true); err2 != nil {
				err = errors.Join(err, fmt.Errorf("handoff: every new process will inherit %s: %w", name, err2))
			}
		}()
		p.Files[name] = fd
	}

	payload, err := p.encode(envVar)
	if err != nil {
		return err
	}
	env := append(os.Environ(), payload)
	if sig != nil {
		defer sig.resume()
		if err := sig.suspend(); err != nil {
			return err
		}
	}
	err = syscall.Exec(binary, append([]string{binary}, args...), env)
	return fmt.Errorf("handoff: exec %s: %w", binary, err)
}

// setCloseOnExec goes through SyscallConn because Fd would put the descriptor
// in blocking mode.
func setCloseOnExec(f *os.File, on bool) (uintptr, error) {
	conn, err := f.SyscallConn()
	if err != nil {
		return 0, err
	}
	flags := 0
	if on {
		flags = unix.FD_CLOEXEC
	}
	var num uintptr
	var fcntlErr error
	err = conn.Control(func(fd uintptr) {
		num = fd
		_, fcntlErr = unix.FcntlInt(fd, unix.F_SETFD, flags)
	})
	return num, errors.Join(err, fcntlErr)
}

// Inherited returns what the previous process passed to Exec, or a nil payload
// if this process was started normally. Call it once, before starting any
// other process: until then the files would leak into it, and so would anything
// else that this process was started with.
//
// With an error the payload has what could be read. Dismiss its guard when the child
// is taken care of, and not if that fails.
func Inherited() (*Payload, map[string]*os.File, error) {
	keepToItself()
	raw, ok := os.LookupEnv(envVar)
	if !ok {
		return nil, nil, nil
	}
	if err := os.Unsetenv(envVar); err != nil {
		return nil, nil, fmt.Errorf("handoff: %w", err)
	}
	var p Payload
	err := json.Unmarshal([]byte(raw), &p) // it goes on after a field of another type
	if err != nil {
		err = fmt.Errorf("handoff: decode payload: %w", err)
	}
	files := make(map[string]*os.File, len(p.Files))
	for name, fd := range p.Files {
		if _, err2 := unix.FcntlInt(fd, unix.F_SETFD, unix.FD_CLOEXEC); err2 != nil {
			err = errors.Join(err, fmt.Errorf("handoff: inherited %s: %w", name, err2))
			continue
		}
		files[name] = os.NewFile(fd, name)
	}
	if p.GuardPID != 0 && files[guardFile] != nil {
		p.Guard = &Guard{p.GuardPID, files[guardFile]}
		delete(files, guardFile)
	}
	return &p, files, err
}

// Offered returns the payload that Check passed to this process, or nil. Its Files
// only have names.
func Offered() (*Payload, error) {
	raw, ok := os.LookupEnv(offerVar)
	if !ok {
		return nil, nil
	}
	var p Payload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil, fmt.Errorf("handoff: decode payload: %w", err)
	}
	return &p, nil
}

// Accept writes to out, the standard output, that the offered payload is fine.
func Accept(out io.Writer) error {
	_, err := fmt.Fprintln(out, accepted)
	return err
}

// Check runs "<binary> serve --check", where binary is an absolute path, offering it
// a payload like p, whose Files only need names. It returns an error, with the
// command's output, if it cannot run, fails, takes too long or does not accept it.
func Check(ctx context.Context, binary string, p Payload) error {
	if err := checkAbsolute(binary); err != nil {
		return err
	}
	offer, err := p.encode(offerVar)
	if err != nil {
		return err
	}
	parent := ctx
	ctx, cancel := context.WithTimeout(ctx, CheckTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "serve", "--check")
	cmd.Env = append(os.Environ(), offer)
	var stdout, stderr firstBytes
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	// A group of its own, so that nothing it starts is left behind.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	// Do not wait for grandchildren that keep the output open.
	cmd.WaitDelay = time.Second
	if err = cmd.Start(); err == nil {
		err = cmd.Wait()
	}
	switch {
	case err == nil && strings.TrimSpace(string(stdout)) == accepted:
		return nil
	case err == nil:
		err = ErrRefused
	case parent.Err() != nil:
		err = parent.Err()
	case ctx.Err() != nil:
		err = ErrNoAnswer
	}
	msg := strings.TrimSpace(string(stderr))
	if msg == "" {
		msg = strings.TrimSpace(string(stdout))
	}
	return &CheckError{Binary: binary, Err: err, Output: strings.ToValidUTF8(msg, "?")}
}

// Why Check may refuse a program, besides the errors of running it.
var (
	ErrRefused = errors.New("it does not accept a handoff")
	// ErrTooBig is in the error when what has to be passed on does not fit.
	ErrTooBig   = errors.New("too big to pass on")
	ErrNoAnswer = fmt.Errorf("it does not answer in %v", CheckTimeout)
)

// CheckError is why Check refused a program, with what it said, if anything.
type CheckError struct {
	Binary string
	Err    error
	Output string // the beginning of stderr, or else of stdout
}

func (e *CheckError) Error() string {
	if e.Output != "" {
		return fmt.Sprintf("check %s: %v: %s", e.Binary, e.Err, e.Output)
	}
	return fmt.Sprintf("check %s: %v", e.Binary, e.Err)
}

func (e *CheckError) Unwrap() error { return e.Err }

// firstBytes keeps the first maxOutput bytes that are written to it.
type firstBytes []byte

func (b *firstBytes) Write(p []byte) (int, error) {
	*b = append(*b, p[:min(len(p), maxOutput-len(*b))]...)
	return len(p), nil
}
