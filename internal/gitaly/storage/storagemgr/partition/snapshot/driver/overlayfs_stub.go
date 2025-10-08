//go:build !linux

package driver

import (
	"context"
	"fmt"
	"runtime"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
)

// OverlayFSDriver is a stub implementation for non-Linux systems
type OverlayFSDriver struct{}

// Name returns the name of the overlayfs driver.
func (d *OverlayFSDriver) Name() string {
	return "overlayfs"
}

// CheckCompatibility always returns an error on non-Linux systems
func (d *OverlayFSDriver) CheckCompatibility() error {
	return fmt.Errorf("overlayfs driver requires Linux, current OS: %s", runtime.GOOS)
}

// CreateDirectorySnapshot is not implemented on non-Linux systems
func (d *OverlayFSDriver) CreateDirectorySnapshot(ctx context.Context, originalDirectories []string, snapshotDirectory string, matcher filter.Filter, stats *SnapshotStatistics) error {
	return fmt.Errorf("overlayfs driver not supported on %s", runtime.GOOS)
}

// Close is not implemented on non-Linux systems
func (d *OverlayFSDriver) Close(snapshotPaths []string) error {
	return fmt.Errorf("overlayfs driver not supported on %s", runtime.GOOS)
}

// PathForStageFile is ...
func (d *OverlayFSDriver) PathForStageFile(snapshotDirectory string) string {
	return snapshotDirectory
}

func init() {
	// Register the overlayfs driver even on non-Linux systems
	// so it appears in the list of available drivers, but will fail compatibility checks
	RegisterDriver("overlayfs", func() Driver {
		return &OverlayFSDriver{}
	})
}
