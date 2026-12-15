package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"

	"github.com/Canario0/minecraft-server/internal/complete"
	"github.com/Canario0/minecraft-server/internal/fsutil"
	"github.com/Canario0/minecraft-server/internal/instance"
	"github.com/Canario0/minecraft-server/internal/supervisor"
)

// learning is what the service knows of the commands of the game, which it learns from
// the game itself once for each version. Minecraft does not wait for it, and if it
// cannot be learnt there is only no completion.
type learning struct {
	mu      sync.Mutex
	data    *complete.Data // the last one read or learnt; nil if none
	cancel  context.CancelFunc
	done    chan struct{} // closed when the generator in progress ends; nil if none
	starts  int           // generators started by this service
	stopped bool          // no other may start
	// unreadable is a cache that could be neither read nor removed, so as not to say it
	// again.
	unreadable string
}

// started is how many generators this service has started.
func (l *learning) started() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.starts
}

// completionDir is where the commands of each version are, out of the server folder,
// which is not the service's own.
func (d *daemon) completionDir() string { return filepath.Join(d.p.StateDir, "completion") }

// reportsWork is where the generator works. What is there belongs to no one once the
// service begins.
func (d *daemon) reportsWork() string { return filepath.Join(d.completionDir(), ".reports") }

func (d *daemon) completionPath(game string) string {
	return filepath.Join(d.completionDir(), game+".json")
}

// Completion returns what completes the commands of the installed game, or nil.
func (d *daemon) Completion() *complete.Data {
	m, err := instance.ReadManifest(d.p.ServerDir)
	if err != nil {
		return nil
	}
	path := d.completionPath(m.GameVersion)
	l := &d.learning
	l.mu.Lock()
	if data := l.data; data != nil && data.Game == m.GameVersion {
		l.mu.Unlock()
		return data
	}
	data, err := readCompletion(path)
	removed := false
	switch {
	case err == nil:
		l.data = data
	case errors.Is(err, os.ErrNotExist) || l.unreadable == path:
	default:
		// Removed, it is learnt again, and the log does not say this on every request.
		d.log.Printf("cannot read the commands of Minecraft %s, so they are learnt again: %v", m.GameVersion, err)
		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			d.log.Printf("cannot remove %s: %v", path, err)
			l.unreadable = path
		} else {
			removed = true
		}
	}
	l.mu.Unlock()
	if removed && d.sup.Snapshot().Phase == supervisor.Running {
		d.learnCommands() // if it is not running, at its next start
	}
	return data
}

func readCompletion(path string) (*complete.Data, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var data complete.Data
	if err := json.Unmarshal(raw, &data); err != nil {
		return nil, err
	}
	if data.Root == nil {
		return nil, errors.New("it has no commands")
	}
	if data.Format != complete.Format {
		return nil, errors.New("an older mcsctl kept it, and it completes less")
	}
	return &data, nil
}

// learnCommands learns the commands of the installed game in the background, unless they
// are known or are being learnt. Minecraft must have started: the generator uses the
// jar that it extracted.
func (d *daemon) learnCommands() {
	m, err := instance.ReadManifest(d.p.ServerDir)
	if err != nil {
		return
	}
	path := d.completionPath(m.GameVersion)
	if _, err := os.Stat(path); err == nil {
		return
	}
	l := &d.learning
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.done != nil || l.stopped || d.ops.base.Err() != nil {
		return
	}
	free := d.o.freeMemory
	if free == nil {
		free = freeMemory
	}
	if n, known := free(); known && n < complete.Memory {
		// Java could push Minecraft out of memory, or the system into swap.
		d.log.Printf("not learning the commands of Minecraft %s now: %d MiB of memory are free and it needs %d MiB; it tries again when Minecraft starts again",
			m.GameVersion, n>>20, complete.Memory>>20)
		return
	}
	ctx, cancel := context.WithCancel(d.ops.base) // it ends when the service does
	done := make(chan struct{})
	l.cancel, l.done = cancel, done
	l.starts++
	d.background("learning the commands", func() {
		defer func() {
			cancel()
			l.mu.Lock()
			l.cancel, l.done = nil, nil
			l.mu.Unlock()
			close(done)
		}()
		if err := d.learn(ctx, m, path); err != nil && ctx.Err() == nil {
			d.log.Printf("cannot learn the commands of Minecraft %s: %v", m.GameVersion, err)
		}
	})
}

func (d *daemon) learn(ctx context.Context, m instance.Manifest, path string) error {
	java, err := supervisor.FindJava(m.JavaMajor)
	if err != nil {
		return err
	}
	reports, err := complete.Generate(ctx, java, instance.GameJar(d.p.ServerDir, m), d.reportsWork())
	if err != nil {
		return err
	}
	data, err := complete.Parse(m.GameVersion, reports.Commands, reports.Registries, reports.Pack)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(data)
	if err != nil {
		return err
	}
	if err := fsutil.WriteAtomic(path, raw, 0o640); err != nil {
		return err
	}
	d.learning.mu.Lock()
	d.learning.data = data
	d.learning.mu.Unlock()
	d.log.Printf("learnt the commands of Minecraft %s", m.GameVersion)
	return nil
}

// stopLearning ends the generator in progress, if there is one, and returns when it
// has ended. No other starts until learnAgain.
func (d *daemon) stopLearning() {
	l := &d.learning
	l.mu.Lock()
	l.stopped = true
	cancel, done := l.cancel, l.done
	l.mu.Unlock()
	if done != nil {
		cancel()
		<-done
	}
}

// learnAgain undoes stopLearning, and starts the generator again if Minecraft runs.
func (d *daemon) learnAgain() {
	d.learning.mu.Lock()
	d.learning.stopped = false
	d.learning.mu.Unlock()
	if d.sup.Snapshot().Phase == supervisor.Running {
		d.learnCommands()
	}
}

// forgetReports removes what a generator left, if the service ended while it ran.
func (d *daemon) forgetReports() {
	if err := os.RemoveAll(d.reportsWork()); err != nil {
		d.log.Printf("cannot remove %s: %v", d.reportsWork(), err)
	}
}
