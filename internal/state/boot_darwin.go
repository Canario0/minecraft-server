// SPDX-License-Identifier: GPL-3.0-only

package state

import (
	"errors"

	"golang.org/x/sys/unix"
)

// BootID identifies the current boot of the machine.
func BootID() (string, error) {
	// Not kern.boottime: it moves when the clock is adjusted.
	id, err := unix.Sysctl("kern.bootsessionuuid")
	if err != nil {
		return "", err
	}
	if id == "" {
		return "", errors.New("empty boot id")
	}
	return id, nil
}
