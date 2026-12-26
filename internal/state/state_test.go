// SPDX-License-Identifier: GPL-3.0-only

package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, recovered, err := OpenWith(path, fsutil.WriteAtomic)
	if err != nil || recovered {
		t.Fatalf("Open: recovered=%v err=%v", recovered, err)
	}
	return s
}

func TestUpdateSurvivesReopen(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := open(t, path)
	if got := s.Get(); !reflect.DeepEqual(got, State{}) {
		t.Fatalf("new state is not empty: %+v", got)
	}
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	want := State{
		StoppedOnPurpose: true,
		BootID:           "boot",
		Crashes:          []time.Time{at},
		GaveUp:           true,
		PendingAdmin:     "Ana",
		History:          []Event{{At: at, User: "ana", Action: "stop", Detail: "d"}},
		Launched:         &Launched{Memory: "6G", Properties: map[string]string{"max-players": "20"}},
		BackupsMarked:    []string{"/mnt/backups"},
	}
	if err := s.Update(func(st *State) { *st = want }); err != nil {
		t.Fatal(err)
	}
	if got := open(t, path).Get(); !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestStateSurvivesCorruption(t *testing.T) {
	for name, content := range map[string]string{
		"half written": `{"stopped_on_purpose": true, "boot_`,
		"empty file":   "",
		"null":         "null\n",
		"wrong type":   `{"stopped_on_purpose": true, "history": 5}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			os.WriteFile(path, []byte(content), 0o644)
			os.WriteFile(path+".bad", []byte("older evidence"), 0o644)

			s, recovered, err := OpenWith(path, fsutil.WriteAtomic)
			if err != nil || !recovered {
				t.Fatalf("recovered=%v err=%v", recovered, err)
			}
			if got := s.Get(); !reflect.DeepEqual(got, State{}) {
				t.Fatalf("state not empty: %+v", got)
			}
			if bad, err := os.ReadFile(path + ".bad"); err != nil || string(bad) != content {
				t.Fatalf("state.json.bad = %q, %v", bad, err)
			}
			if err := s.Update(func(st *State) { st.BootID = "x" }); err != nil {
				t.Fatal(err)
			}
			if got := open(t, path).Get().BootID; got != "x" {
				t.Fatalf("BootID %q after recovery", got)
			}
		})
	}
}

func TestUnreadableIsNotCorrupt(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if os.Geteuid() == 0 {
		// Permissions do not stop root; a directory cannot be read either way.
		os.Mkdir(path, 0o755)
	} else {
		os.WriteFile(path, []byte(`{}`), 0)
	}
	s, recovered, err := OpenWith(path, fsutil.WriteAtomic)
	if err == nil || recovered || s != nil {
		t.Fatalf("s=%v recovered=%v err=%v", s, recovered, err)
	}
	if _, err := os.Lstat(path); err != nil {
		t.Fatalf("the file was moved away: %v", err)
	}
	if _, err := os.Lstat(path + ".bad"); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("state.json.bad exists: %v", err)
	}
}

// Minecraft can write in that folder: the service ends with an error and does not wait.
func TestStateThatIsAPipe(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { _, _, err := OpenWith(path, fsutil.WriteAtomic); done <- err }()
	select {
	case err := <-done:
		if !errors.Is(err, fsutil.ErrNotRegular) {
			t.Error(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("it waits")
	}
}

func TestHistoryIsBounded(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := open(t, path)
	for i := range 60 {
		if err := s.Update(func(st *State) { st.Record(Event{Action: fmt.Sprint(i)}) }); err != nil {
			t.Fatal(err)
		}
	}
	for _, h := range [][]Event{s.Get().History, open(t, path).Get().History} {
		if len(h) != 50 || h[0].Action != "59" || h[49].Action != "10" {
			t.Fatalf("len %d, history %v", len(h), h)
		}
	}
}

func TestFailedUpdateKeepsState(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "d")
	os.Mkdir(dir, 0o755)
	s := open(t, filepath.Join(dir, "state.json"))
	if err := s.Update(func(st *State) { st.Record(Event{Action: "first"}) }); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	err := s.Update(func(st *State) {
		st.StoppedOnPurpose = true
		st.History[0].Action = "changed"
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if got := s.Get(); got.StoppedOnPurpose || got.History[0].Action != "first" {
		t.Fatalf("memory changed although the write failed: %+v", got)
	}
}

func TestStatesShareNoSlices(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "state.json"))
	var leaked *State
	s.Update(func(st *State) {
		st.Crashes = []time.Time{time.Unix(1, 0)}
		st.Record(Event{Action: "a"})
		leaked = st
	})
	leaked.History[0].Action = "x"
	leaked.Crashes[0] = time.Unix(2, 0)
	got := s.Get()
	got.History[0].Action = "y"
	got.Crashes[0] = time.Unix(3, 0)
	if now := s.Get(); now.History[0].Action != "a" || !now.Crashes[0].Equal(time.Unix(1, 0)) {
		t.Fatalf("store modified from outside: %+v", now)
	}
}

func TestConcurrentUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := open(t, path)
	var wg sync.WaitGroup
	for range 20 {
		wg.Go(func() {
			if err := s.Update(func(st *State) { st.Crashes = append(st.Crashes, time.Unix(1, 0)) }); err != nil {
				t.Error(err)
			}
			s.Get()
		})
	}
	wg.Wait()
	data, _ := os.ReadFile(path)
	var onDisk State
	if err := json.Unmarshal(data, &onDisk); err != nil {
		t.Fatal(err)
	}
	if len(onDisk.Crashes) != 20 || len(s.Get().Crashes) != 20 {
		t.Fatalf("lost updates: disk %d, memory %d", len(onDisk.Crashes), len(s.Get().Crashes))
	}
}

func TestBootID(t *testing.T) {
	a, err := BootID()
	if err != nil || a == "" {
		t.Fatalf("%q, %v", a, err)
	}
	if b, _ := BootID(); a != b {
		t.Fatalf("not stable: %q, %q", a, b)
	}
}

// The new state may be on disk already when the write fails: then what is in memory is
// that one too, as it is what the next start reads.
func TestUpdateThatFailsAfterItIsOnDisk(t *testing.T) {
	testutil.NotAsRoot(t)
	dir := filepath.Join(t.TempDir(), "d")
	os.Mkdir(dir, 0o755)
	path := filepath.Join(dir, "state.json")
	s := open(t, path)
	if err := os.Chmod(dir, 0o300); err != nil { // it can be written to, and not read
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	if err := s.Update(func(st *State) { st.StoppedOnPurpose = true }); err == nil {
		t.Fatal("expected an error")
	}
	os.Chmod(dir, 0o755)
	if !s.Get().StoppedOnPurpose || !open(t, path).Get().StoppedOnPurpose {
		t.Fatalf("memory %+v, disk %+v", s.Get(), open(t, path).Get())
	}
}

// What Get returns is a copy, also what the running Java was launched with.
func TestLaunchedIsACopy(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "state.json"))
	l := &Launched{Memory: "6G", Properties: map[string]string{"motd": "hi"}}
	if err := s.Update(func(st *State) { st.Launched = l }); err != nil {
		t.Fatal(err)
	}
	l.Properties["motd"] = "changed"
	got := s.Get()
	got.Launched.Properties["motd"], got.Launched.Memory = "mine", "1G"
	if again := s.Get().Launched; again.Memory != "6G" || again.Properties["motd"] != "hi" {
		t.Errorf("%+v", again)
	}
}

// The same event is said once with its count only while nothing else happens in
// between: otherwise the history would move an old failure above what came after it.
func TestRepeatOnlyInARow(t *testing.T) {
	at := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	failed := func(min int, detail string) Event {
		return Event{At: at.Add(time.Duration(min) * time.Minute), User: "ana", Action: "setting_failed", Detail: detail}
	}
	event := func(min int, action string) Event {
		return Event{At: at.Add(time.Duration(min) * time.Minute), User: "luis", Action: action}
	}
	// What the daemon passes over: the starts and stops, and the failures of other keys.
	over := func(key string) func(Event) bool {
		return func(e Event) bool {
			switch e.Action {
			case "start", "stop", "restart", "kill":
				return true
			case "setting_failed":
				return !strings.HasPrefix(e.Detail, key+"=")
			}
			return false
		}
	}
	const motd, players = "motd=x: disk full", "max-players=9: disk full"
	var s State
	s.Repeat(failed(0, motd), over("motd"))
	s.Repeat(failed(1, motd), over("motd"))
	if len(s.History) != 1 || s.History[0].Count != 2 || !s.History[0].At.Equal(failed(1, motd).At) {
		t.Fatalf("in a row: %+v", s.History)
	}
	for i, action := range []string{"restart", "stop", "start", "kill"} {
		s.Record(event(2+i, action))
		s.Repeat(failed(2+i, motd), over("motd"))
		if s.History[0].Detail != motd || s.History[0].Count != 3+i || len(s.History) != 2+i {
			t.Fatalf("with a %s in between: %+v", action, s.History)
		}
	}
	// Two keys that fail at each launch are two events that count up.
	s = State{}
	for i := range 3 {
		s.Record(event(10*i, "start"))
		s.Repeat(failed(10*i+1, motd), over("motd"))
		s.Repeat(failed(10*i+1, players), over("max-players"))
	}
	if len(s.History) != 5 || s.History[0].Detail != players || s.History[0].Count != 3 ||
		s.History[1].Detail != motd || s.History[1].Count != 3 || s.History[2].Action != "start" {
		t.Fatalf("two keys: %+v", s.History)
	}
	// A change of the setting in between ends it, and so does the same key failing
	// with something else.
	s.Record(Event{At: at.Add(time.Hour), User: "ana", Action: "setting", Detail: "motd=x"})
	s.Repeat(failed(61, motd), over("motd"))
	if len(s.History) != 7 || s.History[0].Count != 0 {
		t.Fatalf("with a change in between: %+v", s.History)
	}
	s.Repeat(failed(62, "motd=x: read-only"), over("motd"))
	s.Repeat(failed(63, motd), over("motd"))
	if len(s.History) != 9 || s.History[0].Count != 0 {
		t.Fatalf("with another failure of the same key in between: %+v", s.History)
	}
}

// What Get returns can be changed without changing the state.
func TestBackupsMarkedIsACopy(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "state.json"))
	if err := s.Update(func(st *State) { st.BackupsMarked = []string{"/a"} }); err != nil {
		t.Fatal(err)
	}
	s.Get().BackupsMarked[0] = "/b"
	if got := s.Get().BackupsMarked; got[0] != "/a" {
		t.Errorf("%q", got)
	}
}

func TestAutomaticFailedIsACopyAndLasts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := open(t, path)
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	err := s.Update(func(st *State) {
		st.LastAutomatic = at.Add(-time.Hour)
		st.AutomaticFailed = &Failure{At: at, Reason: []i18n.Message{{Key: "backup.no_space", Args: []string{"/b"}}}}
	})
	if err != nil {
		t.Fatal(err)
	}
	s.Get().AutomaticFailed.Reason[0].Args[0] = "/x"
	got := open(t, path).Get()
	if !got.LastAutomatic.Equal(at.Add(-time.Hour)) || !got.AutomaticFailed.At.Equal(at) || got.AutomaticFailed.Reason[0].Args[0] != "/b" || s.Get().AutomaticFailed.Reason[0].Args[0] != "/b" {
		t.Errorf("%+v", got)
	}
}

func TestRestoreIsACopyAndLasts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := open(t, path)
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	want := Restore{Backup: "b", Before: "p", Phase: "swapping", Names: []string{"world"}, Aside: []string{"old"}, User: "ana", At: at}
	if err := s.Update(func(st *State) { r := want; st.Restore = &r }); err != nil {
		t.Fatal(err)
	}
	got := s.Get().Restore
	got.Names[0], got.Aside[0], got.Phase = "x", "y", "z"
	if again := open(t, path).Get().Restore; again == nil || !reflect.DeepEqual(*again, want) || !reflect.DeepEqual(*s.Get().Restore, want) {
		t.Errorf("%+v, %+v", again, s.Get().Restore)
	}
}

func TestDeletionIsACopyAndLasts(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := open(t, path)
	want := Deletion{Backup: "b", Aside: "/s.deleting-1", Logs: "/s.logs-1", User: "ana", At: time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)}
	if err := s.Update(func(st *State) { d := want; st.Deletion = &d }); err != nil {
		t.Fatal(err)
	}
	s.Get().Deletion.Aside = "x"
	if again := open(t, path).Get().Deletion; again == nil || *again != want || *s.Get().Deletion != want {
		t.Errorf("%+v, %+v", again, s.Get().Deletion)
	}
}

func TestHoldReleaseTwice(t *testing.T) {
	s := open(t, filepath.Join(t.TempDir(), "state.json"))
	release := s.Hold()
	release()
	release()
	release = s.Hold() // still usable
	release()
}

func TestChangeJSONIsSnakeCase(t *testing.T) {
	at := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	st := State{
		Updates: Updates{
			Checked: at,
			Found: &Found{
				Game:      "1.21.11",
				Mods:      []ModUpdate{{File: "a.jar", Project: "p", Name: "A", From: "1", To: "2", Dependency: true, Reenable: true, Disabled: true}},
				Loader:    &Step{From: "0.16", To: "0.17"},
				Hotfix:    &Hotfix{Version: "1.21.11", Missing: []Jar{{File: "b.jar", Name: "B", Why: "no_version", Needs: "N"}}, Unchecked: []Jar{{File: "c.jar"}}},
				Unchecked: []Jar{{File: "d.jar"}},
				Cut:       true,
			},
			CheckFailed: &Failure{At: at},
			Held:        &Failure{At: at},
			Failed:      []string{"x"},
			ByChange:    []string{"e.jar"},
			Known:       map[string]KnownMod{"f0": {Project: "p", Name: "A", Number: "1", Needs: []string{"q"}, Games: []string{"26.3"}}},
		},
		Change: &Change{
			ID: "1", Kind: "upgrade", User: "ana", At: at, From: "1.21.10", To: "1.21.11",
			Backup: "b", Phase: "starting", Combination: "c", Log: LogMark{Inode: 7, MTime: 9},
			Auto: true, Reason: []i18n.Message{{Key: "k"}}, ByChange: []string{"f.jar"},
			Moves:   []Move{{From: "mods/a.jar", To: "old/a.jar", SHA512: "f0", Mark: LogMark{Inode: 7, MTime: 9}}},
			Applied: []ModChange{{Action: "remove", Project: "p", File: "a.jar", SHA512: "f0", Name: "A"}}, Ran: true,
		},
		ModsFailed: &ModsFailure{Failure: Failure{At: at, Reason: []i18n.Message{{Key: "k"}}}, Down: true},
	}
	data, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	var keys func(v any)
	seen := map[string]bool{}
	keys = func(v any) {
		switch v := v.(type) {
		case map[string]any:
			for k, x := range v {
				seen[k] = true
				keys(x)
			}
		case []any:
			for _, x := range v {
				keys(x)
			}
		}
	}
	var tree any
	if err := json.Unmarshal(data, &tree); err != nil {
		t.Fatal(err)
	}
	keys(tree)
	for _, k := range []string{"updates", "checked", "found", "check_failed", "waits", "failed", "by_change", "game", "mods", "loader", "hotfix", "unchecked",
		"file", "project", "name", "from", "to", "dependency", "reenable", "disabled", "version", "missing", "why", "needs", "cut",
		"change", "id", "kind", "user", "at", "backup", "phase", "combination", "log", "inode", "mtime", "auto", "reason",
		"known", "number", "games", "action", "sha512",
		"moves", "mark", "applied", "ran", "mods_failed", "down"} {
		if !seen[k] {
			t.Errorf("no key %q in %s", k, data)
		}
	}
	for k := range seen {
		if strings.ToLower(k) != k {
			t.Errorf("key %q is not snake_case", k)
		}
	}
}

func TestCloneCopiesUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state.json")
	s := open(t, path)
	fill := func(st *State) {
		st.Updates = Updates{
			Found:    &Found{Game: "g", Mods: []ModUpdate{{Name: "A"}}, Loader: &Step{From: "1", To: "2"}, Hotfix: &Hotfix{Missing: []Jar{{File: "m"}}, Unchecked: []Jar{{File: "u"}}}, Unchecked: []Jar{{File: "j"}}},
			Held:     &Failure{Reason: []i18n.Message{{Key: "k", Args: []string{"h"}}}},
			Failed:   []string{"f"},
			ByChange: []string{"b"},
			Known:    map[string]KnownMod{"f0": {Name: "A", Needs: []string{"q"}, Games: []string{"26.3"}}},
		}
		st.Change = &Change{ID: "1", Phase: "starting", Reason: []i18n.Message{{Key: "k", Args: []string{"a"}}},
			Moves: []Move{{From: "a.jar"}}, Applied: []ModChange{{File: "a.jar"}}}
		st.ModsFailed = &ModsFailure{Failure: Failure{Reason: []i18n.Message{{Key: "k", Args: []string{"a"}}}}, Down: true}
	}
	if err := s.Update(fill); err != nil {
		t.Fatal(err)
	}
	var want State
	fill(&want)
	got := s.Get()
	got.Updates.Found.Mods[0].Name = "x"
	got.Updates.Found.Loader.To = "x"
	got.Updates.Found.Hotfix.Missing[0].File = "x"
	got.Updates.Found.Hotfix.Unchecked[0].File = "x"
	got.Updates.Found.Unchecked[0].File = "x"
	got.Updates.Held.Reason[0].Args[0] = "x"
	got.Updates.Failed[0] = "x"
	got.Updates.ByChange[0] = "x"
	got.Updates.Known["f0"].Needs[0] = "x"
	got.Updates.Known["f0"].Games[0] = "x"
	got.Updates.Known["f1"] = KnownMod{}
	got.Change.Reason[0].Args[0] = "x"
	got.Change.Phase = "x"
	got.Change.Moves[0].From = "x"
	got.Change.Applied[0].File = "x"
	got.ModsFailed.Reason[0].Args[0] = "x"
	now := s.Get()
	if !reflect.DeepEqual(now.ModsFailed, want.ModsFailed) {
		t.Errorf("%+v", now.ModsFailed)
	}
	if !reflect.DeepEqual(now.Updates, want.Updates) || !reflect.DeepEqual(*now.Change, *want.Change) {
		t.Errorf("%+v, %+v", now.Updates, now.Change)
	}
	if again := open(t, path).Get(); !reflect.DeepEqual(again.Updates, want.Updates) || !reflect.DeepEqual(*again.Change, *want.Change) {
		t.Errorf("reopened: %+v, %+v", again.Updates, again.Change)
	}
}

func TestNoteFailed(t *testing.T) {
	var u Updates
	for i := range 25 {
		u.NoteFailed(fmt.Sprint(i))
	}
	if len(u.Failed) != MaxFailed || u.Failed[0] != "24" || u.Failed[MaxFailed-1] != "5" {
		t.Fatalf("%v", u.Failed)
	}
	u.NoteFailed("10")
	if len(u.Failed) != MaxFailed || u.Failed[0] != "10" || u.Failed[1] != "24" || slices.Index(u.Failed[1:], "10") >= 0 {
		t.Errorf("%v", u.Failed)
	}
}

func TestOldStateLoads(t *testing.T) {
	old := `{
  "stopped_on_purpose": true,
  "boot_id": "b",
  "crashes": null,
  "gave_up": false,
  "history": [{"at": "2026-12-16T12:00:00Z", "user": "ana", "action": "start", "detail": ""}],
  "launched": {"memory": "2G", "properties": {"pvp": "true"}},
  "last_automatic": "2026-12-16T11:00:00Z",
  "deletion": null,
  "pending": [{"action": "remove", "file": "a.jar", "user": "ana", "at": "2026-12-16T12:00:00Z"}],
  "updates": {"known": {"f0": {"project": "p", "name": "A", "number": "1"}}},
  "change": {"id": "1", "kind": "mods", "phase": "confirmed", "moved": [{"file": "a.jar", "to_file": "b.jar"}]}
}
`
	if err := Validate([]byte(old)); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := os.WriteFile(path, []byte(old), 0o644); err != nil {
		t.Fatal(err)
	}
	got := open(t, path).Get()
	if !got.StoppedOnPurpose || got.Launched.Memory != "2G" || got.Change == nil || got.Change.ID != "1" ||
		!reflect.DeepEqual(got.Updates, Updates{Known: map[string]KnownMod{"f0": {Project: "p", Name: "A", Number: "1"}}}) {
		t.Errorf("%+v", got)
	}
}

// What the log asks for is quoted as it is, never put next to a name as if it were ours.
func TestBlamedQuotesTheVersionsThatTheLogAsksFor(t *testing.T) {
	t.Parallel()
	es, en := i18n.New("es"), i18n.New("en")
	for _, tt := range []struct {
		b      Blamed
		es, en string
	}{
		{Blamed{Name: "Roto", Reason: "missing", Other: "Fabric API", Versions: "version 0.5 or later"},
			`Roto necesita Fabric API; el log pide: "version 0.5 or later"`, `Roto needs Fabric API; the log asks for: "version 0.5 or later"`},
		{Blamed{Name: "Roto", Reason: "version", Other: "Fabric Loader", Versions: "version 99 or later"},
			`Roto necesita otra versión de Fabric Loader; el log pide: "version 99 or later"`,
			`Roto needs another version of Fabric Loader; the log asks for: "version 99 or later"`},
		{Blamed{Name: "Roto", Reason: "version", Other: "Fabric Loader"}, "Roto necesita Fabric Loader", "Roto needs Fabric Loader"},
		{Blamed{Name: "Roto", Reason: "missing", Other: "Fabric Loader"}, "Roto necesita Fabric Loader", "Roto needs Fabric Loader"},
		{Blamed{Name: "Roto", Reason: "java", Other: "version 99 or later"},
			`Roto necesita otra Java; el log pide: "version 99 or later"`, `Roto needs another Java; the log asks for: "version 99 or later"`},
	} {
		if got := es.M(tt.b.Message()); got != tt.es {
			t.Errorf("es %q", got)
		}
		if got := en.M(tt.b.Message()); got != tt.en {
			t.Errorf("en %q", got)
		}
	}
}
