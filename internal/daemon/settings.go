package daemon

import (
	"context"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/paths"
)

const watchRetry = 30 * time.Second

// settings is the configuration in use, which follows the file.
type settings struct {
	mu      sync.Mutex
	store   *config.Store
	cancel  context.CancelFunc       // of the watch on store
	logged  string                   // the last problem that went to the log
	ignored []string                 // the last ignored keys that went to the log
	edit    sync.Mutex               // held while a person changes a file of settings
	pending atomic.Pointer[[]string] // the last list of changes that wait for a restart
}

func (s *settings) get() *config.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store
}

func (s *settings) current() config.Config { return s.get().Current() }

// openSettings reads the configuration now and follows it from then on. It can be
// called again when the file has just been created and cannot wait.
func (d *daemon) openSettings(p paths.Paths) {
	store := config.Open(p.Config, filepath.Join(p.StateDir, "config.last.toml"))
	store.OnReload = func() { d.logProblem(store) }
	d.logProblem(store)
	ctx, cancel := context.WithCancel(d.ops.base)
	s := &d.settings
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.store, s.cancel = store, cancel
	s.mu.Unlock()
	d.background("config", func() {
		for logged := false; ; {
			// It fails while the folder of the file does not exist.
			err := store.Watch(ctx, func(config.Config) {
				d.log.Print("the settings have changed")
				d.lookAtBackups()
			})
			if err != nil && !logged {
				d.log.Printf("cannot follow changes in %s: %v", p.Config, err)
				logged = true
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(watchRetry):
			}
		}
	})
}

// logProblem leaves in the log what is wrong with the settings, and the keys that
// are ignored, if it is not what it last said.
func (d *daemon) logProblem(store *config.Store) {
	problem := ""
	if err := store.Problem(); err != nil {
		problem = english(err)
	}
	ignored := store.Ignored()
	s := &d.settings
	s.mu.Lock()
	changed := problem != s.logged
	newIgnored := !slices.Equal(ignored, s.ignored)
	s.logged, s.ignored = problem, ignored
	s.mu.Unlock()
	switch {
	case !changed:
	case problem == "":
		d.log.Print("the settings are valid again")
	default:
		d.log.Printf("problem with the settings: %s", problem)
	}
	if newIgnored {
		for _, m := range d.ignoredSettings(ignored) {
			d.log.Print(i18n.New("en").M(m))
		}
	}
}

// ignoredSettings says that each of keys in the file of settings is ignored.
func (d *daemon) ignoredSettings(keys []string) []i18n.Message {
	msgs := make([]i18n.Message, len(keys))
	for i, k := range keys {
		msgs[i] = i18n.Message{Key: "config.ignored_setting", Args: []string{k, d.p.Config}}
		if now, ok := config.Retired[k]; ok {
			msgs[i] = i18n.Message{Key: "config.retired_setting", Args: []string{k, d.p.Config, now}}
		}
	}
	return msgs
}

// memory is the heap for the next launch of Java.
func (d *daemon) memory() string {
	if m := d.settings.current().Server.Memory; m != "" {
		return m
	}
	return defaultMemory()
}
