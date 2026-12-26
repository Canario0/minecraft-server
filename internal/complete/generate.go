// SPDX-License-Identifier: GPL-3.0-only

package complete

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Canario0/minecraft-server/internal/fsutil"
)

const (
	// generateLimit is how long the generator has. It takes a few seconds.
	generateLimit = 2 * time.Minute
	// maxSaid is how much of what the generator says is kept for an error.
	maxSaid = 4 << 10
	// Memory is the most that the generator should need: its heap of 512 MiB and the
	// rest of the JVM, with some room. Less free than this, and it should not run.
	Memory = 1 << 30
	// MaxSize is far more than a report, or what is kept of them, takes.
	MaxSize = 64 << 20
)

// javaOptions make the generator light. Its heap is capped, one thread collects the
// garbage, and only the quick compiler runs: it works for a few seconds, and must not
// take the memory that Minecraft needs.
var javaOptions = []string{"-Xmx512M", "-XX:+UseSerialGC", "-XX:TieredStopAtLevel=1"}

// Reports are what Generate learns of a version of the game: what Parse takes.
type Reports struct {
	Commands, Registries []byte
	// Pack has the ids of the registries that are data of the game, such as its
	// enchantments or dimensions, in the form of Registries. It is nil if they could not
	// be read.
	Pack []byte
}

// Generate runs Minecraft's report generator with java on jar, in a folder of its
// own under work, and returns its commands.json and registries.json, and the ids that
// the commands use from the data in the game jar that it extracts. It leaves nothing
// in work, and runs with less priority than anything else, so that a server that
// is playing does not notice it.
func Generate(ctx context.Context, java, jar, work string) (Reports, error) {
	if err := os.MkdirAll(work, 0o750); err != nil {
		return Reports{}, err
	}
	dir, err := os.MkdirTemp(work, "reports-")
	if err != nil {
		return Reports{}, err
	}
	defer os.RemoveAll(dir)
	ctx, cancel := context.WithTimeout(ctx, generateLimit)
	defer cancel()

	args := append(slices.Clone(javaOptions), "-DbundlerMainClass=net.minecraft.data.Main", "-jar", jar, "--reports", "--output", filepath.Join(dir, "out"))
	name := java
	// Before Java starts, so that all of its threads get it. nice adds to what this
	// process has, which need not be 0.
	if nice, err := exec.LookPath("nice"); err == nil {
		if own := niceness(); own < 19 {
			name, args = nice, append([]string{"-n", strconv.Itoa(19 - own), java}, args...)
		}
	}
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir // the jar extracts its libraries there
	said := &tail{max: maxSaid}
	cmd.Stdout, cmd.Stderr = said, said
	cmd.WaitDelay = 5 * time.Second
	err = cmd.Start()
	if err == nil {
		// If memory runs out, it goes before Minecraft. Java takes some time to use much.
		firstToKill(cmd.Process.Pid)
		err = cmd.Wait()
	}
	if err != nil {
		if ctx.Err() != nil {
			return Reports{}, ctx.Err()
		}
		return Reports{}, fmt.Errorf("%w: %s", err, said.lastLine())
	}
	var r Reports
	reports := filepath.Join(dir, "out", "reports")
	if r.Commands, err = fsutil.ReadRegular(filepath.Join(reports, "commands.json"), MaxSize); err != nil {
		return Reports{}, err
	}
	if r.Registries, err = fsutil.ReadRegular(filepath.Join(reports, "registries.json"), MaxSize); err != nil {
		return Reports{}, err
	}
	// The bundler extracts the game in versions; a jar of before has it in itself.
	jars, _ := filepath.Glob(filepath.Join(dir, "versions", "*", "*.jar"))
	if len(jars) == 0 {
		jars = []string{jar}
	}
	r.Pack = readPack(jars[0], wanted(r.Commands, r.Registries))
	return r, nil
}

// tail keeps the end of what is written to it.
type tail struct {
	mu  sync.Mutex
	max int
	b   []byte
}

func (t *tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.b = append(t.b, p...)
	if over := len(t.b) - t.max; over > 0 {
		t.b = t.b[over:]
	}
	return len(p), nil
}

// lastLine is the last line that says something, or "".
func (t *tail) lastLine() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	lines := bytes.Split(bytes.TrimSpace(t.b), []byte("\n"))
	return strings.TrimSpace(string(lines[len(lines)-1]))
}
