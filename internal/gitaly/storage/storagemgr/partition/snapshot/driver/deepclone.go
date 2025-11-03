package driver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
)

const DeepClone = "deepclone"

// DeepCloneDriver implements the Driver interface using hard links to create snapshots.
// This is the original implementation that recursively creates directory structures
// and hard links files into their correct locations.
type DeepCloneDriver struct{}

// Name returns the name of the deepclone driver.
func (d *DeepCloneDriver) Name() string {
	return "deepclone"
}

// CheckCompatibility checks if the deepclone driver can function properly.
// For deepclone, we mainly need to ensure hard linking is supported.
func (d *DeepCloneDriver) CheckCompatibility() error {
	// The deepclone driver should work on any filesystem that supports hard links,
	// which includes most modern filesystems. We don't need special runtime checks
	// as hard link failures will be caught during actual operation.
	return nil
}

// CreateDirectorySnapshot recursively recreates the directory structure from
// originalDirectory into snapshotDirectory and hard links files into the same
// locations in snapshotDirectory.
func (d *DeepCloneDriver) CreateDirectorySnapshot(ctx context.Context, originalDirectory, snapshotDirectory string, matcher filter.Filter,
	stats *SnapshotStatistics, currentLsn storage.LSN) error {
	if err := filepath.Walk(originalDirectory, func(oldPath string, info fs.FileInfo, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && oldPath == originalDirectory {
				// The directory being snapshotted does not exist. This is fine as the transaction
				// may be about to create it.
				return nil
			}

			return err
		}

		relativePath, err := filepath.Rel(originalDirectory, oldPath)
		if err != nil {
			return fmt.Errorf("rel: %w", err)
		}

		if matcher != nil && !matcher.Matches(relativePath) {
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		newPath := filepath.Join(snapshotDirectory, relativePath)
		if info.IsDir() {
			stats.DirectoryCount++
			if err := os.Mkdir(newPath, info.Mode().Perm()); err != nil {
				if !os.IsExist(err) {
					return fmt.Errorf("create dir: %w", err)
				}
			}
		} else if info.Mode().IsRegular() {
			stats.FileCount++
			if err := os.Link(oldPath, newPath); err != nil {
				return fmt.Errorf("link file: %w", err)
			}
		} else {
			return fmt.Errorf("unsupported file mode: %q", info.Mode())
		}

		return nil
	}); err != nil {
		return fmt.Errorf("walk: %w", err)
	}

	return nil
}

// PathForStageFile returns the path for the staging file within the snapshot
// directory. Deepclone has no magic regarding staging files, hence it returns
// the snapshot directory itself.
func (d *DeepCloneDriver) PathForStageFile(snapshotDirectory string) string {
	return snapshotDirectory
}

// Close cleans up the snapshot at the given path.
func (d *DeepCloneDriver) Close(snapshotPaths []string) error {
	for _, dir := range snapshotPaths {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("remove dir: %w", err)
		}
	}
	return nil
}
