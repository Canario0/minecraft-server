// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/backup"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
	"github.com/Canario0/minecraft-server/internal/state"
	"github.com/Canario0/minecraft-server/internal/testutil"
)

// shortWaits makes each stretch that a scheduled task waits for another operation short.
func (m *machine) shortWaits() { m.o.idleWait = 20 * time.Millisecond }

// waitsFor waits until the log has said twice that task waits for op: two stretches.
func (r *running) waitsFor(task, op string) {
	r.t.Helper()
	line := regexp.MustCompile(task + " waits for " + op + ` since \d{4}-\d\d-\d\d \d\d:\d\d:\d\d \S+\n`)
	eventually(r.t, line.String(), func() bool {
		logged, err := os.ReadFile(r.d.o.stderr.Name())
		must(r.t, err)
		return len(line.FindAll(logged, -1)) >= 2
	})
}

// stopsAt holds whatever reaches step until release. reached is closed when one does.
func (m *machine) stopsAt(step string) (reached <-chan struct{}, release func()) {
	in, out := make(chan struct{}), make(chan struct{})
	var arrive, leave sync.Once
	m.o.cut = func(s string) bool {
		if s == step {
			arrive.Do(func() { close(in) })
			<-out
		}
		return false
	}
	return in, func() { leave.Do(func() { close(out) }) }
}

// holdsBackups holds the first backup that copies a file until release.
func (m *machine) holdsBackups() (copying <-chan struct{}, release func()) {
	in, out := make(chan struct{}), make(chan struct{})
	var arrive, leave sync.Once
	m.o.backupCopied = func(string) {
		arrive.Do(func() { close(in) })
		<-out
	}
	return in, func() { leave.Do(func() { close(out) }) }
}

func within[T any](t *testing.T, what string, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(patience):
		testutil.Stuck(t, "the wait for "+what)
	}
	var zero T
	return zero
}

// applying begins to apply the updates in the background.
func (r *running) applying() <-chan error {
	done := make(chan error, 1)
	go func() {
		_, err := r.apply(api.ApplyRequest{})
		done <- err
	}()
	return done
}

// backingUp begins a backup in the background.
func (r *running) backingUp(req api.BackupRequest) <-chan string {
	made := make(chan string, 1)
	go func() {
		ps, err := r.backup(req)
		if err != nil || len(ps) == 0 {
			r.t.Errorf("backup: %v", err)
			made <- ""
			return
		}
		made <- ps[len(ps)-1].Step.Args[0]
	}()
	return made
}

// newer is a later version of Lithium for 26.3, the nth.
func newer(n int) modrinthtest.Version {
	return modVersion(fmt.Sprintf("LiTh%04d", 100+n), "gvQqBUqZ", "Lithium", fmt.Sprintf("0.16.%d", n), 2+n, "26.3")
}

// lithiumServer is a Fabric 26.3 server with lithium.jar and the schedule on.
func lithiumServer(t *testing.T, versions ...modrinthtest.Version) (*machine, *clock) {
	m := newMachine(t)
	m.modrinth(versions...)
	m.o.findJava = onlyJava25
	c, _ := m.scheduled()
	m.shortWaits()
	m.install()
	m.addMods(map[string][]byte{"lithium.jar": lithium1.Jar})
	m.saveState(func(s *state.State) {
		s.LastAutomatic, s.Updates.Checked, s.LogsCleaned = m.o.now(), m.o.now(), m.o.now()
	}) // nothing is due
	return m, c
}

func TestScheduledBackupWaitsForTheUpdate(t *testing.T) {
	t.Parallel()
	m, c := lithiumServer(t, lithium1, lithium2)
	reached, release := m.stopsAt("change:prepared")
	defer release()
	r := m.running()
	r.free()
	done := r.applying()
	within(t, "the change", reached)
	c.add(25 * time.Hour)
	r.waitsFor("automatic backup", opUpdate)
	r.wantAutomatic(0)
	release()
	must(t, within(t, "the update", done))
	id := r.wantAutomatic(1)[0]
	valid(t, m.backupsDir(), id)
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0002.jar"}) {
		t.Errorf("mods %q", got)
	}
	m.changed()
	h := r.d.state.Get().History
	backedUp := slices.IndexFunc(h, func(e state.Event) bool { return e.Action == opBackup && e.Detail == id })
	updated := slices.IndexFunc(h, func(e state.Event) bool { return e.Action == opUpdate })
	if backedUp < 0 || updated < 0 || backedUp > updated { // newest first
		t.Errorf("the backup is not after the update: %+v", h)
	}
}

