package backup

import "golang.org/x/sys/unix"

// Margin is what a backup needs free besides what it copies and the reserve: the
// archive of the manifest, the ficha and what the file system takes for itself. It is
// also how often, in bytes written, the free space is looked at again.
const Margin = 64 << 20

// minReserve is the least that Reserve keeps free.
const minReserve = 2 << 30

// Reserve is what a backup leaves free on a disk of total bytes, so that it never fills
// the disk of the machine: a tenth of it, and at least 2 GiB.
func Reserve(total uint64) uint64 { return max(total/10, minReserve) }

// FreeSpace is how many bytes are free in the file system of dir for a process that is
// not root, and its size.
func FreeSpace(dir string) (free, total uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), nil
}
