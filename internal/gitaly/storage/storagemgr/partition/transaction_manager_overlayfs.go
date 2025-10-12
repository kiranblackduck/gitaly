package partition

import (
	"path/filepath"

	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/storagemgr/partition/snapshot"
)

func (mgr *TransactionManager) findOverlayFsUpperLayer(snapshot snapshot.FileSystem, originalRelativePath string) string {
	if mgr.snapshotDriver != "stacked-overlayfs" {
		return ""
	}
	snapshotDir := filepath.Join(snapshot.Root(), originalRelativePath)
	upperLayer := snapshotDir + ".overlay-upper"
	return upperLayer
}
