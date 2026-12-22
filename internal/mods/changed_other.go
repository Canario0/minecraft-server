// SPDX-License-Identifier: GPL-3.0-only

//go:build !linux

package mods

import "syscall"

func changedAt(st *syscall.Stat_t) (sec, nsec int64) { return st.Ctimespec.Unix() }
