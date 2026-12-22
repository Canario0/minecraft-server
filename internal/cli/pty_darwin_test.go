// SPDX-License-Identifier: GPL-3.0-only

package cli

import (
	"bytes"
	"os"
	"unsafe"

	"golang.org/x/sys/unix"
)

const getTermios = unix.TIOCGETA

// inputQueued is the request for how much the program has to read.
const inputQueued = 0x4004667f // FIONREAD, which x/sys does not have

// openPTY returns the side of the person and the one of the program.
func openPTY() (person, program *os.File, err error) {
	person, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY, 0)
	if err != nil {
		return nil, nil, err
	}
	var name [128]byte
	for _, step := range []struct {
		request uint
		arg     uintptr
	}{{unix.TIOCPTYGRANT, 0}, {unix.TIOCPTYUNLK, 0}, {unix.TIOCPTYGNAME, uintptr(unsafe.Pointer(&name))}} {
		if _, _, errno := unix.Syscall(unix.SYS_IOCTL, person.Fd(), uintptr(step.request), step.arg); errno != 0 {
			return nil, nil, errno
		}
	}
	end := max(bytes.IndexByte(name[:], 0), 0)
	program, err = os.OpenFile(string(name[:end]), os.O_RDWR|unix.O_NOCTTY, 0)
	return person, program, err
}
