// SPDX-License-Identifier: GPL-3.0-only

package daemon

import (
	"os"
	"path/filepath"
	"testing"
)

// A fake /sys/fs/cgroup: each file is a path under it and what it says.
func cgroupTree(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		p := filepath.Join(root, name)
		must(t, os.MkdirAll(filepath.Dir(p), 0o755))
		must(t, os.WriteFile(p, []byte(text), 0o644))
	}
	return root
}

func TestMemoryOfTheContainer(t *testing.T) {
	t.Parallel()
	const total = 16 << 30
	for _, tt := range []struct {
		name  string
		self  string
		files map[string]string
		want  uint64
	}{
		{"no cgroups", "", nil, total},
		{"v2 without limits", "0::/system.slice/mcsctl.service\n",
			map[string]string{"system.slice/mcsctl.service/memory.max": "max\n", "system.slice/memory.max": "max\n"}, total},
		{"v2 MemoryMax of the unit", "0::/system.slice/mcsctl.service\n",
			map[string]string{"system.slice/mcsctl.service/memory.max": "3221225472\n", "system.slice/memory.max": "max\n"}, 3 << 30},
		{"v2 smaller in a parent", "0::/system.slice/mcsctl.service\n",
			map[string]string{"system.slice/mcsctl.service/memory.max": "max\n", "system.slice/memory.max": "2147483648\n"}, 2 << 30},
		{"v2 the smallest of all", "0::/a/b/c\n",
			map[string]string{"a/b/c/memory.max": "5368709120\n", "a/b/memory.max": "3221225472\n", "a/memory.max": "4294967296\n"}, 3 << 30},
		{"v2 in a container", "0::/\n", map[string]string{"memory.max": "3221225472\n"}, 3 << 30},
		{"v2 hybrid", "0::/x\n", map[string]string{"unified/x/memory.max": "3221225472\n"}, 3 << 30},
		{"limit above the machine", "0::/\n", map[string]string{"memory.max": "68719476736\n"}, total},
		{"v1", "12:memory:/docker/abc\n5:cpu,cpuacct:/docker/abc\n",
			map[string]string{"memory/docker/abc/memory.limit_in_bytes": "3221225472\n", "memory/docker/memory.limit_in_bytes": "9223372036854771712\n"}, 3 << 30},
		{"v1 path of another namespace", "12:memory:/docker/abc\n",
			map[string]string{"memory/memory.limit_in_bytes": "2147483648\n"}, 2 << 30},
		{"v1 joined with other controllers", "4:cpu,memory:/m\n",
			map[string]string{"memory/m/memory.limit_in_bytes": "2147483648\n"}, 2 << 30},
		{"v1 and v2 together", "0::/x\n7:memory:/y\n",
			map[string]string{"unified/x/memory.max": "4294967296\n", "memory/y/memory.limit_in_bytes": "3221225472\n"}, 3 << 30},
		{"what cannot be read is left out", "0::/x\n9:memory:/y\nnonsense\n",
			map[string]string{"x/memory.max": "lots\n", "memory/y/memory.limit_in_bytes": "\n", "memory.max": "0\n"}, total},
		{"never out of the folder", "0::/../../../outside\n",
			map[string]string{"outside/memory.max": "1073741824\n"}, 1 << 30},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := cgroupTree(t, tt.files)
			if got := limitedMemory(total, root, tt.self); got != tt.want {
				t.Errorf("%d, want %d", got, tt.want)
			}
		})
	}
}

