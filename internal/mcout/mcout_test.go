// SPDX-License-Identifier: GPL-3.0-only

package mcout

import "testing"

func TestParse(t *testing.T) {
	for _, tt := range []struct {
		name, line string
		want       Line
		server     bool
	}{
		{"26.3 vanilla", `[12:00:01] [Server thread/INFO]: Done (3.210s)! For help, type "help"`,
			Line{"12:00:01", "Server thread", "INFO", `Done (3.210s)! For help, type "help"`}, true},
		{"26.3 system chat", "[12:00:02] [Server thread/INFO]: System chat: Saved the game",
			Line{"12:00:02", "Server thread", "INFO", "Saved the game"}, true},
		{"Paper console", "[12:00:01 INFO]: Done (3.2s)! For help",
			Line{"12:00:01", "", "INFO", "Done (3.2s)! For help"}, true},
		{"Paper log", "[12:00:01] [Server thread/WARN]: x",
			Line{"12:00:01", "Server thread", "WARN", "x"}, true},
		{"another thread", "[12:00:01] [Worker-Main-1/WARN]: x",
			Line{"12:00:01", "Worker-Main-1", "WARN", "x"}, false},
		{"new level", "[12:00:01] [Server thread/NOTICE]: x",
			Line{"12:00:01", "Server thread", "NOTICE", "x"}, true},
		{"empty text", "[12:00:01] [main/INFO]: ",
			Line{"12:00:01", "main", "INFO", ""}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := Parse(tt.line)
			if !ok || got != tt.want {
				t.Fatalf("got %+v %v, want %+v", got, ok, tt.want)
			}
			if got.Server() != tt.server {
				t.Errorf("Server() = %v", got.Server())
			}
		})
	}
	for _, line := range []string{
		"",
		"hello",
		"[12:00] [x/INFO]: y",
		"[12:00:01] [/INFO]: y",
		"[12:00:01] [x/info]: y",
		"[12:00:01] [x/INFO] y",
		"[12:00:01 INFO] y",
		"x [12:00:01] [Server thread/INFO]: y",
		"\tat net.minecraft.Main.main(Main.java:1)",
	} {
		if got, ok := Parse(line); ok {
			t.Errorf("%q: got %+v", line, got)
		}
	}
}
