// SPDX-License-Identifier: GPL-3.0-only

package testutil

import (
	"os"
	"testing"
)

// NotAsRoot fails as root, which ignores file permissions and which the service refuses.
// It never skips: the test would seem to pass with its checks unmade.
func NotAsRoot(t testing.TB) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Fatal("this test needs an account that is not root; make test-linux uses one")
	}
}
