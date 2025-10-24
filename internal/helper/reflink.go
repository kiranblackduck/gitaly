package helper

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/KarpelesLab/reflink"
)

// RenameDirectoryWithReflink recursively copies a directory or file using reflinks when possible
// RenameDirectoryWithReflink recursively copies a directory or file using reflinks when possible
func RenameDirectoryWithReflink(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat source: %w", err)
	}

	// Handle directory
	if srcInfo.IsDir() {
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

			if err := RenameDirectoryWithReflink(srcPath, dstPath); err != nil {
				return err
			}
		}
		return nil
	}

	// Handle symlink
	if srcInfo.Mode()&os.ModeSymlink != 0 {
		target, err := os.Readlink(src)
		if err != nil {
			return fmt.Errorf("read symlink: %w", err)
		}
		return os.Symlink(target, dst)
	}

	// Handle regular file
	if srcInfo.Mode().IsRegular() {
		return reflinkRename(src, dst)
	}

	// Skip other file types
	return nil
}

func reflinkRename(src, dst string) error {
	//  cp to new loc on different subvolume
	err := reflink.Always(src, dst)
	if err != nil {
		return fmt.Errorf("reflink copy failed: %w", err)
	}
	// remove original after successful reflink
	fmt.Println("Renamed src, removing ", src)
	err = os.RemoveAll(src)
	if err != nil {
		return fmt.Errorf("removing source after reflink failed: %w", err)
	}
	return nil
}
