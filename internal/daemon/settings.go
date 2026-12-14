package daemon

import (
	"context"
	"path/filepath"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/config"
	"github.com/Canario0/minecraft-server/internal/paths"
)

const watchRetry = 30 * time.Second

// settings is the configuration in use, which follows the file.
type settings struct {
	mu     sync.Mutex
	store  *config.Store
	cancel context.CancelFunc // of the watch on store
}

func (s *settings) get() *config.Store {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.store
}

func (s *settings) current() config.Config { return s.get().Current() }

// openSettings reads the configuration now and follows it from then on. It can be
// called again when the file has just been created and cannot wait.
func (d *daemon) openSettings(p paths.Paths) error {
	store, err := config.Open(p.Config, filepath.Join(p.StateDir, "config.last.toml"))
	if err != nil {
		return cannotUse(p.Config, err)
	}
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
			err := store.Watch(ctx, func(config.Config) { d.log.Print("the settings have changed") })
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
	return nil
}

// memory is the heap for the next launch of Java.
func (d *daemon) memory() string {
	if m := d.settings.current().Server.Memory; m != "" {
		return m
	}
	return defaultMemory()
}
