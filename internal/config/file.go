package config

import (
	"errors"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/fsutil"
)

// maxFile is the largest settings file that is read.
const maxFile = 1 << 20

// readFile reads the settings at path, which must be a regular file of at most
// maxFile bytes. Whoever can write in its folder may leave something else there,
// and the file is also read by root while the package is installed: a named pipe
// would make the reader wait forever and a link to a device would fill its memory.
// A link is not followed and nothing is read before the kind of the file is known.
// A folder is reported as before, with syscall.EISDIR.
func readFile(path string) ([]byte, error) {
	data, err := fsutil.ReadRegular(path, maxFile)
	switch {
	case errors.Is(err, fsutil.ErrSymlink):
		return nil, problem("config.symlink", path)
	case errors.Is(err, fsutil.ErrNotRegular):
		return nil, problem("config.not_regular", path)
	case errors.Is(err, fsutil.ErrTooBig):
		return nil, tooBig(path)
	}
	return data, err
}

func tooBig(path string) error {
	return problem("config.too_big", path, strconv.Itoa(maxFile>>10)+" KiB")
}
