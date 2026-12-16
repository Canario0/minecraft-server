package testutil

import (
	"os"
	"testing"
)

// NotAsRoot fails as root, which the service refuses. It does not skip the test, because
// then all would seem well with the most important things unchecked.
func NotAsRoot(t testing.TB) {
	t.Helper()
	if os.Getuid() == 0 {
		t.Fatal("this test needs an account that is not root; make test-linux uses one")
	}
}
