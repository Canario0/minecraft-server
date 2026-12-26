// SPDX-License-Identifier: GPL-3.0-only

package tui

import (
	"context"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"

	"github.com/Canario0/minecraft-server/internal/api"
	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/logs"
	"github.com/Canario0/minecraft-server/internal/state"
)

const patience = 20 * time.Second

// longTests is whether the tests that take a sample go through all of it instead.
// make test-linux and CI set MCSCTL_LONG_TESTS=1: a variable, because a flag of go test
// would fail in the packages that do not define it.
func longTests() bool { return os.Getenv("MCSCTL_LONG_TESTS") == "1" }

func msg(key string, args ...string) i18n.Message { return i18n.Message{Key: key, Args: args} }

// service is a Backend in memory. Its log is one file in which a cursor counts lines.
//
// A test sets its fields directly only until a rig runs it. From then on the program asks
// it things from other goroutines, so the test changes it with change.
type service struct {
	mu      sync.Mutex
	st      api.Status
	players *api.Players
	err     error // of everything, as when there is no service
	fails   map[string]error
	waits   map[string]chan struct{} // what each operation waits for
	calls   []string
	log     []logs.Line
	changed chan struct{}   // closed when the log or err change
	killed  api.KillOptions // the last ones
	saved   bool            // a kill does not have to force anything
	outcome string          // what a kill says instead, if it is not empty
	asked   []api.StopOptions
	cancels []string
	epoch   string         // the name of the log; the cursors of another one are stale
	tree    *complete.Data // what completes the commands; nil if there is none yet
	known   []string       // the names of the whitelist and of who has played
	held    int            // questions for the status that wait now
	set     *settingsFake  // see settings_test.go
	backups *backupsFake   // see backups_test.go
	words   *wordsFake     // see word_test.go
	ups     *updatesFake   // see below
	mods    *modsFake      // see mods_test.go
	catalog *catalogFake   // see below
	roster  api.PlayerList // see roster_test.go
	applied applyFake      // see roster_apply_test.go
	closing closingFake    // see maintenance_test.go
	// What the onboarding is told: see newSetupService. Each can be nil.
	options  func(loader string, unstable bool) (api.SetupOptions, error)
	versions func(loader string, unstable bool) (api.SetupVersions, error) // all of them; else those of options
	plan     func(loader, version string, unstable bool) (api.SetupPlan, error)
	suggest  func(loader, game string) (api.SetupMods, error) // nil: none is suggested
	progress []api.Progress                                   // what a setup says, before it waits for waits["setup"]
	setups   []api.SetupRequest
}

func newService() *service {
	return &service{
		st: api.Status{
			Phase: "running", Configured: true, Loader: "fabric", GameVersion: "26.3", Version: "1.0.0",
			Since: time.Now().Add(-76 * time.Hour), Started: time.Now().Add(-77 * time.Hour), RSSBytes: 31 * (1 << 30) / 10, MaxHeapBytes: 6 << 30,
		},
		players: &api.Players{Online: 3, Max: 20, Names: []string{"Ana", "Luis", "Pepe"}},
		fails:   map[string]error{}, waits: map[string]chan struct{}{}, changed: make(chan struct{}), epoch: "latest.log",
	}
}

func (s *service) change(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f()
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *service) say(lines ...string) {
	s.change(func() {
		for _, l := range lines {
			level := "INFO"
			if strings.Contains(l, "/WARN]") {
				level = "WARN"
			}
			s.log = append(s.log, logs.Line{Text: l, Level: level, At: logs.Cursor{File: s.epoch, Offset: int64(len(s.log) + 1)}})
		}
	})
}

// holding is how many questions for the status wait now.
func (s *service) holding() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

func (s *service) all() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.calls)
}

func (s *service) called(name string) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.calls {
		if c == name {
			n++
		}
	}
	return n
}

