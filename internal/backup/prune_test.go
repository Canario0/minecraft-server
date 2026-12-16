package backup

import (
	"slices"
	"sort"
	"testing"
)

func TestPruneNeverDeletes(t *testing.T) {
	s := newStore(t)
	a := []Info{put(t, s, at(1, Automatic, "AAAAA"), 5), put(t, s, at(2, Automatic, "AAAAA"), 5), put(t, s, at(3, Automatic, "AAAAA"), 5)}
	r := []Info{put(t, s, at(4, BeforeRestore, "AAAAA"), 5), put(t, s, at(5, BeforeRestore, "AAAAA"), 5), put(t, s, at(6, BeforeRestore, "AAAAA"), 5)}
	m1 := put(t, s, at(7, Manual, "AAAAA"), 5)
	m2 := put(t, s, at(8, Manual, "AAAAA"), 5)
	d := put(t, s, at(9, BeforeDelete, "AAAAA"), 5)
	protected := a[0].ID // the oldest automatic
	removed, err := s.Prune(1, 1, protected)
	if err != nil {
		t.Fatal(err)
	}
	// Kept: newest automatic, newest before-restore, permanents, the protected one.
	want := []string{a[1].ID, r[0].ID, r[1].ID}
	sort.Strings(want)
	if !slices.Equal(removed, want) {
		t.Fatalf("removed %v want %v", removed, want)
	}
	p, _ := s.Page(Query{})
	left := ids(p.Items)
	for _, i := range []Info{a[0], a[2], r[2], m1, m2, d} {
		if !slices.Contains(left, i.ID) {
			t.Errorf("%s gone", i.ID)
		}
	}
	if len(left) != 6 {
		t.Fatalf("left %v", left)
	}
}

func TestPruneKeepsTheNewestEvenOfAFullGroup(t *testing.T) {
	s := newStore(t)
	r1 := put(t, s, at(1, BeforeRestore, "AAAAA"), 5)
	a1 := put(t, s, at(2, Automatic, "AAAAA"), 5)
	r2 := put(t, s, at(3, BeforeRestore, "AAAAA"), 5) // newest of all, in a full group
	removed, err := s.Prune(1, 0)
	if err != nil {
		t.Fatal(err)
	}
	_ = r1
	if !slices.Equal(removed, []string{r1.ID}) {
		t.Fatalf("removed %v", removed)
	}
	if _, err := s.Get(r2.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Get(a1.ID); err != nil {
		t.Fatal(err)
	}
}

func TestPruneKeepsTheLastValid(t *testing.T) {
	s := newStore(t)
	a := put(t, s, at(1, Automatic, "AAAAA"), 5)
	if removed, err := s.Prune(0, 0); err != nil || len(removed) != 0 {
		t.Fatalf("%v %v", removed, err)
	}
	// A newer archive without ficha is not a valid backup.
	if err := writeFile(s.Path(at(5, Automatic, "BBBBB").ID), "x"); err != nil {
		t.Fatal(err)
	}
	if removed, err := s.Prune(0, 0); err != nil || len(removed) != 0 {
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
	removed, err := s.Prune(3, 3, at(0, BeforeRestore, "AAAAA").ID)
	if err != nil || len(removed) != 600-3-3-1 { // the protected one is one of the oldest
		t.Fatalf("removed %d, %v", len(removed), err)
	}
	if most == 0 || most > 3+3+2 {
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
