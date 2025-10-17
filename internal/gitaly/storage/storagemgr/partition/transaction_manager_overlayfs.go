package partition

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot"
)

func (mgr *TransactionManager) findFileInStackedOverlayFS(snapshot snapshot.FileSystem, snapshotLSN storage.LSN, originalRelativePath, absFilePath string) (string, error) {
	if mgr.snapshotDriver != "stacked-overlayfs" {
		return absFilePath, nil
	}
	// try upper layer
	snapshotDir := filepath.Join(snapshot.Root(), originalRelativePath)
	relFilePath, err := filepath.Rel(snapshotDir, absFilePath)
	if err != nil {
		return "", fmt.Errorf("rel path %w", err)
	}

	upperLayer := snapshotDir + ".overlay-upper"
	_, err = os.Stat(filepath.Join(upperLayer, relFilePath))
	if err == nil {
		return filepath.Join(upperLayer, relFilePath), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("find file in upper layer %w", err)
	}

	sealedLayerDir := filepath.Join(mgr.storagePath, "stacked-overlayfs", originalRelativePath, "sealed")
	_, err = os.Stat(sealedLayerDir)
	if err == nil {
		// stack sealed layer on top of readOnlyBase, sealed layer should have LSN sorted
		// os.ReadDir returns all its directory entries sorted by filename, so we trust it is LSN sorted first
		sealedLayers, err := os.ReadDir(sealedLayerDir)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("read sealed layer dir: %w", err)
		}
		// Read only base lies on the rightmost, since it should be the lowest
		// the larger the LSN, the left it stays. The rightmost is the smallest and closest to readOnlyBase
		// Only iterate on the layers when the snapshot is taken, that is with the range of base and snapshotLSN
		for i := uint64(len(sealedLayers)) - 1; i >= 0 && i < uint64(snapshotLSN); i-- {
			_, err := os.Stat(filepath.Join(sealedLayerDir, sealedLayers[i].Name(), relFilePath))
			if err == nil {
				return filepath.Join(sealedLayerDir, sealedLayers[i].Name(), relFilePath), nil
			}
			if !errors.Is(err, os.ErrNotExist) {
				return "", fmt.Errorf("find file in sealed layer %w", err)
			}
		}
	}

	readOnlyBaseLayerDir := filepath.Join(mgr.storagePath, "stacked-overlayfs", originalRelativePath, "base")
	_, err = os.Stat(filepath.Join(readOnlyBaseLayerDir, relFilePath))
	if err == nil {
		return filepath.Join(readOnlyBaseLayerDir, relFilePath), nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("find file in base layer %w", err)
	}

	return "", fs.ErrNotExist
}

func (mgr *TransactionManager) findOverlayFsUpperLayer(snapshot snapshot.FileSystem, originalRelativePath string) string {
	if mgr.snapshotDriver != "stacked-overlayfs" {
		return ""
	}
	snapshotDir := filepath.Join(snapshot.Root(), originalRelativePath)
	upperLayer := snapshotDir + ".overlay-upper"
	return upperLayer
}
