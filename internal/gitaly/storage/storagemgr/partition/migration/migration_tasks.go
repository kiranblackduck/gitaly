package migration

import (
	"context"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"path/filepath"
)

// taskRemoveInfoFolder is a migration task that record the removal of git's info directory, (notice is
// not objects/info folder).
func taskRemoveInfoFolder(ctx context.Context, txn storage.Transaction, relativePath string) error {
	infoDirRelPath := filepath.Join(relativePath, "info")
	return txn.FS().RecordRemoval(infoDirRelPath)
}

func taskRemoveInfoFolderDisabled(ctx context.Context) bool {
	return false
}
