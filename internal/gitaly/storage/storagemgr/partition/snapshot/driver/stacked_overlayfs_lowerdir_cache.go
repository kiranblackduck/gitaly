package driver

import (
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"

	logger "gitlab.com/gitlab-org/gitaly/v16/internal/log"
)

type LayerCache struct {
	sealed         sync.Map // map[string][]string - lock-free reads!
	scanInProgress atomic.Bool
	logger         logger.Logger
}

func NewLayerCache(logger logger.Logger, workingDir string, scanInterval time.Duration) *LayerCache {
	lc := &LayerCache{
		logger: logger,
	}

	//// Initial scan
	//lc.scanWorkingDir(workingDir)
	//
	//// Background periodic scan
	//go func() {
	//	ticker := time.NewTicker(scanInterval)
	//	defer ticker.Stop()
	//
	//	for range ticker.C {
	//		lc.scanWorkingDir(workingDir)
	//	}
	//}()

	return lc
}

func (lc *LayerCache) scanWorkingDir(workingDir string) {

	// Atomic check-and-set using CompareAndSwap
	if !lc.scanInProgress.CompareAndSwap(false, true) {
		// CAS failed - another scan is in progress
		lc.logger.Warn("Skipping scan since another scan is in progress")
		return
	}
	defer lc.scanInProgress.Store(false)

	lc.logger.Info("Scanning working directory")
	repos, err := os.ReadDir(workingDir)
	if err != nil {
		return
	}

	for _, repo := range repos {
		if !repo.IsDir() {
			continue
		}

		repoPath := repo.Name()
		layerDir := filepath.Join(workingDir, repoPath)

		// Scan layers (might block briefly, but in background thread)
		sealed := lc.quickScanLayers(layerDir)

		lc.sealed.Store(repoPath, sealed)
	}
}

func (lc *LayerCache) quickScanLayers(layerDir string) []string {
	entries, err := os.ReadDir(layerDir)
	if err != nil {
		return nil
	}

	var sealed []string

	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if entry.Name() == "base" {
			continue
		}

		sealedPath := filepath.Join(layerDir, entry.Name(), "sealed")

		// Quick check - if blocks, skip
		if _, err := os.Stat(sealedPath); err == nil {
			sealed = append(sealed, entry.Name())
		}
		// If stat fails/blocks, just skip
	}

	return sealed
}

// GetSealedLayers Just reads from memory
// return lsn dir name who has sealed layers
func (lc *LayerCache) GetSealedLayers(repoPath string) []string {
	value, ok := lc.sealed.Load(repoPath)
	if !ok {
		return nil
	}

	layers := value.([]string)

	// Return copy to prevent external modification
	result := make([]string, len(layers))
	copy(result, layers)
	return result
}