// applyWaitsForABackup is a server whose automatic update becomes due while a backup of
// the owner's, made with req, is held. It returns the backup once the update is made.
func applyWaitsForABackup(t *testing.T, req api.BackupRequest) (*machine, *running, string) {
	m, c, _, s := autoMachine(t, "auto_mods = true\nwindow = \"23:00-01:00\"\n", nil, lithium1, lithium2)
	m.shortWaits()
	y, mo, d := time.Now().Date()
	c.set(time.Date(y, mo, d, 22, 59, 0, 0, time.Local))
	m.lastAutomatic(m.o.now())
	copying, release := m.holdsBackups()
	defer release()
	r := m.running()
	wantChecks(t, s, 1)
	r.free()
	made := r.backingUp(req)
	within(t, "the backup", copying)
	c.set(time.Date(y, mo, d, 23, 0, 0, 0, time.Local))
	r.waitsFor("automatic update", opBackup)
	if got := m.mods(); !slices.Equal(got, []string{"lithium.jar"}) || r.beforeChanges() != 0 {
		t.Fatalf("applied during the backup: %q", got)
	}
	release()
	id := within(t, "the backup", made)
	r.wantMods(m, "LiTh0002.jar")
	m.changed()
	return m, r, id
}

func TestScheduledApplyWaitsForTheBackup(t *testing.T) {
	t.Parallel()
	m, _, id := applyWaitsForABackup(t, api.BackupRequest{})
	valid(t, m.backupsDir(), id)
}

func TestUpdateDuringBackupKeepsTheBackup(t *testing.T) {
	t.Parallel()
	m, r, id := applyWaitsForABackup(t, api.BackupRequest{Temp: true}) // one that retention may remove
	if !slices.ContainsFunc(r.backups().Page.Items, func(b backup.Info) bool { return b.ID == id }) {
		t.Fatalf("the backup %s is gone", id)
	}
	valid(t, m.backupsDir(), id)
	if got := inArchive(t, m.backupsDir(), id); got["mods/lithium.jar"] != string(lithium1.Jar) {
		t.Error("the backup is not of the mods before the update")
	}
}

func TestScheduledCheckWaitsForTheChange(t *testing.T) {
	t.Parallel()
	m, c := lithiumServer(t, lithium1, lithium2, newer(1))
	m.saveState(func(s *state.State) { s.Updates.Checked = m.o.now().Add(-11 * time.Hour) })
	reached, release := m.stopsAt("change:prepared")
	defer release()
	r := m.running()
	r.free()
	done := r.applying()
	within(t, "the change", reached)
	c.add(time.Hour)
	r.waitsFor("look for updates", opUpdate)
	release()
	must(t, within(t, "the update", done))
	var u state.Updates
	eventually(t, "the look after the change", func() bool { u = r.d.state.Get().Updates; return u.Found != nil })
	if len(u.Found.Mods) != 0 || u.Found.Loader != nil {
		t.Errorf("found for the server before the change: %s", jsonText(u.Found))
	}
	if got := m.mods(); !slices.Equal(got, []string{"LiTh0101.jar"}) {
		t.Errorf("mods %q", got)
	}
}

func TestScheduledNeverSkips(t *testing.T) {
	t.Parallel()
	m, c := lithiumServer(t)
	r := m.running()
	r.free()
	op, err := r.d.ops.begin(opRestore, asker{})
	must(t, err)
	c.add(25 * time.Hour)
	r.waitsFor("automatic backup", opRestore)
	r.wantAutomatic(0)
	r.d.ops.end(op)
	r.wantAutomatic(1)
}

// busyKeys is the refusal while name is in progress, with no history: a change says
// when it should end by its own limit.
func busyKeys(name string) []string {
	if name == opUpdate || name == opUpgrade {
		return []string{"daemon.busy_" + name, "daemon.busy_until"}
	}
	return []string{"daemon.busy_" + name}
}

// A task kept from running by an operation that stops Minecraft waits for it, in the log.
func TestWaitsForAnOperationThatStopsMinecraft(t *testing.T) {
	t.Parallel()
	m, c := lithiumServer(t)
	r := m.running()
	r.free()
	op, err := r.d.ops.begin(opRestore, asker{})
	must(t, err)
	must(t, r.d.halt(t.Context()))
	c.add(25 * time.Hour)
	r.waitsFor("automatic backup", opRestore)
	r.wantAutomatic(0)
	must(t, r.d.launch(op, false, nil))
	r.d.ops.end(op)
	r.wantAutomatic(1)
}

