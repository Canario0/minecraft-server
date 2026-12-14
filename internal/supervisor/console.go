package supervisor

import (
	"bufio"
	"bytes"
	"errors"
	"io"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	maxLine     = 64 << 10 // longer lines are cut
	sendTimeout = 2 * time.Second
)

// console splits Java's output into lines. It keeps nothing but the line being
// read.
type console struct {
	r       *bufio.Reader
	cut     bool   // in the middle of a line that was already passed on, cut
	pending []byte // after read returns, the start of a line that has not ended
}

func newConsole(r io.Reader) *console {
	return &console{r: bufio.NewReaderSize(r, maxLine)}
}

// read calls emit with every line until reading fails, and returns the error,
// nil at the end of the output. If it was interrupted by a deadline, the rest
// is in pending.
func (c *console) read(emit func(string)) error {
	for {
		chunk, err := c.r.ReadSlice('\n')
		switch {
		case err == nil || err == bufio.ErrBufferFull:
			if !c.cut {
				emit(string(bytes.TrimRight(chunk, "\r\n")))
			}
			c.cut = err != nil
		case err == io.EOF:
			if len(chunk) > 0 && !c.cut {
				emit(string(bytes.TrimRight(chunk, "\r\n")))
			}
			return nil
		default:
			if !c.cut {
				c.pending = bytes.Clone(chunk)
			}
			return err
		}
	}
}

// input is Java's console, in the other direction.
type input struct {
	f      *os.File
	mu     sync.Mutex
	unsent []byte // rest of a line whose start is already in the pipe
}

// send writes a line. If Java does not read, it gives up after sendTimeout with
// ErrNotReading, which is ErrNotSent if nothing of the line was written. The rest of
// a line that got halfway goes before the next one, because otherwise both would
// become a single command.
func (in *input) send(line string) error {
	deadline := time.Now().Add(sendTimeout) // includes waiting for other senders
	in.mu.Lock()
	defer in.mu.Unlock()
	if err := in.f.SetWriteDeadline(deadline); err != nil {
		return ErrNotRunning
	}
	before := len(in.unsent)
	data := append(in.unsent, line+"\n"...)
	n, err := in.f.Write(data)
	switch {
	case err == nil:
		in.unsent = nil
	case n <= before:
		in.unsent = data[n:before]
	default:
		in.unsent = data[n:]
	}
	if errors.Is(err, os.ErrDeadlineExceeded) {
		if n <= before {
			return ErrNotSent
		}
		return ErrNotReading
	}
	if err != nil { // closed, by us or by Java
		return ErrNotRunning
	}
	return nil
}

// Subscribe returns the lines that Java writes from now on. A subscriber that
// does not keep up loses lines. cancel closes the channel.
func (s *Supervisor) Subscribe() (lines <-chan string, cancel func()) {
	ch := make(chan string, 256)
	s.subMu.Lock()
	defer s.subMu.Unlock()
	s.subs[ch] = struct{}{}
	return ch, func() {
		s.subMu.Lock()
		defer s.subMu.Unlock()
		if _, ok := s.subs[ch]; ok {
			delete(s.subs, ch)
			close(ch)
		}
	}
}

func (s *Supervisor) broadcast(line string) {
	s.subMu.Lock()
	defer s.subMu.Unlock()
	for ch := range s.subs {
		select {
		case ch <- line:
		default:
		}
	}
}

// Send writes a command to the console of Minecraft, also while it starts: it
// runs the command when it is ready. It does not wait for an answer.
func (s *Supervisor) Send(line string) error {
	if strings.ContainsAny(line, "\r\n") {
		return ErrMultiline
	}
	s.mu.Lock()
	p := s.proc
	s.mu.Unlock()
	if p == nil {
		return ErrNotRunning
	}
	return p.stdin.send(line)
}
