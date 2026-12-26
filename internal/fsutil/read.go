// SPDX-License-Identifier: GPL-3.0-only

package fsutil

import (
	"errors"
	"io"
	"os"
	"syscall"
)

var (
	// ErrSymlink is that the file is a link, which is not followed.
	ErrSymlink = errors.New("it is a link")
	// ErrNotRegular is that the file is not a regular one, such as a named pipe.
	ErrNotRegular = errors.New("it is not a regular file")
	// ErrTooBig is that the file has more bytes than may be read.
	ErrTooBig = errors.New("it is too big")
)

// ReadRegular reads path, which must be a regular file of at most max bytes, opened
// as OpenRegular does.
func ReadRegular(path string, max int64) ([]byte, error) {
	f, _, err := OpenRegular(path, max)
	return read(path, max, f, err)
}

// ReadLinked is ReadRegular for a file that a person may keep elsewhere: it follows links,
// but only to a regular file.
func ReadLinked(path string, max int64) ([]byte, error) {
	f, _, err := OpenLinked(path, max)
	return read(path, max, f, err)
}

func read(path string, max int64, f *os.File, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, &os.PathError{Op: "read", Path: path, Err: err}
	}
	if int64(len(data)) > max { // it grew
		return nil, &os.PathError{Op: "read", Path: path, Err: ErrTooBig}
	}
	return data, nil
}

// OpenRegular opens path, which must be a regular file of at most max bytes. Whoever
// can write in its folder may leave something else there: a named pipe would make the
// reader wait for ever and a link to a device would fill its memory. A link is not
// followed and nothing is read before the kind of the file is known. A folder is
// reported with syscall.EISDIR.
func OpenRegular(path string, max int64) (*os.File, os.FileInfo, error) {
	return open(path, max, syscall.O_NOFOLLOW)
}

// OpenLinked is OpenRegular, but follows links.
func OpenLinked(path string, max int64) (*os.File, os.FileInfo, error) {
	return open(path, max, 0)
}

func open(path string, max int64, flag int) (*os.File, os.FileInfo, error) {
	// O_NONBLOCK: opening a named pipe waits for a writer otherwise. O_NOCTTY: a
	// terminal does not become that of the process.
	f, err := os.OpenFile(path, os.O_RDONLY|flag|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
	if errors.Is(err, syscall.ELOOP) {
		return nil, nil, &os.PathError{Op: "open", Path: path, Err: ErrSymlink}
	}
	if err != nil {
		return nil, nil, err
	}
	info, err := f.Stat()
	switch {
	case err != nil:
	case info.IsDir():
		err = &os.PathError{Op: "read", Path: path, Err: syscall.EISDIR}
	case !info.Mode().IsRegular():
		err = &os.PathError{Op: "read", Path: path, Err: ErrNotRegular}
	case info.Size() > max:
		err = &os.PathError{Op: "read", Path: path, Err: ErrTooBig}
	}
	if err != nil {
		f.Close()
		return nil, nil, err
	}
	return f, info, nil
}
