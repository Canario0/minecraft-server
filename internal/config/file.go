package config

import (
	"errors"
	"io"
	"os"
	"strconv"
	"syscall"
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
	// O_NONBLOCK: opening a named pipe waits for a writer otherwise. O_NOCTTY: a
	// terminal does not become that of the process.
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, problem("config.symlink", path)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	switch {
	case err != nil:
		return nil, err
	case info.IsDir():
		return nil, &os.PathError{Op: "read", Path: path, Err: syscall.EISDIR}
	case !info.Mode().IsRegular():
		return nil, problem("config.not_regular", path)
	case info.Size() > maxFile:
		return nil, tooBig(path)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxFile+1))
	if err != nil {
		return nil, &os.PathError{Op: "read", Path: path, Err: err}
	}
	if len(data) > maxFile { // it grew
		return nil, tooBig(path)
	}
	return data, nil
}

func tooBig(path string) error {
	return problem("config.too_big", path, strconv.Itoa(maxFile>>10)+" KiB")
}
