// SPDX-License-Identifier: GPL-3.0-only

// Package paths resolves where mcsctl keeps its files.
package paths

import "os"

type Paths struct{ ServerDir, Config, StateDir, Socket string }

// FromEnv returns the default locations, each overridable by an environment
// variable (used by tests and non-standard installs).
func FromEnv() Paths {
	return Paths{
		ServerDir: env("MCSCTL_SERVER_DIR", "/var/lib/mcsctl/minecraft"),
		Config:    env("MCSCTL_CONFIG", "/etc/mcsctl/config.toml"),
		StateDir:  env("MCSCTL_STATE_DIR", "/var/lib/mcsctl"),
		Socket:    env("MCSCTL_SOCKET", "/run/minecraft/mcsctl.sock"),
	}
}

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}
