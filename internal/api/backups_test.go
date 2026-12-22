// SPDX-License-Identifier: GPL-3.0-only

package api

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
)

func (b *fakeBackend) Backup(ctx context.Context, user string, r BackupRequest, on func(Progress)) error {
	b.called("backup %s %v %v%s by %s", r.ID, r.Temp, r.Now, r.Name, user)
	return b.backup(ctx, r, on)
}

func (b *fakeBackend) Backups(q backup.Query) (BackupList, error) {
	b.called("backups %s %s %d", q.Before, q.After, q.Limit)
	return b.list, nil
}

func (b *fakeBackend) BackupInfo(id string) (backup.Info, error) {
	b.called("info %s", id)
	return backup.Info{ID: id, Size: 7}, nil
}

func (b *fakeBackend) KeepBackup(user, id string) (backup.Info, error) {
	if err := b.do("keep "+id, user); err != nil {
		return backup.Info{}, err
	}
	return backup.Info{ID: id, Permanent: true}, nil
}

func (b *fakeBackend) RenameBackup(user, id, name string) (backup.Info, error) {
	if err := b.do("rename "+id+" "+name, user); err != nil {
		return backup.Info{}, err
	}
	return backup.Info{ID: id, Name: name}, nil
}

func (b *fakeBackend) DeleteBackup(user, id string) error { return b.do("delete "+id, user) }

func (b *fakeBackend) FreeBackups(_ context.Context, user string, ids []string, protect ...string) error {
	return b.do("free "+strings.Join(ids, ",")+" "+strings.Join(protect, ","), user)
}

const (
	anID    = "20261216-120000-ABCDE"
	otherID = "20261215-120000-QRST2"
)

func TestBackupsRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	want := BackupList{
		Dir: "/srv/backups", Every: 24 * time.Hour, Keep: 3, Next: at.Add(time.Hour),
		Page: backup.Page{Items: []backup.Info{{ID: anID, Created: at, Kind: backup.Manual, Permanent: true, Name: "世界", Size: 7}}, More: true,
			Totals: backup.Totals{Permanent: backup.Group{Count: 1, Bytes: 7}}},
		Problem: []i18n.Message{{Key: "backup.dir_missing", Args: []string{"/srv/backups"}}},
		Free:    &FreeOffer{IDs: []string{otherID}, Bytes: 7, Names: map[string]string{otherID: "old"}},
	}
	b := &fakeBackend{list: want}
	s := serve(t, b)
	c := Dial(s.socket)
	got, err := c.Backups(t.Context(), backup.Query{Before: anID, Limit: 20})
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
	if _, err := c.Backups(t.Context(), backup.Query{After: otherID}); err != nil {
		t.Fatal(err)
	}
	if info, err := c.BackupInfo(t.Context(), anID); err != nil || info.ID != anID || info.Size != 7 {
		t.Errorf("%+v %v", info, err)
	}
	info, err := c.KeepBackup(t.Context(), anID)
	if err != nil || info.ID != anID || !info.Permanent {
		t.Errorf("%+v %v", info, err)
	}
	if info, err := c.RenameBackup(t.Context(), anID, "Antes de la boda"); err != nil || info.ID != anID || info.Name != "Antes de la boda" {
		t.Errorf("%+v %v", info, err)
	}
	must(t, c.DeleteBackup(t.Context(), otherID))
	must(t, c.FreeBackups(t.Context(), []string{otherID}, anID))
	by := " by " + me(t)
	if got, want := b.seen(), []string{"backups " + anID + "  20", "backups  " + otherID + " 0", "info " + anID, "keep " + anID + by, "rename " + anID + " Antes de la boda" + by, "delete " + otherID + by, "free " + otherID + " " + anID + by}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