// With nothing in progress, a task that could do nothing now stays due, quietly.
func TestNothingToDoDoesNotWait(t *testing.T) {
	t.Parallel()
	m, _ := lithiumServer(t)
	_, l := m.scheduled()
	m.saveState(stoppedNow(t))
	m.lastAutomatic(m.o.now().Add(-25 * time.Hour)) // due, but Minecraft does not run
	r := m.boot()
	r.until("stopped")
	l.wait()
	l.wait()
	r.wantAutomatic(0)
	if strings.Contains(m.logged(), " waits for ") {
		t.Errorf("a task waited:\n%s", m.logged())
	}
}

// wantETA checks that err refuses with key, and says that op should end after took.
func wantETA(t *testing.T, err error, key string, op *operation, took time.Duration) {
	t.Helper()
	wantKey(t, err, key, "daemon.busy_until")
	until := op.info.Since.Add(took).Local().Format("15:04 MST")
	minutes := fmt.Sprint(int(took / time.Minute))
	for lang, want := range map[string]string{
		"en": "should end around " + until + " (in about " + minutes + " minutes)",
		"es": "debería acabar hacia las " + until + " (en unos " + minutes + " minutos)",
	} {
		if text := api.Text(i18n.New(lang), err); !strings.Contains(text, want) {
			t.Errorf("%s: %q, want %q", lang, text, want)
		}
	}
}

func TestManualIsRefusedWithETA(t *testing.T) {
	t.Parallel()
	r := newMachine(t).runningServer()
	op, err := r.d.ops.begin(opUpdate, asker{})
	must(t, err)
	_, err = r.backup(api.BackupRequest{})
	wantETA(t, err, "daemon.busy_update", op, 30*time.Minute) // updates.start_timeout
	if st := r.status(); st.Operation == nil || !st.Operation.Ends.Equal(op.info.Since.Add(30*time.Minute)) {
		t.Errorf("the status does not say when it should end: %+v", st.Operation)
	}
	r.d.ops.end(op)

	r.made(api.BackupRequest{})
	if took := r.d.state.Get().Took[opBackup]; took <= 0 {
		t.Fatalf("took %v", took)
	}
	must(t, r.d.state.Update(func(s *state.State) { s.Took[opBackup] = 4 * time.Minute }))
	op, err = r.d.ops.begin(opBackup, asker{})
	must(t, err)
	_, err = r.apply(api.ApplyRequest{})
	wantETA(t, err, "daemon.busy_backup", op, 4*time.Minute)
	r.d.ops.end(op)

	must(t, r.d.state.Update(func(s *state.State) { delete(s.Took, opBackup) }))
	op, err = r.d.ops.begin(opBackup, asker{})
	must(t, err)
	_, err = r.apply(api.ApplyRequest{})
	wantKey(t, err, "daemon.busy_backup")
	if st := r.status(); st.Operation == nil || !st.Operation.Ends.IsZero() {
		t.Errorf("an end that cannot be said: %+v", st.Operation)
	}
	r.d.ops.end(op)
}

// Scheduled work and a person's restore at once end, every time, with nothing left halfway.
func TestNoDeadlock(t *testing.T) {
	t.Parallel()
	const rounds = 20
	versions := []modrinthtest.Version{lithium1, lithium2}
	m, c, _, s := autoMachine(t, "auto_mods = true\n"+wholeDay, nil, versions...)
	m.shortWaits()
	r := m.running()
	r.wantMods(m, "LiTh0002.jar")
	due := func(at time.Time, on bool) bool { return on && !m.o.now().Before(at) }
	for n := range rounds {
		s.Set(append(versions, newer(n))...)
		latest := r.backups().Page.Items[0].ID
		c.add(25 * time.Hour) // a backup and a look are due
		restored := make(chan error, 1)
		go func() {
			_, err := r.restore(api.RestoreRequest{Backup: latest, Now: true, NoBackup: true})
			restored <- err
		}()
		if err := within(t, "the restore", restored); err != nil && !strings.HasPrefix(api.First(err).Key, "daemon.busy_") {
			t.Fatalf("round %d: restore: %v", n, err)
		}
		eventually(t, fmt.Sprintf("round %d", n), func() bool {
			now, st, cfg := m.o.now(), r.d.state.Get(), r.d.settings.current()
			return r.status().Operation == nil && !due(r.d.nextBackup(now)) && !due(checkDue(now, st, cfg)) && !due(applyDue(now, st, cfg))
		})
	}
	if r.d.backingUp.Load() {
		t.Error("a backup still has the console")
	}
	if st := r.status(); st.Phase != "running" {
		t.Errorf("phase %s", st.Phase)
	}
	m.changed()
	for _, b := range r.backups().Page.Items {
		valid(t, m.backupsDir(), b.ID)
	}
}
