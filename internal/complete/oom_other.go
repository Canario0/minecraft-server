// SPDX-License-Identifier: GPL-3.0-only

//go:build !linux

package complete

// firstToKill does nothing: only Linux chooses what to end when memory runs out.
func firstToKill(int) {}
