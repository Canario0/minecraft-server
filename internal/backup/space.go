package backup

import "golang.org/x/sys/unix"

// Margin is needed on top of what is copied, and is how often the free space is checked
// again while writing.
const Margin = 64 << 20

// Reserve is what a backup leaves free so that it never fills the disk (owner's rule).
func Reserve(total uint64) uint64 { return max(total/10, 2<<30) }

// FreeSpace is what a process that is not root may use in the file system of dir.
func FreeSpace(dir string) (free, total uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), nil
}
