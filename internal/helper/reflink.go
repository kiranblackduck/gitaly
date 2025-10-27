package helper

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/KarpelesLab/reflink"
)

// RenameDirectoryWithReflink recursively copies a directory or file using reflinks when possible
// then deletes the source (simulating a rename operation)
func RenameDirectoryWithReflink(src, dst string) error {
	// Remove destination if it exists (not the source!)
	if _, err := os.Lstat(dst); err == nil {
		// fmt.Println("RenameDirectoryWithReflink: Destination exists, removing ", dst)
		if err := os.RemoveAll(dst); err != nil {
			return fmt.Errorf("remove existing destination: %w", err)
		}
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("stat destination: %w", err)
	}

	// Copy source to destination
	if err := copyWithReflink(src, dst); err != nil {
		return err
	}

	// Delete the source after successful copy
	return os.RemoveAll(src)
}

func copyWithReflink(src, dst string) error {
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

			if err := copyWithReflink(srcPath, dstPath); err != nil {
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
		// cp to new loc on different subvolume with preserved permissions
		err := ReflinkWithPermissions(src, dst)
		if err != nil {
			return fmt.Errorf("reflink with permissions failed: %w", err)
		}
	}

	// Skip other file types
	return nil
}

func ReflinkWithPermissions(src, dst string) error {
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat source: %w", err)
	}

	if err := reflink.Always(src, dst); err != nil {
		return fmt.Errorf("reflink copy: %w", err)
	}

	if err := os.Chmod(dst, srcInfo.Mode()); err != nil {
		return fmt.Errorf("chmod destination: %w", err)
	}

	return nil
}
