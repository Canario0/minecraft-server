package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, recovered, err := Open(path)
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

			s, recovered, err := Open(path)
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
	s, recovered, err := Open(path)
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
	if os.Getuid() == 0 {
		t.Skip("root reads any folder")
	}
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
	failed := func(min int) Event {
		return Event{At: at.Add(time.Duration(min) * time.Minute), User: "ana", Action: "setting_failed", Detail: "motd=x: disk full"}
	}
	var s State
	s.Repeat(failed(0))
	s.Repeat(failed(1))
	if len(s.History) != 1 || s.History[0].Count != 2 || !s.History[0].At.Equal(failed(1).At) {
		t.Fatalf("in a row: %+v", s.History)
	}
	s.Record(Event{At: at.Add(2 * time.Minute), User: "luis", Action: "restart"})
	s.Repeat(failed(3))
	if len(s.History) != 3 || s.History[0].Count != 0 || s.History[1].Action != "restart" || s.History[2].Count != 2 {
		t.Fatalf("with another in between: %+v", s.History)
	}
	s.Repeat(failed(4))
	if len(s.History) != 3 || s.History[0].Count != 2 || s.History[2].Count != 2 {
		t.Fatalf("in a row again: %+v", s.History)
	}
}
