// SPDX-License-Identifier: GPL-3.0-only

package cli

import "golang.org/x/sys/unix"

// dropTyped forgets what has been typed in a terminal and nobody has read.
func dropTyped(fd int) error { return unix.IoctlSetInt(fd, unix.TCFLSH, unix.TCIFLUSH) }
