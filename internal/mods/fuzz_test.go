// SPDX-License-Identifier: GPL-3.0-only

package mods_test

import (
	"runtime"
	"testing"
)

// A descriptor that anyone could have made is read or not, with little memory for its size.
func FuzzDescriptor(f *testing.F) {
	files := []string{"plugin.yml", "paper-plugin.yml", "fabric.mod.json"}
	f.Add(uint8(0), []byte("name: x\ndepend: [&a b, *a, *a]\nprovides: [c]"))
	f.Add(uint8(0), []byte("a: &a [x, x]\nb: &b [*a, *a]\nname: x\ndepend: *b"))
	f.Add(uint8(1), []byte("name: x\ndependencies: {server: {a: {required: false}}}\n<<: {version: 1}"))
	f.Add(uint8(2), []byte(`{"id":"x","depends":{"minecraft":["1","2"]},"jars":[{"file":"a.jar"}]}`))
	f.Fuzz(func(t *testing.T, which uint8, data []byte) {
		if len(data) > 16<<10 {
			return
		}
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		scanned(t, map[string][]byte{files[int(which)%len(files)]: data})
		runtime.ReadMemStats(&after)
		if n := (after.TotalAlloc - before.TotalAlloc) >> 20; n > 64 {
			t.Errorf("%d MB for %d bytes", n, len(data))
		}
	})
}
