package storage

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// SetDirectoryMode walks the directory hierarchy at path and sets each directory's mode to the given mode.
func SetDirectoryMode(parentPath string, mode fs.FileMode) error {
	return filepath.WalkDir(parentPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			// Don't skip the parent path, as we want to ensure it is set correctly.
			if path == parentPath {
				return err
			}
			// Typically, this error is due to the directory not existing or being removed during the walk.
			// If the directory does not exist, we can safely ignore this error.
			if os.IsNotExist(err) {
				return nil
			}

			// This error is a more specific check for a path error.  If the
			// error is a PathError and the error is ENOENT, we can also ignore
			// it.
			var perr *os.PathError
			if errors.As(err, &perr) {
				if errno, ok := perr.Err.(syscall.Errno); ok && errno == syscall.ENOENT {
					return nil
				}
			}
			return err
		}

		if !d.IsDir() {
			return nil
		}

		return os.Chmod(path, mode)
	})
}
