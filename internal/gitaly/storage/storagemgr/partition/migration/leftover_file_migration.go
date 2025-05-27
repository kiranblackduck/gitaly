package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gitlab.com/gitlab-org/gitaly/v16/internal/featureflag"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot"
)

// leftoverProcessingFn is a function we use to remove leftover file
type leftoverProcessingFn func(storage.FS, string, string) error

// NewLeftoverFileMigration returns a migration which deletes left-over files in the repository.
func NewLeftoverFileMigration(fn leftoverProcessingFn) Migration {
	return Migration{
		ID:   2,
		Name: "quarantine snapshot leftover files",
		IsDisabled: func(ctx context.Context) bool {
			return featureflag.LeftoverMigration.IsDisabled(ctx)
		},
		Fn: func(ctx context.Context, tx storage.Transaction, storageName string, relativePath string) error {
			if featureflag.SnapshotFilter.IsEnabled(ctx) {
				// Disable snapshot_filter to ensure all leftover files are captured, as the snapshot
				// would otherwise not detect them.
				return fmt.Errorf("leftover migration should disable snapshot_filter")
			}

			repoPath := filepath.Join(tx.FS().Root(), relativePath)

			snapshotFilter := snapshot.NewRegexSnapshotFilter()
			if err := filepath.WalkDir(repoPath, func(path string, d fs.DirEntry, err error) error {
				if err != nil {
					// It can happen that we try to walk a directory like the object shards or
					// an empty reference directory that gets deleted concurrently. This is fine
					// and expected to happen, so let's ignore any such errors.
					if errors.Is(err, os.ErrNotExist) {
						return nil
					}

					return err
				}

				if d.IsDir() {
					return nil
				}

				relPath, err := filepath.Rel(repoPath, path)
				if err != nil {
					return fmt.Errorf("calculating path relative to repo root: %w", err)
				}

				if ok := snapshotFilter.Matches(relPath, d.IsDir()); !ok {
					if err := fn(tx.FS(), relativePath, relPath); err != nil {
						return fmt.Errorf("processing leftover file: %w", err)
					}
				}

				return nil
			}); err != nil {
				return fmt.Errorf("walking directory: %w", err)
			}

			return nil
		},
	}
}

// MoveToGarbageFolder moves the file to the transactionGarbagePath folder and record this operation.
func MoveToGarbageFolder(fs storage.FS, relativePath, file string) error {
	src := filepath.Join(relativePath, file)
	targetPath := filepath.Join(relativePath, snapshot.TransactionGarbagePath, file)
	if err := storage.MkdirAll(fs, filepath.Dir(targetPath)); err != nil {
		return fmt.Errorf("make dir: %w", err)
	}
	if err := storage.Link(fs, src, targetPath); err != nil {
		return fmt.Errorf("link file to %s: %w", snapshot.TransactionGarbagePath, err)
	}
	if err := os.Remove(filepath.Join(fs.Root(), src)); err != nil {
		return fmt.Errorf("removing file: %w", err)
	}
	if err := fs.RecordRemoval(src); err != nil {
		return fmt.Errorf("record removal: %w", err)
	}
	return nil
}
