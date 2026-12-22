// SPDX-License-Identifier: GPL-3.0-only

package mods

import "syscall"

func changedAt(st *syscall.Stat_t) (sec, nsec int64) { return st.Ctim.Unix() }