func TestFreeMemory(t *testing.T) {
	t.Parallel()
	const meminfo = "MemTotal:       16000000 kB\nMemFree:          200000 kB\nMemAvailable:    4194304 kB\nBuffers:  1 kB\n"
	for _, tt := range []struct {
		name    string
		meminfo string
		self    string
		files   map[string]string
		want    uint64
		known   bool
	}{
		{"nothing known", "", "", nil, 0, false},
		{"MemAvailable", meminfo, "", nil, 4 << 30, true},
		{"without MemAvailable", "MemTotal: 1 kB\n", "", nil, 0, false},
		{"broken", "MemAvailable: lots kB\n", "", nil, 0, false},
		{"another unit", "MemAvailable: 4194304 MB\n", "", nil, 0, false},
		{"without a unit", "MemAvailable: 4194304\n", "", nil, 0, false},
		{"more than fits", "MemAvailable: 18014398509481984 kB\n", "", nil, 0, false},
		{"not of version 2", meminfo, "1::/u\n0:memory:/u\n0\n", map[string]string{"u/memory.max": "100\n", "u/memory.current": "1\n"}, 4 << 30, true},
		{"a use that is not known", meminfo, "0::/u\n", map[string]string{"u/memory.max": "100\n"}, 4 << 30, true},
		{"a limit of zero", meminfo, "0::/u\n", map[string]string{"u/memory.max": "0\n", "u/memory.current": "0\n"}, 4 << 30, true},
		{"room left in the unit", meminfo, "0::/system.slice/mcsctl.service\n", map[string]string{
			"system.slice/mcsctl.service/memory.max": "3221225472\n", "system.slice/mcsctl.service/memory.current": "2684354560\n",
		}, 512 << 20, true},
		{"less room in a parent", meminfo, "0::/a/b\n", map[string]string{
			"a/b/memory.max": "max\n", "a/b/memory.current": "1\n",
			"a/memory.max": "2147483648\n", "a/memory.current": "1879048192\n",
		}, 256 << 20, true},
		{"the unit over its limit", meminfo, "0::/u\n", map[string]string{"u/memory.max": "100\n", "u/memory.current": "200\n"}, 0, true},
		{"the machine has less than the unit", "MemAvailable: 1024 kB\n", "0::/u\n", map[string]string{
			"u/memory.max": "3221225472\n", "u/memory.current": "1\n",
		}, 1 << 20, true},
		{"only the cgroup", "", "0::/u\n", map[string]string{"u/memory.max": "3221225472\n", "u/memory.current": "2147483648\n"}, 1 << 30, true},
		{"never out of the folder", "", "0::/../../x\n", map[string]string{"x/memory.max": "2048\n", "x/memory.current": "1024\n"}, 1024, true},
		// The cache of files that has not been used lately is given back before the limit,
		// as in a container whose tests have read many files.
		{"the cache of files is room", meminfo, "0::/u\n", map[string]string{
			"u/memory.max": "3221225472\n", "u/memory.current": "2684354560\n",
			"u/memory.stat": "anon 1073741824\nfile 1610612736\nactive_file 536870912\ninactive_file 1073741824\n",
		}, 1536 << 20, true},
		{"the cache in a parent", meminfo, "0::/a/b\n", map[string]string{
			"a/b/memory.max": "max\n", "a/b/memory.current": "1\n",
			"a/memory.max": "2147483648\n", "a/memory.current": "1879048192\n", "a/memory.stat": "inactive_file 805306368\n",
		}, 1024 << 20, true},
		{"more cache than counted", "", "0::/u\n", map[string]string{
			"u/memory.max": "2048\n", "u/memory.current": "1024\n", "u/memory.stat": "inactive_file 4096\n",
		}, 2048, true},
		{"a broken stat", "", "0::/u\n", map[string]string{
			"u/memory.max": "2048\n", "u/memory.current": "1024\n", "u/memory.stat": "inactive_file lots\n",
		}, 1024, true},
		{"a stat without inactive_file", "", "0::/u\n", map[string]string{
			"u/memory.max": "2048\n", "u/memory.current": "1024\n", "u/memory.stat": "anon 1\nfile 2\n",
		}, 1024, true},
		// What is still to be written cannot be taken back at once.
		{"the cache still to be written", "", "0::/u\n", map[string]string{
			"u/memory.max": "4096\n", "u/memory.current": "3072\n",
			"u/memory.stat": "inactive_file 2048\nfile_dirty 512\nfile_writeback 256\n",
		}, 4096 - (3072 - (2048 - 768)), true},
		{"more still to be written than inactive", "", "0::/u\n", map[string]string{
			"u/memory.max": "4096\n", "u/memory.current": "3072\n",
			"u/memory.stat": "inactive_file 100\nfile_dirty 512\n",
		}, 4096 - 3072, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root := cgroupTree(t, tt.files)
			if got, known := freeMemoryIn(tt.meminfo, root, tt.self); got != tt.want || known != tt.known {
				t.Errorf("%d %v, want %d %v", got, known, tt.want, tt.known)
			}
		})
	}
}
