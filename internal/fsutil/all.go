package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// Write is a new content for a file, and the one that it has now, which is put back
// if a later file of the same WriteAll cannot be written.
type Write struct {
	Path      string
	Data, Old []byte
	Mode      os.FileMode
}

// WriteAll replaces several files so that either all of them have their new content
// or none: each is first written in full next to its file, and only then are they put
// in place. If one cannot be put in place, those before it get their old content
// back. Readers never see a partial file. As with WriteAtomic, an error that wraps
// ErrNotDurable means that all of them are in place.
func WriteAll(writes []Write) error { return WriteAllWith(writes, os.Rename) }

// WriteAllWith is WriteAll with another os.Rename, to see what happens when it fails.
func WriteAllWith(writes []Write, rename func(from, to string) error) error {
	var temps, backups []string
	defer func() {
		for _, name := range append(temps, backups...) {
			if name != "" {
				os.Remove(name)
			}
		}
	}()
	for _, w := range writes {
		dir, base := filepath.Dir(w.Path), filepath.Base(w.Path)
		tmp, err := writeTemp(dir, base, w.Data, w.Mode)
		if err != nil {
			return err
		}
		temps = append(temps, tmp)
		old, err := writeTemp(dir, base, w.Old, w.Mode)
		if err != nil {
			return err
		}
		backups = append(backups, old)
	}
	for i, w := range writes {
		if err := rename(temps[i], w.Path); err != nil {
			for j := i - 1; j >= 0; j-- {
				if back := rename(backups[j], writes[j].Path); back == nil {
					backups[j] = ""
				} else {
					err = fmt.Errorf("%w; %s could not be put back: %w", err, writes[j].Path, back)
				}
			}
			return err
		}
		temps[i] = ""
	}
	var errs []error
	for _, w := range writes {
		if err := syncDir(filepath.Dir(w.Path)); err != nil {
			errs = append(errs, err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%w: %w", ErrNotDurable, errors.Join(errs...))
	}
	return nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
