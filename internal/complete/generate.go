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
)

const (
	// generateLimit is how long the generator has. It takes a few seconds.
	generateLimit = 2 * time.Minute
	// maxSaid is how much of what the generator says is kept for an error.
	maxSaid = 4 << 10
	// Memory is the most that the generator should need: its heap of 512 MiB and the
	// rest of the JVM, with some room. Less free than this, and it should not run.
	Memory = 1 << 30
)

// javaOptions make the generator light. Its heap is capped, one thread collects the
// garbage, and only the quick compiler runs: it works for a few seconds, and must not
// take the memory that Minecraft needs.
var javaOptions = []string{"-Xmx512M", "-XX:+UseSerialGC", "-XX:TieredStopAtLevel=1"}

// Generate runs Minecraft's report generator with java on jar, in a folder of its
// own under work, and returns commands.json and registries.json. It leaves nothing
// in work, and runs with less priority than anything else, so that a server that
// is playing does not notice it.
func Generate(ctx context.Context, java, jar, work string) (commands, registries []byte, err error) {
	if err := os.MkdirAll(work, 0o750); err != nil {
		return nil, nil, err
	}
	dir, err := os.MkdirTemp(work, "reports-")
	if err != nil {
		return nil, nil, err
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
			return nil, nil, ctx.Err()
		}
		return nil, nil, fmt.Errorf("%w: %s", err, said.lastLine())
	}
	reports := filepath.Join(dir, "out", "reports")
	if commands, err = os.ReadFile(filepath.Join(reports, "commands.json")); err != nil {
		return nil, nil, err
	}
	if registries, err = os.ReadFile(filepath.Join(reports, "registries.json")); err != nil {
		return nil, nil, err
	}
	return commands, registries, nil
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
