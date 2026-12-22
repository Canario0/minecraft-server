// SPDX-License-Identifier: GPL-3.0-only

//go:build !linux

package daemon

// javaUpdated is never known here: there is no /proc to see it in.
func (d *daemon) javaUpdated(int) bool { return false }
