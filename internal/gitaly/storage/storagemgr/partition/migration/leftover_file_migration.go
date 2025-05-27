package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gitlab.com/gitlab-org/gitaly/v16/internal/featureflag"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

// leftoverProcessingFn is a function we use to remove leftover file
type leftoverProcessingFn func(storage.FS, string) error

// NewLeftoverFileMigration returns a migration which deletes left-over files in the repository.
func NewLeftoverFileMigration(localRepoFactory localrepo.Factory, fn leftoverProcessingFn) Migration {
	return Migration{
		ID:   2,
		Name: "leftover files removal",
		IsDisabled: func(ctx context.Context) bool {
			return featureflag.LeftoverMigration.IsDisabled(ctx)
		},
		Fn: func(ctx context.Context, tx storage.Transaction, storageName string, relativePath string) error {
			if featureflag.SnapshotFilter.IsEnabled(ctx) {
				return fmt.Errorf("leftover migration should disable snapshot_filter")
			}

			originalRepo := &gitalypb.Repository{
				StorageName:  storageName,
				RelativePath: relativePath,
			}
			originalRepo = tx.OriginalRepository(originalRepo)
			scopedFactory, err := localRepoFactory.ScopeByStorage(ctx, storageName)
			if err != nil {
				return fmt.Errorf("creating storage scoped factory: %w", err)
			}
			repo := scopedFactory.Build(originalRepo.GetRelativePath())
			repoPath, err := repo.Path(ctx)
			if err != nil {
				return fmt.Errorf("original repo path: %w", err)
			}

			snapshotFilter := snapshot.NewSnapshotFilter(false)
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
				if relPath != "." {
					if ok := snapshotFilter.Matches(relPath, d.IsDir()); !ok {
						if err := fn(tx.FS(), relPath); err != nil {
							return fmt.Errorf("processing lefover file: %w", err)
						}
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

// DeleteDirectly just delete the file and  error in case of failure.
func DeleteDirectly(fs storage.FS, file string) error {
	if err := os.RemoveAll(file); err != nil {
		return fmt.Errorf("removing file: %w", err)
	}
	return nil
}

// MoveToGarbageFolder moves the file to the transaction_garbage folder.
func MoveToGarbageFolder(fs storage.FS, file string) error {
	targetPath := filepath.Join("transaction_garbage", file)
	err := storage.MkdirAll(fs, filepath.Dir(targetPath))
	if err != nil {
		return fmt.Errorf("make dir: %w", err)
	}
	err = storage.Link(fs, file, targetPath)
	if err != nil {
		return fmt.Errorf("move file to transaction_garbage: %w", err)
	}
	err = storage.RecordDirectoryRemoval(fs, fs.Root(), file)
	if err != nil {
		return fmt.Errorf("remove file: %w", err)
	}
	return nil
}