func (s *service) do(ctx context.Context, name string) error {
	s.mu.Lock()
	s.calls = append(s.calls, name)
	wait, err := s.waits[name], s.err
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if wait != nil {
		select {
		case <-wait:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fails[name]
}

func (s *service) status(players bool) (api.Status, error) {
	s.mu.Lock()
	wait := s.waits["status"]
	if !players {
		s.calls = append(s.calls, "status")
	}
	if wait != nil && !players {
		s.held++
	}
	s.mu.Unlock()
	if wait != nil {
		<-wait
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if wait != nil && !players {
		s.held--
	}
	st := s.st
	if st.PlayersAsked = players; players {
		s.calls = append(s.calls, "players")
		st.Players = s.players
	}
	if players && s.fails["players"] != nil {
		return st, s.fails["players"]
	}
	return st, s.err
}

func (s *service) Status(context.Context) (api.Status, error)            { return s.status(false) }
func (s *service) StatusWithPlayers(context.Context) (api.Status, error) { return s.status(true) }
func (s *service) Start(ctx context.Context) error                       { return s.do(ctx, "start") }
func (s *service) Stop(ctx context.Context, o api.StopOptions) error {
	s.change(func() { s.asked = append(s.asked, o) })
	return s.do(ctx, "stop")
}
func (s *service) Restart(ctx context.Context, o api.StopOptions) error {
	s.change(func() { s.asked = append(s.asked, o) })
	return s.do(ctx, "restart")
}
func (s *service) Cancel(ctx context.Context, id string) error {
	s.change(func() { s.cancels = append(s.cancels, id) })
	return s.do(ctx, "cancel")
}
func (s *service) Kill(ctx context.Context, o api.KillOptions) (api.Killed, error) {
	s.change(func() { s.killed = o })
	err := s.do(ctx, "kill")
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.outcome != "":
		return api.Killed{Outcome: s.outcome}, err
	case s.saved:
		return api.Killed{Outcome: api.Ended}, err
	}
	return api.Killed{Outcome: api.Forced}, err
}

func (s *service) Command(ctx context.Context, line string) ([]string, error) {
	return nil, s.do(ctx, "command "+line)
}

func (s *service) Completion(context.Context) (*complete.Data, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "completion")
	if s.err != nil {
		return nil, s.err
	}
	return s.tree, nil
}

func (s *service) KnownPlayers(context.Context) ([]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.calls = append(s.calls, "known")
	if s.err != nil {
		return nil, s.err
	}
	return slices.Clone(s.known), nil
}

func (s *service) SetupOptions(_ context.Context, loader string, unstable bool) (api.SetupOptions, error) {
	s.mu.Lock()
	s.calls = append(s.calls, fmt.Sprintf("options %s %v", loader, unstable))
	options, err := s.options, s.err
	s.mu.Unlock()
	if err != nil {
		return api.SetupOptions{}, err
	}
	if options != nil {
		return options(loader, unstable)
	}
	return usualOptions(loader, unstable), nil
}

func (s *service) SetupVersions(_ context.Context, loader string, unstable bool) (api.SetupVersions, error) {
	s.mu.Lock()
	s.calls = append(s.calls, fmt.Sprintf("versions %s %v", loader, unstable))
	versions, options, err := s.versions, s.options, s.err
	s.mu.Unlock()
	switch {
	case err != nil:
		return api.SetupVersions{}, err
	case versions != nil:
		return versions(loader, unstable)
	case options != nil:
		o, err := options(loader, unstable)
		return api.SetupVersions{Loader: o.Loader, Versions: o.Versions}, err
	}
	return api.SetupVersions{Loader: loader, Versions: usualOptions(loader, unstable).Versions}, nil
}

// manyVersions are n versions, newest first, five of each series: 1.<n/5-1>.4 down to
// 1.0.0. With unstable, each series begins with a test version.
func manyVersions(n int, unstable bool) []string {
	var all []string
	for i := range n {
		series, v := (n-1-i)/5, 4-i%5
		if unstable && v == 4 { // as a meta does: the test versions among all the others
			all = append(all, fmt.Sprintf("1.%d-rc-1", series+1))
		}
		all = append(all, fmt.Sprintf("1.%d.%d", series, v))
	}
	return all
}

// withVersions makes s offer n versions of each loader: the first ten with the options,
// and the rest when they are asked for.
func withVersions(s *service, n int) {
	s.options = func(loader string, unstable bool) (api.SetupOptions, error) {
		o := usualOptions(loader, unstable)
		all := manyVersions(n, unstable)
		o.Versions, o.MoreVersions = all[:min(n, api.MaxVersions)], n > api.MaxVersions
		return o, nil
	}
	s.versions = func(loader string, unstable bool) (api.SetupVersions, error) {
		if loader == "" {
			loader = "fabric"
		}
		return api.SetupVersions{Loader: loader, Versions: manyVersions(n, unstable)}, nil
	}
}

// usualOptions are those of a machine with 16 GB and no server.
func usualOptions(loader string, unstable bool) api.SetupOptions {
	if loader == "" {
		loader = "fabric"
	}
	versions := []string{"26.3", "26.2", "26.1"}
	if unstable {
		versions = []string{"26.4-rc-1", "26.3", "26.2"}
	}
	return api.SetupOptions{
		State: api.SetupNew, Dir: "/var/lib/mcsctl/minecraft", Loaders: []string{"fabric", "paper", "vanilla"}, Loader: loader,
		Versions: versions, MemoryTotal: 16 << 30, MemoryDefault: "14G",
	}
}

func (s *service) SetupPlan(_ context.Context, loader, version string, unstable bool) (api.SetupPlan, error) {
	s.mu.Lock()
	s.calls = append(s.calls, fmt.Sprintf("plan %s %s %v", loader, version, unstable))
	plan, err := s.plan, s.err
	s.mu.Unlock()
	if err != nil {
		return api.SetupPlan{}, err
	}
	if plan != nil {
		return plan(loader, version, unstable)
	}
	test := strings.Contains(version, "-")
	if test && !unstable {
		return api.SetupPlan{}, api.Fail(409, "loader.unstable", version)
	}
	return api.SetupPlan{Loader: loader, Version: version, Build: "0.20.1", Unstable: test, JavaMajor: 25, JavaFound: true}, nil
}

func (s *service) SetupMods(_ context.Context, loader, game string, unstable bool) (api.SetupMods, error) {
	s.mu.Lock()
	s.calls = append(s.calls, fmt.Sprintf("setup mods %s %s %v", loader, game, unstable))
	suggest, err := s.suggest, s.err
	s.mu.Unlock()
	switch {
	case err != nil:
		return api.SetupMods{}, err
	case suggest != nil:
		return suggest(loader, game)
	}
	return api.SetupMods{}, nil
}

func (s *service) Setup(ctx context.Context, r api.SetupRequest, on func(api.Progress)) error {
	s.mu.Lock()
	s.setups = append(s.setups, r)
	progress := slices.Clone(s.progress)
	s.mu.Unlock()
	for _, p := range progress {
		on(p)
	}
	return s.do(ctx, "setup")
}

// requests are the setups that have been asked for.
func (s *service) requests() []api.SetupRequest {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.setups)
}

