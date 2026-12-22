// SPDX-License-Identifier: GPL-3.0-only

package api

import "golang.org/x/sys/unix"

func socketPeer(fd int) (uint32, error) {
	cred, err := unix.GetsockoptXucred(fd, unix.SOL_LOCAL, unix.LOCAL_PEERCRED)
	if err != nil {
		return 0, err
	}
	return cred.Uid, nil
}
