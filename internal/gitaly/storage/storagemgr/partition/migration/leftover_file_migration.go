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

// leftoverRemovalFn is a function we use to remove leftover file
type leftoverRemovalFn func(string) error

// NewLeftoverFileMigration returns a migration which deletes left-over files in the repository.
func NewLeftoverFileMigration(localRepoFactory localrepo.Factory, removalFn leftoverRemovalFn) Migration {
	return Migration{
		ID:   2,
		Name: "leftover files removal",
		IsDisabled: func(ctx context.Context) bool {
			return featureflag.LeftoverMigration.IsDisabled(ctx)
		},
		Fn: func(ctx context.Context, tx storage.Transaction, storageName string, relativePath string) error {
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

			snapshotFilter := snapshot.NewSnapshotFilter()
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
					if ok := snapshotFilter.Matches(ctx, relPath, d.IsDir()); !ok {
						if err := removalFn(filepath.Join(repoPath, relPath)); err != nil {
							return fmt.Errorf("removing file: %w", err)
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
func DeleteDirectly(file string) error {
	if err := os.RemoveAll(file); err != nil {
		return fmt.Errorf("removing file: %w", err)
	}
	return nil
}