func TestStatusHasTheBackups(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	want := Status{
		Phase: "running", Warnings: []i18n.Message{}, LastBackup: &BackupBrief{ID: anID, At: at, Kind: backup.Automatic, Size: 9},
		NextBackup: at.Add(time.Hour),
		Operation:  &Operation{ID: "x", Name: "backup", Since: at, Step: StepCopying, Done: 5, Total: 10},
	}
	s := serve(t, &fakeBackend{status: want})
	got, err := Dial(s.socket).Status(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
}

// An ID that cannot be that of a backup is refused before the service is asked.
func TestBadBackupIDs(t *testing.T) {
	b := &fakeBackend{}
	s := serve(t, b)
	c := Dial(s.socket)
	for name, call := range map[string]func() error{
		"info":    func() error { _, err := c.BackupInfo(t.Context(), "../x"); return err },
		"keep":    func() error { _, err := c.KeepBackup(t.Context(), "../x"); return err },
		"rename":  func() error { _, err := c.RenameBackup(t.Context(), "../x", "x"); return err },
		"delete":  func() error { return c.DeleteBackup(t.Context(), "20261216-120000-abcde") },
		"free":    func() error { return c.FreeBackups(t.Context(), []string{anID, "x/y"}) },
		"protect": func() error { return c.FreeBackups(t.Context(), []string{anID}, "..") },
		"before":  func() error { _, err := c.Backups(t.Context(), backup.Query{Before: "x"}); return err },
		"after":   func() error { _, err := c.Backups(t.Context(), backup.Query{After: "x"}); return err },
	} {
		err := call()
		e, ok := err.(*Error)
		if !ok || e.Code != http.StatusBadRequest || e.Msgs[0].Key != "backup.bad_id" {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, path := range []string{"/v1/backups?limit=51", "/v1/backups?limit=x", "/v1/backups?limit=-1", "/v1/backups?before=" + anID + "&after=" + otherID} {
		if resp, body := s.raw(t, "GET", path, "", nil); resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
	if resp, body := s.raw(t, "POST", "/v1/backups", `{"id":"no spaces"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an operation ID with a space: %d %s", resp.StatusCode, body)
	}
	if calls := b.seen(); len(calls) != 0 {
		t.Errorf("the service was asked: %q", calls)
	}
}

// A backup streams its progress as a setup does.
func TestBackupStreams(t *testing.T) {
	received := make(chan struct{})
	done := i18n.Message{Key: "daemon.backup.done", Args: []string{anID, "2026-12-16T12:00:00Z", i18n.Size(7)}}
	b := &fakeBackend{backup: func(_ context.Context, r BackupRequest, on func(Progress)) error {
		on(Progress{Step: i18n.Message{Key: "daemon.backup.saving"}})
		<-received
		on(Progress{Warning: i18n.Message{Key: "backup.unsteady", Args: []string{"2"}}})
		on(Progress{Step: done})
		return nil
	}}
	s := serve(t, b)
	var got []Progress
	err := Dial(s.socket).CreateBackup(t.Context(), BackupRequest{ID: "op-1", Temp: true, Now: true}, func(p Progress) {
		if got = append(got, p); len(got) == 1 {
			close(received)
		}
	})
	must(t, err)
	want := []Progress{
		{Step: i18n.Message{Key: "daemon.backup.saving"}},
		{Warning: i18n.Message{Key: "backup.unsteady", Args: []string{"2"}}},
		{Step: done},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v", got)
	}
	if calls := b.seen(); !slices.Equal(calls, []string{"backup op-1 true true by " + me(t)}) {
		t.Errorf("%q", calls)
	}
}

// Without room, the answer says which old backups would make it, before and after the
// stream has begun.
func TestBackupErrorsCarryTheOffer(t *testing.T) {
	offer := &FreeOffer{IDs: []string{otherID}, Bytes: 5 << 30}
	failure := &Error{Code: http.StatusConflict, Msgs: []i18n.Message{{Key: "backup.no_space", Args: []string{"/b", i18n.Size(1), i18n.Size(2), i18n.Size(3)}}}, Free: offer}
	for name, steps := range map[string]int{"before any step": 0, "after a step": 1} {
		t.Run(name, func(t *testing.T) {
			s := serve(t, &fakeBackend{backup: func(_ context.Context, _ BackupRequest, on func(Progress)) error {
				for range steps {
					on(Progress{Step: i18n.Message{Key: "daemon.backup.saving"}})
				}
				return fmt.Errorf("wrapped: %w", failure)
			}})
			err := Dial(s.socket).CreateBackup(t.Context(), BackupRequest{}, func(Progress) {})
			e, ok := err.(*Error)
			if !ok || !reflect.DeepEqual(e.Msgs, failure.Msgs) || !reflect.DeepEqual(e.Free, offer) || steps == 0 && e.Code != http.StatusConflict {
				t.Errorf("%#v", err)
			}
		})
	}
}

func (b *fakeBackend) RestorePlan(_ context.Context, id string) (RestorePlan, error) {
	b.called("restore plan %s", id)
	return b.restorePlan, nil
}

func (b *fakeBackend) Restore(_ context.Context, user string, r RestoreRequest, on func(Progress)) error {
	b.called("restore %s %s %s %v %v by %s", r.ID, r.Backup, r.Confirm, r.Now, r.NoBackup, user)
	on(Progress{Step: i18n.Message{Key: "daemon.restore.extracting"}})
	return nil
}

func TestRestoreRoundTrip(t *testing.T) {
	at := time.Date(2026, 12, 16, 12, 0, 0, 0, time.UTC)
	want := RestorePlan{
		Backup:  backup.Info{ID: anID, Created: at, Kind: backup.Manual, GameVersion: "26.2", Loader: "fabric"},
		Current: &Found{Loader: "fabric", GameVersion: "26.3", World: "world"}, Confirm: "26.2",
		Players:  &Players{Online: 1, Max: 20, Names: []string{"Ana"}},
		Problems: []i18n.Message{{Key: "backup.no_space", Args: []string{"/b", i18n.Size(1), i18n.Size(2), i18n.Size(3)}}},
		Free:     &FreeOffer{IDs: []string{otherID}, Bytes: 7},
		NoBackup: &BackupPlan{Problems: []i18n.Message{{Key: "backup.not_steady"}}, Free: &FreeOffer{IDs: []string{anID, otherID}, Bytes: 9}},
		Unsaved:  []SetAside{{Dir: "/srv/a-old", At: at}, {Dir: "/srv/b-old"}},
	}
	b := &fakeBackend{restorePlan: want}
	s := serve(t, b)
	c := Dial(s.socket)
	got, err := c.RestorePlan(t.Context(), anID)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
	var steps []Progress
	must(t, c.Restore(t.Context(), RestoreRequest{ID: "op-1", Backup: anID, Confirm: "26.2", Now: true, NoBackup: true}, func(p Progress) { steps = append(steps, p) }))
	if len(steps) != 1 || steps[0].Step.Key != "daemon.restore.extracting" {
		t.Errorf("%+v", steps)
	}
	if got, want := b.seen(), []string{"restore plan " + anID, "restore op-1 " + anID + " 26.2 true true by " + me(t)}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
	for name, call := range map[string]func() error{
		"plan":    func() error { _, err := c.RestorePlan(t.Context(), "../x"); return err },
		"restore": func() error { return c.Restore(t.Context(), RestoreRequest{Backup: "x"}, func(Progress) {}) },
	} {
		if e, ok := call().(*Error); !ok || e.Code != http.StatusBadRequest || e.Msgs[0].Key != "backup.bad_id" {
			t.Errorf("%s: %v", name, e)
		}
	}
	if resp, body := s.raw(t, "POST", "/v1/backups/restore", `{"id":"no spaces","backup":"`+anID+`"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an operation ID with a space: %d %s", resp.StatusCode, body)
	}
	if n := len(b.seen()); n != 2 {
		t.Errorf("the service was asked: %q", b.seen())
	}
}

func (b *fakeBackend) BackupPlan(context.Context) (BackupPlan, error) {
	b.called("backup plan")
	return b.backupPlan, nil
}

func TestBackupPlanRoundTrip(t *testing.T) {
	want := BackupPlan{
		Problems: []i18n.Message{{Key: "backup.no_space", Args: []string{"/b", i18n.Size(1), i18n.Size(2), i18n.Size(3)}}},
		Free:     &FreeOffer{IDs: []string{otherID}, Bytes: 7},
	}
	b := &fakeBackend{backupPlan: want}
	got, err := Dial(serve(t, b).socket).BackupPlan(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) || !slices.Equal(b.seen(), []string{"backup plan"}) {
		t.Fatalf("got %+v, %v, %q\nwant %+v", got, err, b.seen(), want)
	}
}

func (b *fakeBackend) DeletePlan(context.Context) (DeletePlan, error) {
	b.called("delete plan")
	return b.deletePlan, nil
}

func (b *fakeBackend) DeleteServer(_ context.Context, user string, r DeleteRequest, on func(Progress)) error {
	b.called("delete %s %s %v by %s", r.ID, r.Confirm, r.Now, user)
	on(Progress{Step: i18n.Message{Key: "delete.removing"}})
	return nil
}

func TestDeleteRoundTrip(t *testing.T) {
	want := DeletePlan{
		Unsaved: []SetAside{{Dir: "/srv/a-old"}},
		Dir:     "/srv/minecraft", Backups: "/b", Players: &Players{Online: 1, Max: 20, Names: []string{"Ana"}},
		Problems: []i18n.Message{{Key: "backup.no_space", Args: []string{"/b", i18n.Size(1), i18n.Size(2), i18n.Size(3)}}},
		Free:     &FreeOffer{IDs: []string{otherID}, Bytes: 7},
	}
	b := &fakeBackend{deletePlan: want}
	s := serve(t, b)
	c := Dial(s.socket)
	got, err := c.DeletePlan(t.Context())
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v, %v\nwant %+v", got, err, want)
	}
	var steps []Progress
	must(t, c.DeleteServer(t.Context(), DeleteRequest{ID: "op-1", Confirm: "confirmar", Now: true}, func(p Progress) { steps = append(steps, p) }))
	if len(steps) != 1 || steps[0].Step.Key != "delete.removing" {
		t.Errorf("%+v", steps)
	}
	if resp, body := s.raw(t, "POST", "/v1/server/delete", `{"id":"no spaces","confirm":"confirm"}`, nil); resp.StatusCode != http.StatusBadRequest {
		t.Errorf("an operation ID with a space: %d %s", resp.StatusCode, body)
	}
	if got, want := b.seen(), []string{"delete plan", "delete op-1 confirmar true by " + me(t)}; !slices.Equal(got, want) {
		t.Errorf("calls %q, want %q", got, want)
	}
}

// A service from before the names has no route for them, and leaves out the name of a new backup.
func TestNamesWithAnOlderService(t *testing.T) {
	rename := routes["/v1/backups/rename"]
	delete(routes, "/v1/backups/rename")
	defer func() { routes["/v1/backups/rename"] = rename }()
	b := &fakeBackend{backup: func(_ context.Context, _ BackupRequest, on func(Progress)) error {
		on(Progress{Step: i18n.Message{Key: "daemon.backup.done", Args: []string{anID, "2026-12-16T12:00:00Z", "7"}}})
		return nil
	}}
	c := Dial(serve(t, b).socket)
	if _, err := c.RenameBackup(t.Context(), anID, "x"); First(err).Key != "api.old_service" {
		t.Errorf("rename: %v", err)
	}
	for name, want := range map[string]int{"x": 1, "": 0} {
		var warned []string
		must(t, c.CreateBackup(t.Context(), BackupRequest{ID: "a", Name: name}, func(p Progress) {
			if p.Warning.Key != "" {
				warned = append(warned, p.Warning.Key)
			}
		}))
		if len(warned) != want || want > 0 && warned[0] != "backup.name_lost" {
			t.Errorf("%q: %q", name, warned)
		}
	}
}
