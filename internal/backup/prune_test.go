// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"encoding/json"
	"errors"
	"slices"
	"sort"
	"testing"
)

func TestPruneCountsTemporariesTogether(t *testing.T) {
	s := newStore(t)
	a1 := put(t, s, at(1, Automatic, "AAAAA"), 5)
	r1 := put(t, s, at(2, BeforeRestore, "AAAAA"), 5)
	a2 := put(t, s, at(3, Automatic, "AAAAA"), 5)
	r2 := put(t, s, at(4, BeforeRestore, "AAAAA"), 5)
	m1 := put(t, s, at(5, Manual, "AAAAA"), 5)
	d := put(t, s, at(6, BeforeDelete, "AAAAA"), 5)
	removed, err := s.Prune(2)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{a1.ID, r1.ID}
	sort.Strings(want)
	if !slices.Equal(removed, want) {
		t.Fatalf("removed %v want %v", removed, want)
	}
	p, _ := s.Page(Query{})
	left := ids(p.Items)
	for _, i := range []Info{a2, r2, m1, d} {
		if !slices.Contains(left, i.ID) {
			t.Errorf("%s gone", i.ID)
		}
	}
}

func TestPruneNeverRemovesTheProtectedOne(t *testing.T) {
	s := newStore(t)
	old := put(t, s, at(1, Automatic, "AAAAA"), 5)
	put(t, s, at(2, BeforeRestore, "AAAAA"), 5)
	put(t, s, at(3, Automatic, "AAAAA"), 5)
	put(t, s, at(4, BeforeRestore, "AAAAA"), 5)
	removed, err := s.Prune(1, old.ID)
	if err != nil || len(removed) != 2 || slices.Contains(removed, old.ID) {
		t.Fatalf("removed %v %v", removed, err)
	}
	if _, err := s.Get(old.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPruneKeepsTheLastValid(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(1, Automatic, "AAAAA"), 5)
	if removed, err := s.Prune(0); err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", removed, err)
	}
	// A newer archive without ficha is not a valid backup.
	if err := writeFile(s.Path(at(5, Automatic, "BBBBB").ID), "x"); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.Prune(0); err != nil || len(removed) != 0 {
		t.Fatalf("with orphan: %v %v", removed, err)
	}
	if _, err := s.Get(a.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPruneIsBounded(t *testing.T) {
	s := newStore(t)
	for i := 0; i < 600; i++ {
		kind := Automatic
		if i%2 == 0 {
			kind = BeforeRestore
		}
		put(t, s, at(i, kind, "AAAAA"), 1)
	}
	most := 0
	s.Held = func(n int) { most = max(most, n) }
	removed, err := s.Prune(6, at(0, BeforeRestore, "AAAAA").ID)
	if err != nil || len(removed) != 600-6-1 { // the protected one is one of the oldest
		t.Fatalf("removed %d, %v", len(removed), err)
	}
	if most == 0 || most > 6+2 {
		t.Fatalf("held %d at once", most)
	}
}

func TestFreeableNeverTakesPermanentsOrTheLast(t *testing.T) {
	s := newStore(t)
	put(t, s, at(1, Manual, "AAAAA"), 100)
	put(t, s, at(2, BeforeDelete, "AAAAA"), 100)
	a1 := put(t, s, at(3, Automatic, "AAAAA"), 10)
	a2 := put(t, s, at(4, Automatic, "AAAAA"), 20)
	a3 := put(t, s, at(5, Automatic, "AAAAA"), 40) // newest of all
	got, n := s.Freeable(15)
	if !slices.Equal(got, []string{a1.ID, a2.ID}) || n != 30 {
		t.Fatalf("freeable %v %d", got, n)
	}
	got, n = s.Freeable(1 << 40)
	if !slices.Equal(got, []string{a1.ID, a2.ID}) || n != 30 || n >= 1<<40 {
		t.Fatalf("all it can: %v %d (not %s)", got, n, a3.ID)
	}
	got, n = s.Freeable(15, a1.ID)
	if !slices.Equal(got, []string{a2.ID}) || n != 20 {
		t.Fatalf("protected: %v %d", got, n)
	}
	if got, n := s.Freeable(0); len(got) != 0 || n != 0 {
		t.Fatalf("nothing needed: %v %d", got, n)
	}
}

func TestFreeableOverManyPages(t *testing.T) {
	s := newStore(t)
	for i := 0; i < 130; i++ {
		put(t, s, at(i, Automatic, "AAAAA"), 1)
	}
	got, n := s.Freeable(120)
	if len(got) != 120 || n != 120 || got[0] != at(0, Automatic, "AAAAA").ID || got[119] != at(119, Automatic, "AAAAA").ID {
		t.Fatalf("%d %d", len(got), n)
	}
}

func TestBeforeChangeIsTemporary(t *testing.T) {
	if !BeforeChange.Temporary() {
		t.Fatal("before-change is not temporary")
	}
	s := newStore(t)
	var c []Info
	for i := 1; i <= 4; i++ {
		c = append(c, put(t, s, at(i, BeforeChange, "AAAAA"), 5))
	}
	m := put(t, s, at(5, Manual, "AAAAA"), 5)
	if _, err := s.Prune(2); err != nil {
		t.Fatal(err)
	}
	p, _ := s.Page(Query{})
	left := ids(p.Items)
	want := []string{c[2].ID, c[3].ID, m.ID}
	sort.Strings(want)
	sort.Strings(left)
	if !slices.Equal(left, want) {
		t.Fatalf("left %v want %v", left, want)
	}
}

// One that the owner keeps has the kind that it had, but is never removed to make room.
func TestAKeptBackupIsNeverRemoved(t *testing.T) {
	s := newStore(t)
	kept := put(t, s, at(1, Automatic, "AAAAA"), 10)
	old := put(t, s, at(2, Automatic, "AAAAA"), 10)
	put(t, s, at(3, Automatic, "AAAAA"), 10)
	if _, err := s.Keep(kept.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := s.Freeable(1 << 40); !slices.Equal(got, []string{old.ID}) {
		t.Errorf("offered %v, want %s", got, old.ID)
	}
	if removed, err := s.Prune(0); err != nil || !slices.Equal(removed, []string{old.ID}) {
		t.Errorf("removed %v %v, want %s", removed, err, old.ID)
	}
	if p, err := s.Page(Query{}); err != nil || p.Totals.Permanent.Count != 1 || p.Totals.Temporary.Count != 1 {
		t.Errorf("%+v %v", p.Totals, err)
	}
}

// Nor is one of the owner's whose record does not say that it is permanent.
func TestAManualBackupIsPermanentByItsKind(t *testing.T) {
	s := newStore(t)
	manual := at(1, Manual, "AAAAA")
	data, err := json.Marshal(manual)
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(writeFile(s.ficha(manual.ID), string(data)), writeFile(s.Path(manual.ID), "x")); err != nil {
		t.Fatal(err)
	}
	put(t, s, at(2, Automatic, "AAAAA"), 1)
	if removed, err := s.Prune(0); err != nil || len(removed) != 0 {
		t.Errorf("removed %v %v", removed, err)
	}
}
