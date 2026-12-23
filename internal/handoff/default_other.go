// SPDX-License-Identifier: GPL-3.0-only

//go:build !linux

package handoff

import "syscall"

func defaultActions(...syscall.Signal) (undo func()) { return func() {} }