func (s *service) Logs(ctx context.Context, before *logs.Cursor, n int) (logs.Page, error) {
	return s.LogsMatching(ctx, before, logs.Query{}, n)
}

func (s *service) LogsMatching(_ context.Context, before *logs.Cursor, q logs.Query, n int) (logs.Page, error) {
	s.mu.Lock()
	if wait := s.waits["older"]; before != nil && wait != nil {
		s.mu.Unlock()
		<-wait
		s.mu.Lock()
	}
	defer s.mu.Unlock()
	s.calls = append(s.calls, "logs")
	if s.err != nil {
		return logs.Page{}, s.err
	}
	end := len(s.log)
	if before != nil {
		s.calls = append(s.calls, "older")
		if before.File != s.epoch {
			return logs.Page{}, logs.ErrStale
		}
		if err := s.fails["older"]; err != nil {
			return logs.Page{}, err
		}
		end = int(before.Offset)
	}
	p := logs.Page{Next: logs.Cursor{File: s.epoch, Offset: int64(end)}}
	match := q.Matcher()
	i := end
	for ; i > 0 && len(p.Lines) < n; i-- {
		if match(s.log[i-1]) {
			p.Lines = append(p.Lines, s.log[i-1])
		}
	}
	slices.Reverse(p.Lines)
	if i > 0 {
		p.Prev = &logs.Cursor{File: s.epoch, Offset: int64(i)}
	}
	return p, nil
}

