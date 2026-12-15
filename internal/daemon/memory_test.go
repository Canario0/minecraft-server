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
