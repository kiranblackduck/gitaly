//go:build linux

package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
	"golang.org/x/sys/unix"
)

// StackedOverlayFSDriver implements the Driver interface using Linux rootless overlayfs
// to create copy-on-write snapshots. This driver uses user and mount namespaces
// to create overlay mounts without requiring root privileges.
type StackedOverlayFSDriver struct{}

func (d *StackedOverlayFSDriver) Name() string { return "stacked-overlayfs" }

// CheckCompatibility now calls Initialize once.
func (d *StackedOverlayFSDriver) CheckCompatibility() error {
	if err := d.testOverlayMount(); err != nil {
		return fmt.Errorf("testing overlay mount: %w", err)
	}
	return nil
}

// CreateDirectorySnapshot assumes Initialize has already run.
// From https://gitlab.com/gitlab-org/gitaly/-/issues/5737, we'll create a
// migration that cleans up unnecessary files and directories and leaves
// critical ones left. This removes the need for this filter in the future.
// Deepclone driver keeps the implemetation of this filter for now. However,
// it walks the directory anyway, hence the performance impact stays the
// same regardless. Filter is skipped intentionally.
func (d *StackedOverlayFSDriver) CreateDirectorySnapshot(ctx context.Context, originalDirectories []string, snapshotDirectory string, matcher filter.Filter, stats *SnapshotStatistics) error {
	baseDirectory := originalDirectories[0]
	if _, err := os.Stat(baseDirectory); err != nil {
		// baseDirectory should already exist
		return fmt.Errorf("stat original directory %s: %w", baseDirectory, err)
	}

	startTime := time.Now()
	defer func() { stats.CreationDuration = time.Since(startTime) }()

	upperDir := d.getOverlayUpper(snapshotDirectory)
	workDir := d.getOverlayWork(snapshotDirectory)

	for _, dir := range []string{upperDir, workDir, snapshotDirectory} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create directory %s: %w", dir, err)
		}
	}

	if err := d.mountOverlay(originalDirectories, upperDir, workDir, snapshotDirectory); err != nil {
		return fmt.Errorf("mount overlay: %w", err)
	}

	return nil
}

// only mount, no namespace juggling
func (d *StackedOverlayFSDriver) mountOverlay(sealedLayers []string, upper, work, merged string) error {

	// revers the order of sealed layer
	for i, j := 0, len(sealedLayers)-1; i < j; i, j = i+1, j-1 {
		sealedLayers[i], sealedLayers[j] = sealedLayers[j], sealedLayers[i]
	}
	lowers := strings.Join(sealedLayers, ":")

	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,volatile,index=off,redirect_dir=off,xino=off,metacopy=off", lowers, upper, work)
	err := unix.Mount("overlay", merged, "overlay", 0, opts)
	return err
}

// testOverlayMount creates a temporary overlay mount to verify overlayfs functionality
// using user namespaces for rootless operation, similar to unshare -Urim
func (d *StackedOverlayFSDriver) testOverlayMount() error {
	// Create temporary directories
	testSourceLayer1, err := os.MkdirTemp("", "overlayfs-test-layer1-*")
	if err != nil {
		return fmt.Errorf("creating testSource temp dir: %w", err)
	}
	defer os.RemoveAll(testSourceLayer1)
	testSourceLayer2, err := os.MkdirTemp("", "overlayfs-test-layer2-*")
	if err != nil {
		return fmt.Errorf("creating testSource temp dir: %w", err)
	}
	defer os.RemoveAll(testSourceLayer2)

	testDestination, err := os.MkdirTemp("", "overlayfs-test-*")
	if err != nil {
		return fmt.Errorf("creating testDestination temp dir: %w", err)
	}
	defer os.RemoveAll(testDestination)

	if err := d.CreateDirectorySnapshot(context.Background(), []string{testSourceLayer1, testSourceLayer2}, testDestination, filter.FilterFunc(func(string) bool { return true }), &SnapshotStatistics{}); err != nil {
		return fmt.Errorf("testing create snapshot: %w", err)
	}

	return nil
}

// getOverlayUpper returns the path to the upper directory for the overlay snapshot
// This is temporary and should be cleaned up after the snapshot is closed.
func (d *StackedOverlayFSDriver) getOverlayUpper(snapshotPath string) string {
	return snapshotPath + ".overlay-upper"
}

// getOverlayWork returns the path to the work directory for the overlay snapshot
// This is temporary and should be cleaned up after the snapshot is closed.
func (d *StackedOverlayFSDriver) getOverlayWork(snapshotPath string) string {
	return snapshotPath + ".overlay-work"
}

// Close cleans up the overlay snapshot by unmounting the overlay and removing all directories
func (d *StackedOverlayFSDriver) Close(snapshotPaths []string) error {
	var errs []error
	for _, snapshotPath := range snapshotPaths {
		// Attempt to unmount the overlay (may fail if not mounted)
		if err := unix.Unmount(snapshotPath, unix.MNT_DETACH); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				// If the snapshot path does not exist, it means it was never
				// created or somehow cleaned up. Let's ignore this error.
				continue

			}
			// Log the error but continue with cleanup
			// The unmount may fail if the namespace is no longer active
			errs = append(errs, fmt.Errorf("unmounting %s: %w", snapshotPath, err))
		}
		for _, dir := range []string{d.getOverlayUpper(snapshotPath), d.getOverlayWork(snapshotPath), snapshotPath} {
			if err := os.RemoveAll(dir); err != nil {
				errs = append(errs, fmt.Errorf("removing %s: %w", dir, err))
			}
		}
	}
	return errors.Join(errs...)
}

// PathForStageFile returns the path for the staging file within the snapshot
// directory. In overlayfs, it's the upper directory, which contains the
// copy-on-write files. We cannot use the merged directory here because the of
// invalid cross-device link errors.
func (d *StackedOverlayFSDriver) PathForStageFile(snapshotDirectory string) string {
	return d.getOverlayUpper(snapshotDirectory)
}

func init() {
	RegisterDriver("stacked-overlayfs", func() Driver { return &StackedOverlayFSDriver{} })
}
