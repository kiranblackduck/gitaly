package helper

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/KarpelesLab/reflink"
)

// RenameDirectoryWithReflink recursively copies a directory or file using reflinks when possible
// RenameDirectoryWithReflink recursively copies a directory or file using reflinks when possible
// then deletes the source (simulating a rename operation)
func RenameDirectoryWithReflink(src, dst string) error {
	// Remove destination if it exists (not the source!)
	if _, err := os.Lstat(dst); err == nil {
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
		return reflinkRename(src, dst)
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

func reflinkRename(src, dst string) error {
	// Check source permissions before reflink
	srcInfo, err := os.Stat(src)
	if err != nil {
		return fmt.Errorf("stat source before reflink: %w", err)
	}
	fmt.Printf("Source %s permissions before reflink: %v\n", src, srcInfo.Mode())

	// cp to new loc on different subvolume with preserved permissions
	err = ReflinkWithPermissions(src, dst)
	if err != nil {
		return fmt.Errorf("reflink with permissions failed: %w", err)
	}

	// Check destination permissions after reflink
	dstInfo, err := os.Stat(dst)
	if err != nil {
		return fmt.Errorf("stat destination after reflink: %w", err)
	}
	fmt.Printf("Destination %s permissions after reflink: %v\n", dst, dstInfo.Mode())

	// remove original after successful reflink
	fmt.Println("Renamed src, removing ", src)
	err = os.RemoveAll(src)
	if err != nil {
		return fmt.Errorf("removing source after reflink failed: %w", err)
	}
	return nil
}