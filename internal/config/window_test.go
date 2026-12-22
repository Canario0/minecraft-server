// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"testing"
	"time"
	_ "time/tzdata" // the zone does not depend on the machine
)

func TestInWindow(t *testing.T) {
	madrid, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}
	at := func(s string) time.Time {
		tm, err := time.ParseInLocation("2006-01-02 15:04", s, madrid)
		if err != nil {
			t.Fatal(err)
		}
		return tm
	}
	for _, tt := range []struct {
		window string
		t      time.Time
		want   bool
	}{
		{"04:00-06:00", at("2026-12-17 03:59"), false},
		{"04:00-06:00", at("2026-12-17 04:00"), true},
		{"04:00-06:00", at("2026-12-17 05:59"), true},
		{"04:00-06:00", at("2026-12-17 06:00"), false},
		{"22:00-02:00", at("2026-12-17 23:30"), true},
		{"22:00-02:00", at("2026-12-17 01:00"), true},
		{"22:00-02:00", at("2026-12-17 12:00"), false},
		{"22:00-02:00", at("2026-12-17 21:59"), false},
		{"22:00-02:00", at("2026-12-17 22:00"), true},
		{"22:00-02:00", at("2026-12-17 01:59"), true},
		{"22:00-02:00", at("2026-12-17 02:00"), false},
		{"04:00-04:00", at("2026-12-17 13:13"), true},
		{"night", at("2026-12-17 04:30"), false},
		{"", at("2026-12-17 04:30"), false},
		{"25:00-26:00", at("2026-12-17 04:30"), false},
		{"02:00-03:00", at("2026-10-25 01:59"), false},
	} {
		if got := inWindow(tt.window, tt.t, madrid); got != tt.want {
			t.Errorf("%q at %s: %v", tt.window, tt.t, got)
		}
	}
}

// The clocks go back on 2026-10-25 at 03:00, so 02:30 happens twice.
func TestDoubleHourBothTimes(t *testing.T) {
	madrid, err := time.LoadLocation("Europe/Madrid")
	if err != nil {
		t.Fatal(err)
	}
	first := time.Date(2026, 10, 25, 0, 30, 0, 0, time.UTC) // 02:30 CEST
	for _, tm := range []time.Time{first, first.Add(time.Hour)} {
		if h, m := tm.In(madrid).Hour(), tm.In(madrid).Minute(); h != 2 || m != 30 {
			t.Fatalf("%s is %02d:%02d", tm, h, m)
		}
		if !inWindow("02:00-03:00", tm, madrid) {
			t.Errorf("%s not in the window", tm)
		}
	}
}
