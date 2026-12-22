// SPDX-License-Identifier: GPL-3.0-only

package config

import (
	"errors"
	"strconv"

	"github.com/Canario0/minecraft-server/internal/fsutil"
)

// MaxFile is the largest settings file that is read, and so that is saved. The one
// that mcsctl writes takes about 1 KiB; the requests to the service that carry it take
// at most 64 KiB, with what JSON escapes.
const MaxFile = 32 << 10

// readFile reads the settings at path, which must be a regular file of at most
// MaxFile bytes. Whoever can write in its folder may leave something else there,
// and the file is also read by root while the package is installed: a named pipe
// would make the reader wait forever and a link to a device would fill its memory.
// A link is not followed and nothing is read before the kind of the file is known.
// A folder is reported as before, with syscall.EISDIR.
func readFile(path string) ([]byte, error) {
	data, err := fsutil.ReadRegular(path, MaxFile)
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
	return problem("config.too_big", path, strconv.Itoa(MaxFile>>10)+" KiB")
}
