// SPDX-License-Identifier: GPL-3.0-only

package state

import (
	"errors"
	"os"
	"strings"
)

// BootID identifies the current boot of the machine.
func BootID() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	id := strings.TrimSpace(string(data))
	if id == "" {
		return "", errors.New("empty boot id")
	}
	return id, nil
}
