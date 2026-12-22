// SPDX-License-Identifier: GPL-3.0-only

package modrinthtest_test

import (
	"bytes"
	"fmt"
	"testing"

	"github.com/Canario0/minecraft-server/internal/mods/modrinthtest"
)

func TestZipIsTheSameEachTime(t *testing.T) {
	files := map[string][]byte{}
	for i := range 20 {
		files[fmt.Sprintf("f%02d", i)] = []byte{byte(i)}
	}
	if !bytes.Equal(modrinthtest.Zip(files), modrinthtest.Zip(files)) {
		t.Error("two jars of the same files differ")
	}
}