func (s *service) Follow(ctx context.Context, from logs.Cursor, emit func(logs.Line) error) error {
	s.mu.Lock()
	s.calls = append(s.calls, "follow")
	if from.File != s.epoch {
		s.mu.Unlock()
		return logs.ErrStale
	}
	s.mu.Unlock()
	for i := int(from.Offset); ; {
		s.mu.Lock()
		changed, err, lines, epoch := s.changed, s.err, s.log, s.epoch
		s.mu.Unlock()
		if err != nil {
			return api.ErrInterrupted
		}
		if epoch != from.File {
			return logs.ErrStale
		}
		for ; i < len(lines); i++ {
			if err := emit(lines[i]); err != nil {
				return err
			}
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// updatesFake is what the service has of the updates. It is used with service.mu held.
type updatesFake struct {
	u, found api.Updates                                        // what there is, and what a look finds
	plans    []string                                           // the plans asked for, as "update" or "upgrade 26.2 false"
	plan     func() api.ChangePlan                              // called with service.mu held
	upgrade  func(version string, unstable bool) api.ChangePlan // likewise
	applied  []api.ApplyRequest
	upgrades []api.UpgradeRequest
}

func (s *service) updates() *updatesFake {
	if s.ups == nil {
		s.ups = &updatesFake{}
	}
	return s.ups
}

// seenUpdates is a copy of what the service has had asked of the updates.
func (s *service) seenUpdates() updatesFake {
	s.mu.Lock()
	defer s.mu.Unlock()
	f := *s.updates()
	f.plans, f.applied, f.upgrades = slices.Clone(f.plans), slices.Clone(f.applied), slices.Clone(f.upgrades)
	return f
}

func (s *service) Updates(ctx context.Context) (api.Updates, error) {
	if err := s.do(ctx, "updates"); err != nil {
		return api.Updates{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.updates().u, nil
}

func (s *service) CheckUpdates(ctx context.Context) (api.Updates, error) {
	if err := s.do(ctx, "check"); err != nil {
		return api.Updates{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.updates()
	f.u = f.found
	return f.u, nil
}

func (s *service) UpdatePlan(ctx context.Context) (api.ChangePlan, error) {
	if err := s.do(ctx, "plan"); err != nil {
		return api.ChangePlan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.updates()
	f.plans = append(f.plans, "update")
	if f.plan == nil {
		return api.ChangePlan{Kind: "update", From: "26.3", To: "26.3", Loader: "fabric", JavaMajor: 25, JavaFound: true}, nil
	}
	return f.plan(), nil
}

func (s *service) ApplyUpdates(ctx context.Context, r api.ApplyRequest, _ func(api.Progress)) error {
	s.change(func() { f := s.updates(); f.applied = append(f.applied, r) })
	if err := s.do(ctx, "update"); err != nil {
		return err
	}
	s.change(func() { s.updates().u.Found = nil })
	return nil
}

func (s *service) UpgradePlan(ctx context.Context, version string, unstable bool) (api.ChangePlan, error) {
	if err := s.do(ctx, "plan"); err != nil {
		return api.ChangePlan{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	f := s.updates()
	f.plans = append(f.plans, fmt.Sprintf("upgrade %s %v", version, unstable))
	if f.upgrade == nil {
		return api.ChangePlan{Kind: "upgrade", From: "26.3", To: version, Loader: "fabric", Unstable: unstable, JavaMajor: 25, JavaFound: true, Confirm: version}, nil
	}
	return f.upgrade(version, unstable), nil
}

func (s *service) Upgrade(ctx context.Context, r api.UpgradeRequest, _ func(api.Progress)) error {
	s.change(func() { f := s.updates(); f.upgrades = append(f.upgrades, r) })
	return s.do(ctx, "upgrade")
}

// catalogFake is what Modrinth has: a search, and the cards by project. It is used with
// service.mu held.
type catalogFake struct {
	search  func(api.ModQuery) api.ModResults
	cards   map[string]api.ModCard
	queries []api.ModQuery // of the searches
}

func (s *service) catalogOf() *catalogFake {
	if s.catalog == nil {
		s.catalog = &catalogFake{cards: map[string]api.ModCard{}}
	}
	return s.catalog
}

// searches is a copy of the searches asked for.
func (s *service) searches() []api.ModQuery {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.catalogOf().queries)
}

func (s *service) SearchMods(ctx context.Context, q api.ModQuery) (api.ModResults, error) {
	s.change(func() { f := s.catalogOf(); f.queries = append(f.queries, q) })
	if err := s.do(ctx, "mods search"); err != nil {
		return api.ModResults{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if f := s.catalogOf(); f.search != nil {
		return f.search(q), nil
	}
	return api.ModResults{Offset: q.Offset}, nil
}

func (s *service) ModCard(ctx context.Context, q api.ModQuery) (api.ModCard, error) {
	if err := s.do(ctx, "mods card"); err != nil {
		return api.ModCard{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.catalogOf().cards[q.Name], nil
}

// rig runs a model as Bubble Tea does, but its clock only moves when it is told to.
type rig struct {
	t    *testing.T
	s    *service
	m    *model
	msgs chan queued
	mu   sync.Mutex
	// The commands still running, or whose message is not handled yet, of each
	// generation: see done.
	flight   sync.Mutex
	gen      uint64 // of what the test sends
	inFlight map[uint64]int
	time     time.Time
	quit     bool
	// copied is what was sent to the clipboard, each time.
	copied []string
	// older is where each older page that has come went before.
	older []logs.Cursor
}

func newRig(t *testing.T, s *service, lang string, w, h int) *rig {
	t.Helper()
	return newRigOn(t, s, lang, w, h, summary)
}

func newRigOn(t *testing.T, s *service, lang string, w, h int, first screen) *rig {
	t.Helper()
	return newRigWith(t, s, lang, w, h, Options{Console: first == console})
}

// newRigWith begins as Run does with o, but always with the mouse.
func newRigWith(t *testing.T, s *service, lang string, w, h int, o Options) *rig {
	t.Helper()
	first := summary
	if o.Console {
		first = console
	}
	r := &rig{t: t, s: s, msgs: make(chan queued), time: time.Now(), inFlight: map[uint64]int{}}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	r.m = newModel(ctx, s, i18n.New(lang), true)
	r.m.wantSetup = o.Setup
	r.m.now = func() time.Time { r.mu.Lock(); defer r.mu.Unlock(); return r.time }
	r.m.t.poll, r.m.t.retry, r.m.t.batch, r.m.t.creep = 5*time.Millisecond, 5*time.Millisecond, time.Millisecond, time.Millisecond
	r.m.t.typing = 0 // the clock of the tests only moves when they say: see TestWhatIsWrittenWithTheTwoIsNotForTheConsole
	r.m.begin(first)
	r.run(r.m.Init())
	r.send(tea.ColorProfileMsg{Profile: colorprofile.TrueColor})
	r.send(tea.WindowSizeMsg{Width: w, Height: h})
	return r
}

// queued is a message that a command sent, with the generation of that command.
type queued struct {
	msg tea.Msg
	gen uint64
}

// run runs cmd as the test does, in the generation of the test.
func (r *rig) run(cmd tea.Cmd) { r.runAs(r.testGen(), cmd) }

// runAs runs cmd in the background. Its message, and those of the commands in a
// batch, are handled with the generation gen, which the commands that they start
// inherit.
func (r *rig) runAs(gen uint64, cmd tea.Cmd) {
	if cmd == nil {
		return
	}
	r.flying(gen, 1)
	go func() {
		switch m := cmd().(type) {
		case nil:
			r.flying(gen, -1)
		case tea.BatchMsg:
			for _, c := range m {
				r.runAs(gen, c)
			}
			r.flying(gen, -1)
		default:
			select {
			case r.msgs <- queued{m, gen}: // it lands when it is handled
			case <-r.t.Context().Done():
				r.flying(gen, -1)
			}
		}
	}()
}

func (r *rig) flying(gen uint64, n int) {
	r.flight.Lock()
	defer r.flight.Unlock()
	if r.inFlight[gen] += n; r.inFlight[gen] == 0 {
		delete(r.inFlight, gen)
	}
}

func (r *rig) testGen() uint64 {
	r.flight.Lock()
	defer r.flight.Unlock()
	return r.gen
}

// take handles a message that a command sent.
func (r *rig) take(q queued) {
	r.sendAs(q.gen, q.msg)
	r.flying(q.gen, -1)
}

// send handles m as if the test sent it.
func (r *rig) send(m tea.Msg) { r.sendAs(r.testGen(), m) }

func (r *rig) sendAs(gen uint64, m tea.Msg) {
	if _, ok := m.(tea.QuitMsg); ok {
		r.quit = true
		return
	}
	// The library does not export it.
	if kind := reflect.TypeOf(m); kind != nil && kind.Name() == "setClipboardMsg" {
		r.copied = append(r.copied, reflect.ValueOf(m).String())
		return
	}
	if o, ok := m.(olderMsg); ok {
		r.older = append(r.older, o.before)
	}
	_, cmd := r.m.Update(m)
	r.runAs(gen, cmd)
}

// done does act, and then handles the messages until everything that it set going has
// ended: the commands that it started, those that their messages started, and so on.
// What was going before, like the polls, is not waited for. It is how a test knows
// that something does not happen, without waiting for a time: whatever could have
// made it happen is over. An act that sets going something that never ends, like a
// poll of its own, makes it fail.
func (r *rig) done(act func()) {
	r.t.Helper()
	r.flight.Lock()
	r.gen++
	gen := r.gen
	r.flight.Unlock()
	act()
	r.flight.Lock()
	r.gen++ // what the test sends after is not waited for
	r.flight.Unlock()
	r.until("what the test did is over", func() bool {
		r.flight.Lock()
		defer r.flight.Unlock()
		return r.inFlight[gen] == 0
	})
}

func (r *rig) pass(d time.Duration) { r.mu.Lock(); defer r.mu.Unlock(); r.time = r.time.Add(d) }

// polled waits until a status that was asked for after now has been answered, and so
// what the clock of the rig says now is drawn.
func (r *rig) polled() {
	r.t.Helper()
	n := r.m.polls
	r.until("a poll", func() bool { return r.m.polls > n && !r.m.polling })
}

// consoleSettled waits until the Console, if it is open, has its log and is not asking
// for more of it.
func (r *rig) consoleSettled() {
	r.t.Helper()
	r.until("the log", func() bool { return r.m.screen != console || r.m.console.loaded && r.m.console.asking == 0 })
}

// step handles exactly one message that a command sent, waiting for it to come, for as
// long as until waits for a change. A test that looks at the model after each one sees
// it in each of the states that it goes through, without waiting for a time.
func (r *rig) step() {
	r.t.Helper()
	look := time.NewTicker(patience / 40)
	defer look.Stop()
	seen, still := r.raw(), time.Now().Add(patience)
	for {
		select {
		case q := <-r.msgs:
			r.take(q)
			return
		case now := <-look.C:
			if shown := r.raw(); shown != seen {
				seen, still = shown, now.Add(patience)
			}
			if now.After(still) {
				r.t.Fatalf("never: a message\n%s\ncalls %v", r.text(), r.s.all())
			}
		}
	}
}

// until handles the messages until cond holds. It looks after each message, and without
// them less and less often, up to every 20 ms, so that many tests can wait at once.
//
// It gives up when the screen has not changed for patience. On a busy machine much work,
// like thousands of lines, takes longer than that, but then the screen shows that it
// goes on.
func (r *rig) until(what string, cond func() bool) {
	r.t.Helper()
	wait := time.Millisecond
	look := time.NewTicker(patience / 40)
	defer look.Stop()
	seen, still, limit := r.raw(), time.Now().Add(patience), time.Now().Add(10*patience)
	for !cond() {
		select {
		case q := <-r.msgs:
			r.take(q)
			wait = time.Millisecond
		case <-time.After(wait):
			wait = min(2*wait, 20*time.Millisecond)
		case now := <-look.C:
			if shown := r.raw(); shown != seen {
				seen, still = shown, now.Add(patience)
			}
			if now.After(still) || now.After(limit) {
				r.t.Fatalf("never: %s\n%s\ncalls %v", what, r.text(), r.s.all())
			}
		}
	}
}

// says is whether the view has text, maybe in several rows.
func (r *rig) says(text string) bool {
	view := r.text()
	var words []string
	for _, f := range strings.Fields(view) {
		if f != "│" {
			words = append(words, f)
		}
	}
	return strings.Contains(view, text) || strings.Contains(strings.Join(words, " "), text)
}

func (r *rig) shows(text ...string) {
	r.t.Helper()
	for _, s := range text {
		r.until("shows "+s, func() bool { return r.says(s) })
	}
}

func (r *rig) hides(text string) {
	r.t.Helper()
	r.until("hides "+text, func() bool { return !r.says(text) })
}

func press(name string) tea.KeyPressMsg {
	switch name {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "shift+tab":
		return tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}
	case "shift+up":
		return tea.KeyPressMsg{Code: tea.KeyUp, Mod: tea.ModShift}
	case "shift+down":
		return tea.KeyPressMsg{Code: tea.KeyDown, Mod: tea.ModShift}
	case "pgup":
		return tea.KeyPressMsg{Code: tea.KeyPgUp}
	case "pgdown":
		return tea.KeyPressMsg{Code: tea.KeyPgDown}
	case "home":
		return tea.KeyPressMsg{Code: tea.KeyHome}
	case "end":
		return tea.KeyPressMsg{Code: tea.KeyEnd}
	case "ctrl+end":
		return tea.KeyPressMsg{Code: tea.KeyEnd, Mod: tea.ModCtrl}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "delete":
		return tea.KeyPressMsg{Code: tea.KeyDelete}
	}
	if c, ok := strings.CutPrefix(name, "ctrl+"); ok {
		return tea.KeyPressMsg{Code: rune(c[0]), Mod: tea.ModCtrl}
	}
	c, _ := utf8.DecodeRuneInString(name)
	return tea.KeyPressMsg{Code: c, Text: name}
}

func (r *rig) keys(names ...string) {
	for _, n := range names {
		r.send(press(n))
	}
}

// leaves goes from any tab to the summary.
func (r *rig) leaves() { r.keys("shift+tab", "1") }

func (r *rig) types(text string) {
	for _, c := range text {
		r.keys(string(c))
	}
}

// steady is whatever turn the spinner is in as the first one.
var steady = strings.NewReplacer("◓", "◐", "◑", "◐", "◒", "◐")

func (r *rig) raw() string { return steady.Replace(r.m.View().Content) }
func (r *rig) text() string {
	text := ansi.Strip(r.raw())
	for _, word := range strings.Fields(text) {
		if strings.HasPrefix(word, "tui.") || strings.HasPrefix(word, "cli.") {
			r.t.Errorf("without its text: %s", word)
		}
	}
	return text
}

// find returns the first place where text is.
func (r *rig) find(text string) (x, y int) {
	r.t.Helper()
	for y, l := range strings.Split(r.text(), "\n") {
		if before, _, ok := strings.Cut(l, text); ok {
			return ansi.StringWidth(before), y
		}
	}
	r.t.Fatalf("no %q in\n%s", text, r.text())
	return 0, 0
}

func (r *rig) down(x, y int) { r.send(tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft}) }
func (r *rig) move(x, y int) { r.send(tea.MouseMotionMsg{X: x, Y: y, Button: tea.MouseLeft}) }
func (r *rig) up(x, y int)   { r.send(tea.MouseReleaseMsg{X: x, Y: y, Button: tea.MouseLeft}) }

// click presses the left button on the first place where text is, and releases it.
func (r *rig) click(text string) {
	r.t.Helper()
	x, y := r.find(text)
	r.down(x, y)
	r.up(x, y)
}

// fits fails if the view is bigger than the terminal.
func (r *rig) fits(w, h int) {
	r.t.Helper()
	lines := strings.Split(r.text(), "\n")
	if len(lines) > max(h, 1) {
		r.t.Errorf("%d lines in %dx%d", len(lines), w, h)
	}
	for _, l := range lines {
		if ansi.StringWidth(l) > w || ansi.StringWidthWc(l) > w {
			r.t.Errorf("too wide for %dx%d: %q", w, h, l)
		}
	}
}

func info(format string, args ...any) string {
	return "[18:41:07] [Server thread/INFO]: " + fmt.Sprintf(format, args...)
}

func numbered(from, to int) (lines []string) {
	for i := from; i < to; i++ {
		lines = append(lines, info("line %06d.", i))
	}
	return lines
}

func event(ago time.Duration, user, action, detail string) state.Event {
	return state.Event{At: time.Now().Add(-ago), User: user, Action: action, Detail: detail}
}

// act does f to the model as a key or a click would, and then what the model does after
// each of them.
func (r *rig) act(f func(*model) tea.Cmd) {
	cmd := f(r.m)
	_, after := r.m.Update(nil)
	r.run(tea.Batch(cmd, after))
}

// ask is what the menu of the server does with Start, Restart and Stop, or, if it cannot,
// with what it offers instead: no key does it straight away. name is start, stop or
// restart. As with a key, nothing happens under a pop-up.
func (r *rig) ask(name string) {
	r.t.Helper()
	r.act(func(m *model) tea.Cmd {
		if m.popup != nil || m.leaving || m.screen == onboarding {
			return nil
		}
		switch o := m.offer(); {
		case name == "start": // as a Start that was offered a moment ago
			return m.do(askStart)
		case name == "stop" && o.stop, name == "restart" && o.restart:
			return m.open(newConfirm(m, name))
		case name != "start" && o.follow:
			return m.openFollow()
		}
		return nil
	})
}
