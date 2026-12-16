package supervisor

import (
	"bufio"
	"bytes"
	"context"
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

// resumeConsole goes on from where another one was interrupted.
func resumeConsole(r io.Reader, pending []byte, cut bool) *console {
	c := newConsole(io.MultiReader(bytes.NewReader(pending), r))
	c.cut = cut
	return c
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
	held   bool   // nothing can be sent until release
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
	if in.held {
		return ErrHandingOver
	}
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

// hold waits for who is sending, writes the rest of a line that is halfway, and from
// then on refuses to send more. It gives up after sendTimeout or when ctx ends.
func (in *input) hold(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	for !in.mu.TryLock() {
		select {
		case <-ctx.Done():
			return ErrNotReading
		case <-time.After(time.Millisecond):
		}
	}
	defer in.mu.Unlock()
	if len(in.unsent) > 0 {
		deadline, _ := ctx.Deadline()
		in.f.SetWriteDeadline(deadline)
		n, err := in.f.Write(in.unsent)
		in.unsent = in.unsent[n:]
		if errors.Is(err, os.ErrDeadlineExceeded) {
			return ErrNotReading
		}
		// With any other error Java is gone, and nobody will read it.
	}
	in.unsent, in.held = nil, true
	return nil
}

func (in *input) release() {
	in.mu.Lock()
	defer in.mu.Unlock()
	in.held = false
}

// AsLogged returns a line that Java wrote as Minecraft's log has it, so that what
// reads it can follow Minecraft's own lines whatever the loader. Paper's console
// leaves out the thread: while a Paper server runs, its lines get the prefix that
// they have in the log (see FromPaper). Any other line is returned as it is.
func (s *Supervisor) AsLogged(line string) string {
	s.mu.Lock()
	paper := s.proc != nil && s.proc.paper
	s.mu.Unlock()
	if paper {
		return FromPaper(line)
	}
	return line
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
