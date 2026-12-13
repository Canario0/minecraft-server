// Package handoff replaces the running process with another binary while its
// child process and open files stay alive.
package handoff

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const (
	envVar = "MCSCTL_HANDOFF"

	// Base64 turns this into 86 KiB, which leaves room for the rest of Payload.
	maxPending = 64 << 10

	checkTimeout = 10 * time.Second
)

// Payload is what the old process tells the new one. Linux caps it at 128 KiB
// once encoded, so Data has to stay small; Exec fails if it does not fit.
type Payload struct {
	Files    map[string]uintptr `json:"files"` // "stdin", "stdout", "listener", "lock"
	ChildPID int                `json:"child_pid"`
	Pending  []byte             `json:"pending"` // bytes read from stdout without a newline yet
	Data     json.RawMessage    `json:"data"`    // owned by the caller
}

// Exec replaces the current process with binary, which finds files and p through
// Inherited. args does not include the program name. p.Files is filled in here.
//
// It only returns on failure, and then the process can carry on as before.
// The caller must have stopped reading from files: bytes that a goroutine has
// read and not put in p.Pending are lost.
func Exec(binary string, args []string, files map[string]*os.File, p Payload) error {
	if len(p.Pending) > maxPending {
		return fmt.Errorf("handoff: %d pending bytes, the limit is %d", len(p.Pending), maxPending)
	}

	// No other goroutine may start a process while the files are inheritable,
	// or that process would get them too.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()

	p.Files = make(map[string]uintptr, len(files))
	for name, f := range files {
		fd, err := setCloseOnExec(f, false)
		if err != nil {
			return fmt.Errorf("handoff: keep %s open: %w", name, err)
		}
		defer setCloseOnExec(f, true)
		p.Files[name] = fd
	}

	payload, err := json.Marshal(p)
	if err != nil {
		return fmt.Errorf("handoff: encode payload: %w", err)
	}
	env := append(os.Environ(), envVar+"="+string(payload))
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
// other process: until then the files would leak into it.
func Inherited() (*Payload, map[string]*os.File, error) {
	raw, ok := os.LookupEnv(envVar)
	if !ok {
		return nil, nil, nil
	}
	if err := os.Unsetenv(envVar); err != nil {
		return nil, nil, fmt.Errorf("handoff: %w", err)
	}
	var p Payload
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		return nil, nil, fmt.Errorf("handoff: decode payload: %w", err)
	}
	for name, fd := range p.Files {
		if _, err := unix.FcntlInt(fd, unix.F_SETFD, unix.FD_CLOEXEC); err != nil {
			return nil, nil, fmt.Errorf("handoff: inherited %s: %w", name, err)
		}
	}
	files := make(map[string]*os.File, len(p.Files))
	for name, fd := range p.Files {
		files[name] = os.NewFile(fd, name)
	}
	return &p, files, nil
}

// Check runs "<binary> serve --check" and returns an error, with the command's
// output, if it cannot run, fails or takes too long.
func Check(ctx context.Context, binary string) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "serve", "--check")
	// Do not wait for grandchildren that keep the output open.
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if err == nil {
		return nil
	}
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return fmt.Errorf("check %s: %w: %s", binary, err, msg)
	}
	return fmt.Errorf("check %s: %w", binary, err)
}
