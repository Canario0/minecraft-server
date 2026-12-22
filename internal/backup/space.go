// SPDX-License-Identifier: GPL-3.0-only

package backup

import (
	"math"

	"golang.org/x/sys/unix"
)

// Margin is needed on top of what is copied.
const Margin = 64 << 20

// Reserve is what a backup leaves free so that it never fills the disk (owner's rule).
func Reserve(total uint64) uint64 { return max(total/20, 1<<30) }

// maxDeflate is the most that gzip can compress.
const maxDeflate = 1032

// ArchiveSize estimates the archive of content bytes: as much smaller as that of the newest
// usable backup, from, plus a tenth, and never over content; without one, content.
func (s Store) ArchiveSize(content int64) (size int64, from string) {
	var last Info
	err := s.each(func(c Info) error {
		if c.Size > 0 && c.Content > 0 && c.Content/maxDeflate <= c.Size && (last.ID == "" || newer(c, last)) && s.Sized(c.ID) == nil {
			last = c
		}
		return nil
	})
	if err != nil || last.ID == "" {
		return content, ""
	}
	estimate := math.Ceil(float64(content) * float64(last.Size) / float64(last.Content) * 1.1)
	return int64(min(estimate, float64(content))), last.ID
}

// FreeSpace is what a process that is not root may use in the file system of dir.
func FreeSpace(dir string) (free, total uint64, err error) {
	var st unix.Statfs_t
	if err := unix.Statfs(dir, &st); err != nil {
		return 0, 0, err
	}
	return st.Bavail * uint64(st.Bsize), st.Blocks * uint64(st.Bsize), nil
}
