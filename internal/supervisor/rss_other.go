// SPDX-License-Identifier: GPL-3.0-only

//go:build !linux

package supervisor

// rss is only known on Linux, where servers run.
func rss(int) uint64 { return 0 }
