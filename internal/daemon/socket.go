// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/Canario0/minecraft-server/internal/api"
)

const socketMode = 0o660 // whoever is in the group manages the server

// listen opens the socket at path. The caller holds the lock, so a socket that is
// already there belongs to nobody and is replaced. Anything else is left alone.
func listen(path string) (*net.UnixListener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return nil, cannotUse(filepath.Dir(path), err)
	}
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, cannotUse(path, err)
	case fi.Mode().Type() != os.ModeSocket:
		return nil, api.Fail(http.StatusConflict, "daemon.not_socket", path)
	default:
		if err := os.Remove(path); err != nil {
			return nil, cannotUse(path, err)
		}
	}
	f, err := bind(path)
	if err != nil {
		return nil, cannotUse(path, err)
	}
	defer f.Close() // FileListener has its own copy
	l, err := net.FileListener(f)
	if err != nil {
		os.Remove(path)
		return nil, cannotUse(path, err)
	}
	return l.(*net.UnixListener), nil
}

// bind does what net.Listen does, with the permissions set between bind and
// listen. Nobody can connect before listen, so nobody can do it with others.
func bind(path string) (*os.File, error) {
	syscall.ForkLock.RLock()
	fd, err := unix.Socket(unix.AF_UNIX, unix.SOCK_STREAM, 0)
	if err == nil {
		unix.CloseOnExec(fd)
	}
	syscall.ForkLock.RUnlock()
	if err != nil {
		return nil, os.NewSyscallError("socket", err)
	}
	f := os.NewFile(uintptr(fd), path)
	if err := unix.Bind(fd, &unix.SockaddrUnix{Name: path}); err != nil {
		f.Close()
		return nil, os.NewSyscallError("bind", err)
	}
	err = os.Chmod(path, socketMode)
	if err == nil {
		err = os.NewSyscallError("listen", unix.Listen(fd, unix.SOMAXCONN))
	}
	if err != nil {
		f.Close()
		os.Remove(path)
		return nil, err
	}
	return f, nil
}
