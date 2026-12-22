// SPDX-License-Identifier: GPL-3.0-only

package logs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// RemoveRotated deletes the regular files named *.log.gz right in server's logs folder that
// were last changed before cut, and says how many and their bytes. It follows no link, and
// goes on after a file that it cannot remove.
func RemoveRotated(server string, cut time.Time) (files int, bytes int64, err error) {
	dir := filepath.Join(server, folderName)
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return 0, 0, nil
	}
	if err != nil {
		return 0, 0, &os.PathError{Op: "open", Path: dir, Err: err}
	}
	f := os.NewFile(uintptr(fd), dir)
	defer f.Close()
	names, err := f.Readdirnames(-1)
	var errs []error
	if err != nil {
		errs = append(errs, err)
	}
	for _, name := range names {
		if !strings.HasSuffix(name, ".log.gz") {
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			errs = append(errs, &os.PathError{Op: "lstat", Path: filepath.Join(dir, name), Err: err})
			continue
		}
		if st.Mode&unix.S_IFMT != unix.S_IFREG || !time.Unix(st.Mtim.Unix()).Before(cut) {
			continue
		}
		if err := unix.Unlinkat(fd, name, 0); err != nil { // 0: never a folder
			errs = append(errs, &os.PathError{Op: "remove", Path: filepath.Join(dir, name), Err: err})
			continue
		}
		files, bytes = files+1, bytes+st.Size
	}
	return files, bytes, errors.Join(errs...)
}
