// SPDX-License-Identifier: GPL-3.0-only

package supervisor

import (
	"slices"
	"sync"

	"github.com/Canario0/minecraft-server/internal/i18n"
	"github.com/Canario0/minecraft-server/internal/mcout"
)

const (
	tailLines = mcout.MaxLines
	tailLine  = 1 << 10 // bytes of a line that are kept
	tailBytes = 64 << 10
)

// tail is the last lines that a Java wrote while it started, after the last of the earlier
// ones that mcout knows.
type tail struct {
	mu    sync.Mutex
	kept  []string
	lines []string
	size  int
}

func (t *tail) add(line string) {
	line = i18n.Clip(line, tailLine)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.lines, t.size = append(t.lines, line), t.size+len(line)
	for len(t.lines) > tailLines || t.size > tailBytes {
		if mcout.Blames(t.lines[0]) {
			t.kept = append(t.kept[max(0, len(t.kept)-mcout.MaxKept+1):], t.lines[0])
		}
		t.lines, t.size = t.lines[1:], t.size-len(t.lines[0])
	}
}

func (t *tail) get() []string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return slices.Concat(t.kept, t.lines)
}

// FailedStart returns the last lines that the last Java of this session, or of the last one,
// wrote if it ended by itself before it was ready; nil if none did, or one was ready after it.
func (s *Supervisor) FailedStart() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.failedTail)
}

// StartOutput returns the last lines that the Java that runs wrote before it was ready; nil
// unless one is.
func (s *Supervisor) StartOutput() []string {
	s.mu.Lock()
	p := s.proc
	ready := p != nil && p.ready
	s.mu.Unlock()
	if !ready {
		return nil
	}
	return p.tail.get()
}
