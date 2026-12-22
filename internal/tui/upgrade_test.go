// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/state"
)

func fullPlan(version string, down bool) api.ChangePlan {
	return api.ChangePlan{Kind: "upgrade", From: "26.3", To: version, Down: down, Loader: "fabric", LoaderFrom: "0.16.0", LoaderTo: "0.17.0",
		Mods:      []state.ModUpdate{{File: "lithium.jar", Name: "Lithium", From: "0.14.0", To: "0.15.0"}},
		Off:       []state.Jar{{File: "iris.jar", Name: "Iris", Why: "no_version"}},
		Unchecked: []state.Jar{{File: "mine.jar", Why: "not_on_modrinth"}},
		JavaMajor: 25, JavaFound: false, JavaHint: "apt install openjdk-25-jre-headless", Confirm: version}
}

func TestChangeVersionDialog(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().upgrade = func(version string, _ bool) api.ChangePlan { return fullPlan(version, false) }
	r := inUpdates(t, s, "en", 100, 40)
	r.keys("right", "enter")
	r.opened("Change version", "The server has 26.3.")
	if r.says("26.4-rc-1") {
		t.Fatalf("a test version without asking\n%s", r.text())
	}
	r.press("Include test versions")
	r.shows("26.4-rc-1")
	r.press("26.2")
	r.opened("game 26.3 → 26.2", "Lithium", "Iris", "mine.jar", "Needs Java 25 or newer, which is not", "openjdk-25-jre-headless", "Type 26.2 to continue:")
	if !r.goesToCancel() {
		t.Fatalf("the focus is not on the field: %q", r.bar())
	}
	r.keys("tab", "right")
	r.pass(time.Second)
	r.keys("enter")
	r.shows("Type 26.2 first")
	if n := len(s.seenUpdates().upgrades); n != 0 {
		t.Fatalf("changed with nothing typed: %d", n)
	}
}

func TestDowngradeWarnsStrongly(t *testing.T) {
	t.Parallel()
	s := newService()
	s.updates().upgrade = func(version string, _ bool) api.ChangePlan { return fullPlan(version, true) }
	r := inUpdates(t, s, "en", 100, 40)
	r.keys("right", "enter")
	r.press("26.2")
	r.opened("Minecraft may not start, or may break the world")
	// The mark is a character, so the warning stays without colour.
	if !strings.Contains(r.text(), "! Going from 26.3 to 26.2") {
		t.Fatalf("no mark before the warning\n%s", r.text())
	}
}

func TestChangeVersionRuns(t *testing.T) {
	t.Parallel()
	s := newService()
	r := inUpdates(t, s, "en", 100, 40)
	r.keys("right", "enter")
	r.press("26.2")
	r.opened("Type 26.2 to continue:")
	r.types("26.2")
	r.keys("tab", "right")
	r.pass(time.Second)
	r.keys("enter")
	r.until("the request", func() bool { return len(s.seenUpdates().upgrades) == 1 })
	if got := s.seenUpdates().upgrades[0]; got.Version != "26.2" || got.Confirm != got.Version {
		t.Errorf("asked for %+v", got)
	}
}
