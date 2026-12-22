// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"bufio"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// javaUpdated reports whether the JVM of the Java with that PID has been replaced on
// disk since it started, as an update of the Java package does. That Java goes on with
// the old one until it is restarted. A Java that cannot be looked at has not been.
func (d *daemon) javaUpdated(pid int) bool {
	proc := d.o.proc
	if proc == "" {
		proc = "/proc"
	}
	f, err := os.Open(filepath.Join(proc, strconv.Itoa(pid), "maps"))
	if err != nil {
		return false
	}
	defer f.Close()
	lines := bufio.NewScanner(f)
	for lines.Scan() {
		if strings.HasSuffix(lines.Text(), "/libjvm.so (deleted)") {
			return true
		}
	}
	return false
}
