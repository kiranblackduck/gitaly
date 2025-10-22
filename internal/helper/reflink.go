package helper

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/KarpelesLab/reflink"
)

// RenameDirectoryWithReflink recursively copies a directory using reflinks when possible
func RenameDirectoryWithReflink(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat source: %w", err)
	}

	// Create destination directory with same permissions as source
	if err := os.MkdirAll(dst, srcInfo.Mode()); err != nil {
		return fmt.Errorf("create destination: %w", err)
	}

	entries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("read directory: %w", err)
	}

	for _, entry := range entries {
		srcPath := filepath.Join(src, entry.Name())
		dstPath := filepath.Join(dst, entry.Name())

		info, err := entry.Info()
		if err != nil {
			return fmt.Errorf("get entry info: %w", err)
		}

		if entry.IsDir() {
			// Recursively copy subdirectory
			if err := RenameDirectoryWithReflink(srcPath, dstPath); err != nil {
				return err
			}
		} else if info.Mode()&os.ModeSymlink != 0 {
			// Copy symlink
			target, err := os.Readlink(srcPath)
			if err != nil {
				return fmt.Errorf("read symlink: %w", err)
			}
			if err := os.Symlink(target, dstPath); err != nil {
				return fmt.Errorf("create symlink: %w", err)
			}
		} else if info.Mode().IsRegular() {
			// Copy regular file with reflink
			// reflink.Auto tries reflink first, falls back to regular copy
			if err := reflinkRename(srcPath, dstPath); err != nil {
				return fmt.Errorf("reflink rename %s: %w", srcPath, err)
			}
		}
		// Skip other file types (devices, sockets, etc.)
	}

	return nil
}

func reflinkRename(src, dst string) error {
	//  cp to new loc on different subvolume
	err := reflink.Auto(src, dst)
	if err != nil {
		return fmt.Errorf("reflink copy failed: %w", err)
	}
	// remove original after successful reflink
	err = os.RemoveAll(src)
	if err != nil {
		return fmt.Errorf("removing source after reflink failed: %w", err)
	}
	return nil
}