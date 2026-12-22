// SPDX-License-Identifier: GPL-3.0-only

package paths

import "testing"

func TestDefaults(t *testing.T) {
	for _, k := range []string{"MCSCTL_SERVER_DIR", "MCSCTL_CONFIG", "MCSCTL_STATE_DIR", "MCSCTL_SOCKET"} {
		t.Setenv(k, "")
	}
	want := Paths{
		ServerDir: "/var/lib/mcsctl/minecraft",
		Config:    "/etc/mcsctl/config.toml",
		StateDir:  "/var/lib/mcsctl",
		Socket:    "/run/minecraft/mcsctl.sock",
	}
	if got := FromEnv(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestOverrides(t *testing.T) {
	t.Setenv("MCSCTL_SERVER_DIR", "/srv/mc")
	t.Setenv("MCSCTL_CONFIG", "/tmp/c.toml")
	t.Setenv("MCSCTL_STATE_DIR", "/tmp/state")
	t.Setenv("MCSCTL_SOCKET", "/tmp/s.sock")
	want := Paths{ServerDir: "/srv/mc", Config: "/tmp/c.toml", StateDir: "/tmp/state", Socket: "/tmp/s.sock"}
	if got := FromEnv(); got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}
