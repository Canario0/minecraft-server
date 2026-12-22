// SPDX-License-Identifier: GPL-3.0-only

package handoff

import (
	"math"

	"golang.org/x/sys/unix"
)

// closeOnExecFrom3 needs Linux 5.11.
func closeOnExecFrom3() error { return unix.CloseRange(3, math.MaxUint32, unix.CLOSE_RANGE_CLOEXEC) }
