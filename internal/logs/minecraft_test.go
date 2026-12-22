// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// patience is how long to wait for something that must happen.
const patience = 30 * time.Second

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// minecraft writes logs as the game does: see DefaultRolloverStrategy and
// RollingFileManager in Log4j 2.26, with the log4j2.xml of Minecraft 26.3.
type minecraft struct {
	t     *testing.T
	dir   string // of the server
	logs  string
	f     *os.File
	day   int
	index int // of the last rotation of the day
	count int
	all   []string // every line written
	sizes []int    // how many lines each rotated file of the day has
	last  int      // and latest.log
	gone  int      // how many lines were deleted, all of them the first ones
}

func newMinecraft(t *testing.T) *minecraft {
	t.Helper()
	dir := t.TempDir()
	m := &minecraft{t: t, dir: dir, logs: filepath.Join(dir, folderName), day: 1}
	must(t, os.Mkdir(m.logs, 0o755))
	m.create()
	t.Cleanup(func() { m.f.Close() })
	return m
}

func (m *minecraft) path(name string) string { return filepath.Join(m.logs, name) }

func (m *minecraft) create() {
	f, err := os.OpenFile(m.path(latestLog), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	must(m.t, err)
	m.f = f
}

func (m *minecraft) write(text string) {
	_, err := m.f.WriteString(text)
	must(m.t, err)
}

// line writes lines that can be repeated.
func (m *minecraft) line(lines ...string) {
	m.all = append(m.all, lines...)
	m.last += len(lines)
	m.write(strings.Join(lines, "\n") + "\n")
}

// say writes n lines, each one different.
func (m *minecraft) say(n int) {
	var b strings.Builder
	for range n {
		m.count++
		line := fmt.Sprintf("[12:00:00] [Server thread/INFO]: line %d", m.count)
		m.all = append(m.all, line)
		b.WriteString(line + "\n")
	}
	m.write(b.String())
}

func (m *minecraft) rotated(index int) string {
	return m.path(fmt.Sprintf("2026-12-%02d-%d.log", m.day, index))
}

func compressed(t *testing.T, data []byte) []byte {
	t.Helper()
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	_, err := z.Write(data)
	must(t, err)
	must(t, z.Close())
	return b.Bytes()
}

// rotation returns everything that a rotation does, one change at a time.
func (m *minecraft) rotation() []func() {
	var steps []func()
	step := func(f func() error) { steps = append(steps, func() { m.t.Helper(); must(m.t, f()) }) }
	if m.index == 7 { // the default limit: they are renumbered
		step(func() error {
			m.gone += m.sizes[0]
			m.sizes = m.sizes[1:]
			return os.Remove(m.rotated(1) + ".gz")
		})
		for i := 2; i <= 7; i++ {
			step(func() error { return os.Rename(m.rotated(i)+".gz", m.rotated(i-1)+".gz") })
		}
	} else {
		m.index++
	}
	name := m.rotated(m.index)
	var data []byte
	step(func() (err error) {
		if err := m.f.Close(); err != nil {
			return err
		}
		if data, err = os.ReadFile(m.path(latestLog)); err != nil {
			return err
		}
		if len(data) == 0 { // an empty one is deleted
			m.index--
			return os.Remove(m.path(latestLog))
		}
		m.sizes, m.last = append(m.sizes, m.last), 0
		return os.Rename(m.path(latestLog), name)
	})
	step(func() error { m.create(); return nil })
	half := func(from, to int) func() error {
		return func() error {
			if len(data) == 0 {
				return nil
			}
			z := compressed(m.t, data)
			f, err := os.OpenFile(name+".gz", os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
			if err != nil {
				return err
			}
			defer f.Close()
			_, err = f.Write(z[len(z)*from/2 : len(z)*to/2])
			return err
		}
	}
	step(half(0, 0))
	step(half(0, 1))
	step(half(1, 2))
	step(func() error {
		if len(data) == 0 {
			return nil
		}
		return os.Remove(name)
	})
	return steps
}

func (m *minecraft) rotate() {
	m.t.Helper()
	for _, step := range m.rotation() {
		step()
	}
}

func (m *minecraft) midnight() {
	m.rotate()
	m.day++
	m.index, m.sizes = 0, nil
}

// put writes a rotated file, compressed if its name says so.
func (m *minecraft) put(name, content string) {
	m.t.Helper()
	data := []byte(content)
	if strings.HasSuffix(name, ".gz") {
		data = compressed(m.t, data)
	}
	must(m.t, os.WriteFile(m.path(name), data, 0o644))
}

func texts(ls []Line) []string {
	out := make([]string, len(ls))
	for i, l := range ls {
		out[i] = l.Text
	}
	return out
}

// back reads all the pages before c. between, if set, runs before each one.
func (m *minecraft) back(c *Cursor, limit int, between func()) []Line {
	m.t.Helper()
	var all []Line
	for first := true; first || c != nil; first = false {
		if between != nil {
			between()
		}
		p, err := Before(m.t.Context(), m.dir, c, limit)
		must(m.t, err)
		if len(p.Lines) > limit || len(p.Lines) == 0 && p.Prev != nil {
			m.t.Fatalf("%d lines with limit %d, prev %v", len(p.Lines), limit, p.Prev)
		}
		all = append(p.Lines, all...)
		c = p.Prev
	}
	return all
}
