package migration

import (
	"context"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
)

// NewLeftOverFileMigration returns a migration which deletes left-over files in the repository.
func NewLeftOverFileMigration() Migration {
	return Migration{
		ID:   2,
		Name: "left-over file removal",
		IsDisabled: func(ctx context.Context) bool {
			return true
		},
		Fn: leftoverFileMigration,
	}
}

func leftoverFileMigration(ctx context.Context, tx storage.Transaction, storageName string, relativePath string) error {
	// TODO implement actual migration steps
	return nil
}
