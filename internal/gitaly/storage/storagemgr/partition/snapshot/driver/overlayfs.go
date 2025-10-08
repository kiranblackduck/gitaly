//go:build linux

package driver

import (
	"context"
	"errors"
	"fmt"
	"os"
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
	"golang.org/x/sys/unix"
)

// OverlayFSDriver implements the Driver interface using Linux rootless overlayfs
// to create copy-on-write snapshots. This driver uses user and mount namespaces
// to create overlay mounts without requiring root privileges.
type OverlayFSDriver struct{}

func (d *OverlayFSDriver) Name() string { return "overlayfs" }

// CheckCompatibility now calls Initialize once.
func (d *OverlayFSDriver) CheckCompatibility() error {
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
func (d *OverlayFSDriver) CreateDirectorySnapshot(ctx context.Context, originalDirectories []string, snapshotDirectory string, matcher filter.Filter, stats *SnapshotStatistics) error {
	originalDirectory := originalDirectories[0]
	if _, err := os.Stat(originalDirectory); err != nil {
		// The directory being snapshotted does not exist. This is fine as the transaction
		// may be about to create it.
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat original directory %s: %w", originalDirectory, err)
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

	if err := d.mountOverlay(originalDirectory, upperDir, workDir, snapshotDirectory); err != nil {
		return fmt.Errorf("mount overlay: %w", err)
	}

	return nil
}

// only mount, no namespace juggling
func (d *OverlayFSDriver) mountOverlay(lower, upper, work, merged string) error {
	// opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,volatile,index=off,redirect_dir=off,xino=off,metacopy=off,userxattr", lower, upper, work)
	// some file system does't support userxattr
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,volatile,index=off,redirect_dir=off,xino=off,metacopy=off", lower, upper, work)
	return unix.Mount("overlay", merged, "overlay", 0, opts)
}

// testOverlayMount creates a temporary overlay mount to verify overlayfs functionality
// using user namespaces for rootless operation, similar to unshare -Urim
func (d *OverlayFSDriver) testOverlayMount() error {
	// Create temporary directories
	testSource, err := os.MkdirTemp("", "overlayfs-test-*")
	if err != nil {
		return fmt.Errorf("creating testSource temp dir: %w", err)
	}
	defer os.RemoveAll(testSource)

	testDestination, err := os.MkdirTemp("", "overlayfs-test-*")
	if err != nil {
		return fmt.Errorf("creating testDestination temp dir: %w", err)
	}
	defer os.RemoveAll(testDestination)

	if err := d.CreateDirectorySnapshot(context.Background(), []string{testSource}, testDestination, filter.FilterFunc(func(string) bool { return true }), &SnapshotStatistics{}); err != nil {
		return fmt.Errorf("testing create snapshot: %w", err)
	}

	return nil
}

// getOverlayUpper returns the path to the upper directory for the overlay snapshot
// This is temporary and should be cleaned up after the snapshot is closed.
func (d *OverlayFSDriver) getOverlayUpper(snapshotPath string) string {
	return snapshotPath + ".overlay-upper"
}

// getOverlayWork returns the path to the work directory for the overlay snapshot
// This is temporary and should be cleaned up after the snapshot is closed.
func (d *OverlayFSDriver) getOverlayWork(snapshotPath string) string {
	return snapshotPath + ".overlay-work"
}

// Close cleans up the overlay snapshot by unmounting the overlay and removing all directories
func (d *OverlayFSDriver) Close(snapshotPaths []string) error {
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
func (d *OverlayFSDriver) PathForStageFile(snapshotDirectory string) string {
	return d.getOverlayUpper(snapshotDirectory)
}

func init() {
	RegisterDriver("overlayfs", func() Driver { return &OverlayFSDriver{} })
}
