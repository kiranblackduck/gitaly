package partition

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/keyvalue"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v18/internal/helper"
	"gitlab.com/gitlab-org/gitaly/v18/proto/go/gitalypb"
)

// applyOperations applies the operations from the log entry to the storage.
//
// ErrExists is ignored when creating directories and hard links. They could have been created
// during an earlier interrupted attempt to apply the log entry. Similarly ErrNotExist is ignored
// when removing directory entries. We can be stricter once log entry application becomes atomic
// through https://gitlab.com/gitlab-org/gitaly/-/issues/5765.
func applyOperations(ctx context.Context, sync func(context.Context, string) error, storageRoot, walEntryDirectory string, operations []*gitalypb.LogEntry_Operation, db keyvalue.ReadWriter) error {
	// dirtyDirectories holds all directories that have been dirtied by the operations.
	// As files have already been synced to the disk when the log entry was written, we
	// only need to sync the operations on directories.
	dirtyDirectories := map[string]struct{}{}
	for _, wrappedOp := range operations {
		switch wrapper := wrappedOp.GetOperation().(type) {
		case *gitalypb.LogEntry_Operation_CreateHardLink_:
			op := wrapper.CreateHardLink

			basePath := walEntryDirectory
			if op.GetSourceInStorage() {
				basePath = storageRoot
			}

			destinationPath := string(op.GetDestinationPath())
			if err := LinkOrReflink(
				filepath.Join(basePath, string(op.GetSourcePath())),
				filepath.Join(storageRoot, destinationPath),
			); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("linkOrReflink: %w", err)
			}

			// Sync the parent directory of the newly created directory entry.
			dirtyDirectories[filepath.Dir(destinationPath)] = struct{}{}
		case *gitalypb.LogEntry_Operation_CreateDirectory_:
			op := wrapper.CreateDirectory

			path := string(op.GetPath())
			if err := os.Mkdir(filepath.Join(storageRoot, path), fs.FileMode(op.GetMode())); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("mkdir: %w", err)
			}

			// Sync the newly created directory itself.
			dirtyDirectories[path] = struct{}{}
			// Sync the parent directory where the new directory's directory entry was created.
			dirtyDirectories[filepath.Dir(path)] = struct{}{}
		case *gitalypb.LogEntry_Operation_RemoveDirectoryEntry_:
			op := wrapper.RemoveDirectoryEntry

			path := string(op.GetPath())
			if err := os.Remove(filepath.Join(storageRoot, path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove: %w", err)
			}

			// Remove the dirty marker from the removed directory entry if it exists. There's
			// no need to sync it anymore as it doesn't exist.
			delete(dirtyDirectories, path)
		case *gitalypb.LogEntry_Operation_SetKey_:
			op := wrapper.SetKey

			if err := db.Set(op.GetKey(), op.GetValue()); err != nil {
				return fmt.Errorf("set key: %w", err)
			}
		case *gitalypb.LogEntry_Operation_DeleteKey_:
			op := wrapper.DeleteKey

			if err := db.Delete(op.GetKey()); err != nil {
				return fmt.Errorf("delete key: %w", err)
			}
		default:
			return fmt.Errorf("unhandled operation type: %T", wrappedOp)
		}
	}

	// // Sync all the dirty directories.
	// for relativePath := range dirtyDirectories {
	// 	absPath := filepath.Join(storageRoot, relativePath)

	// 	if err := sync(ctx, absPath); err != nil {
	// 		return fmt.Errorf("sync: %w", err)
	// 	}
	// }
	// Sync all the dirty directories in order (shallowest first, then deeper).
	// This ensures parent directories are synced before their children.
	sortedPaths := make([]string, 0, len(dirtyDirectories))
	for relativePath := range dirtyDirectories {
		sortedPaths = append(sortedPaths, relativePath)
	}

	// Sort by depth (shallowest first) - fewer path separators = shallower
	sort.Slice(sortedPaths, func(i, j int) bool {
		depthI := strings.Count(sortedPaths[i], string(filepath.Separator))
		depthJ := strings.Count(sortedPaths[j], string(filepath.Separator))
		return depthI < depthJ // Shallow first
	})

	for _, relativePath := range sortedPaths {
		absPath := filepath.Join(storageRoot, relativePath)

		// // If the target directory does not exist, skip syncing it.
		// if _, err := os.Stat(absPath); err != nil {
		// 	if errors.Is(err, fs.ErrNotExist) {
		// 		continue
		// 	}
		// 	return fmt.Errorf("stat: %w", err)
		// }
		fmt.Println("synced path", absPath)
		if err := sync(ctx, absPath); err != nil {
			return fmt.Errorf("sync %s: %w", relativePath, err)
		}
	}

	return nil
}

// LinkOrReflink attempts to create a hard link, and if that fails due to cross-device,
// falls back to creating a reflink (COW copy) on btrfs, or a regular copy as last resort.
func LinkOrReflink(src, dst string) error {
	// Ensure the parent directory exists
	dstDir := filepath.Dir(dst)
	if err := os.MkdirAll(dstDir, mode.Directory); err != nil {
		return fmt.Errorf("create parent directory: %w", err)
	}

	// Try hard link first (fast path for same subvolume)
	if err := os.Link(src, dst); err == nil {
		return nil
	} else if !errors.Is(err, syscall.EXDEV) && !errors.Is(err, fs.ErrExist) {
		// Some error other than cross-device or already exists
		return fmt.Errorf("link: %w", err)
	}

	// Hard link failed due to cross-device - use reflink
	if err := helper.ReflinkWithPermissions(src, dst); err != nil {
		return fmt.Errorf("reflink: %w", err)
	}

	return nil
}

// reflink creates a copy-on-write copy of src to dst using btrfs reflink.
// This is space-efficient like hard links but works across subvolumes.
// func reflink(src, dst string) error {
// 	srcFile, err := os.Open(src)
// 	if err != nil {
// 		return fmt.Errorf("open source: %w", err)
// 	}
// 	defer srcFile.Close()

// 	srcInfo, err := srcFile.Stat()
// 	if err != nil {
// 		return fmt.Errorf("stat source: %w", err)
// 	}

// 	dstFile, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, srcInfo.Mode())
// 	if err != nil {
// 		return fmt.Errorf("create destination: %w", err)
// 	}
// 	defer dstFile.Close()

// 	// Use FICLONE ioctl to create a reflink (COW copy)
// 	err = unix.IoctlFileClone(int(dstFile.Fd()), int(srcFile.Fd()))
// 	if err != nil {
// 		// Reflink failed - fall back to regular copy
// 		if _, err := io.Copy(dstFile, srcFile); err != nil {
// 			return fmt.Errorf("copy data: %w", err)
// 		}
// 	}

// 	return nil
// }
