//go:build linux

package driver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
	"golang.org/x/sys/unix"
)

// OverlayFSDriver implements the Driver interface using Linux rootless overlayfs
// to create copy-on-write snapshots. This driver uses user and mount namespaces
// to create overlay mounts without requiring root privileges.
type StackedOverlayFSDriver struct {
	baseLayerLockMgr sync.Map
	storageRoot      string
	workingDir       string
}

func (d *StackedOverlayFSDriver) Name() string { return "stacked-overlayfs" }

// CheckCompatibility now calls Initialize once.
func (d *StackedOverlayFSDriver) CheckCompatibility() error {
	//if err := d.testOverlayMount(); err != nil {
	//	return fmt.Errorf("testing overlay mount: %w", err)
	//}
	return nil
}

// CreateDirectorySnapshot assumes Initialize has already run.
// From https://gitlab.com/gitlab-org/gitaly/-/issues/5737, we'll create a
// migration that cleans up unnecessary files and directories and leaves
// critical ones left. This removes the need for this filter in the future.
// Deepclone driver keeps the implemetation of this filter for now. However,
// it walks the directory anyway, hence the performance impact stays the
// same regardless. Filter is skipped intentionally.
func (d *StackedOverlayFSDriver) CreateDirectorySnapshot(ctx context.Context, originalDirectory, snapshotDirectory string, matcher filter.Filter, stats *SnapshotStatistics) error {
	if _, err := os.Stat(originalDirectory); err != nil {
		// The directory being snapshotted does not exist. This is fine as the transaction
		// may be about to create it.
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat original directory %s: %w", originalDirectory, err)
	}

	repoRelativePath, err := filepath.Rel(d.storageRoot, originalDirectory)
	if err != nil {
		return fmt.Errorf("relative path: %w", err)
	}

	startTime := time.Now()
	defer func() { stats.CreationDuration = time.Since(startTime) }()

	// Create a read-only base if not exist yet
	readOnlyBase := filepath.Join(d.workingDir, repoRelativePath, "base")
	if _, err := os.Stat(readOnlyBase); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			lock := d.getPathLock(repoRelativePath)
			if err := d.createReadOnlyBase(ctx, lock, repoRelativePath, originalDirectory, readOnlyBase, stats); err != nil {
				return fmt.Errorf("create base layer %s: %w", readOnlyBase, err)
			}
		} else {
			return fmt.Errorf("stat base layer %s: %w", readOnlyBase, err)
		}
	}

	// ALWAYS acquire read lock before using the directory
	lock := d.getPathLock(repoRelativePath)
	lock.RLock() // block if some is writing to it
	defer lock.RUnlock()

	// Once we see readOnlyBase dir, it is ready to read
	sealedLayerDir := filepath.Join(d.workingDir, repoRelativePath, "sealed")

	// stack sealed layer on top of readOnlyBase, sealed layer should have LSN sorted
	// os.ReadDir returns all its directory entries sorted by filename, so we trust it is LSN sorted first
	sealedLayers, err := os.ReadDir(sealedLayerDir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read sealed layer dir %s: %w", sealedLayerDir, err)
	}
	lowerDirs := make([]string, len(sealedLayers)+1)
	lowerDirs[len(sealedLayers)] = readOnlyBase // Read only base lies on the rightmost, since it should be the lowest
	// the larger the LSN, the left it stays. The rightmost is the smallest and closest to readOnlyBase
	for i, j := 0, len(sealedLayers)-1; i < len(sealedLayers); i, j = i+1, j-1 {
		lowerDirs[j] = filepath.Join(sealedLayerDir, sealedLayers[i].Name())
	}
	lower := strings.Join(lowerDirs, ":")

	upperDir := d.getOverlayUpper(snapshotDirectory)
	workDir := d.getOverlayWork(snapshotDirectory)

	for _, dir := range []string{upperDir, workDir, snapshotDirectory} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create upper and work directory %s: %w", dir, err)
		}
	}

	if err := d.mountOverlay(lower, upperDir, workDir, snapshotDirectory, len(lowerDirs)); err != nil {
		return fmt.Errorf("mount overlay: %w", err)
	}

	return nil
}

func (d *StackedOverlayFSDriver) createReadOnlyBase(ctx context.Context, lock *sync.RWMutex, repoRelativePath, originalDirectory, readOnlyBase string, stats *SnapshotStatistics) error {
	if !lock.TryLock() {
		// someone else is writing
		return nil
	}
	defer lock.Unlock()

	// Double-check after acquiring lock
	if _, err := os.Stat(readOnlyBase); err == nil {
		return nil // another goroutine created it
	}

	// Create in temporary location
	tempBase := readOnlyBase + ".tmp"
	if err := os.MkdirAll(tempBase, 0755); err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	defer os.RemoveAll(tempBase)

	if err := filepath.Walk(originalDirectory, func(oldPath string, info fs.FileInfo, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && oldPath == originalDirectory {
				// The directory being snapshotted does not exist. This is fine as the transaction
				// may be about to create it.
				return nil
			}

			return err
		}

		relativePath, err := filepath.Rel(originalDirectory, oldPath)
		if err != nil {
			return fmt.Errorf("rel: %w", err)
		}

		newPath := filepath.Join(tempBase, relativePath)
		if info.IsDir() {
			stats.DirectoryCount++
			if err := os.Mkdir(newPath, info.Mode().Perm()); err != nil {
				if !os.IsExist(err) {
					return fmt.Errorf("create dir: %w", err)
				}
			}
		} else if info.Mode().IsRegular() {
			stats.FileCount++
			if err := os.Link(oldPath, newPath); err != nil {
				return fmt.Errorf("link file: %w", err)
			}
		} else {
			return fmt.Errorf("unsupported file mode: %q", info.Mode())
		}

		return nil
	}); err != nil {
		return fmt.Errorf("walk: %w", err)
	}

	// Atomically rename to final location
	if err := os.Rename(tempBase, readOnlyBase); err != nil {
		return fmt.Errorf("rename: %w", err)
	}

	return nil
}

func (d *StackedOverlayFSDriver) getPathLock(path string) *sync.RWMutex {
	// LoadOrStore is atomic
	actual, _ := d.baseLayerLockMgr.LoadOrStore(path, &sync.RWMutex{})
	return actual.(*sync.RWMutex)
}

// only mount, no namespace juggling
func (d *StackedOverlayFSDriver) mountOverlay(lower, upper, work, merged string, layerCount int) error {
	// opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,volatile,index=off,redirect_dir=off,xino=off,metacopy=off,userxattr", lower, upper, work)
	//opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,volatile,index=off,redirect_dir=off,xino=off,metacopy=off", lower, upper, work)
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s", lower, upper, work)
	maxOptBytes := 4096
	if len(opts) > maxOptBytes {
		return fmt.Errorf("mount opts too long (%d, %d layers), max is %d", len(opts), layerCount, maxOptBytes)
	}
	if err := unix.Mount("overlay", merged, "overlay", 0, opts); err != nil {
		return fmt.Errorf("mount overlay: %w, opts is %s, merged layer is %s", err, opts, merged)
	}
	return nil
}

// testOverlayMount creates a temporary overlay mount to verify overlayfs functionality
// using user namespaces for rootless operation, similar to unshare -Urim
func (d *StackedOverlayFSDriver) testOverlayMount() error {
	// Create temporary directories
	testSource, err := os.MkdirTemp(d.storageRoot, "overlayfs-test-*")
	if err != nil {
		return fmt.Errorf("creating testSource temp dir: %w", err)
	}
	defer os.RemoveAll(testSource)
	repoRelativePath, err := filepath.Rel(d.storageRoot, testSource)
	sealLayerDir := filepath.Join(d.workingDir, repoRelativePath, "sealed")
	if err := os.MkdirAll(sealLayerDir, 0755); err != nil {
		return fmt.Errorf("creating sealed dir: %w", err)
	}
	_, err = os.MkdirTemp(sealLayerDir, "layer1-*")
	if err != nil {
		return fmt.Errorf("creating sealed layer1 dir: %w", err)
	}
	_, err = os.MkdirTemp(sealLayerDir, "layer2-*")
	if err != nil {
		return fmt.Errorf("creating sealed layer2 dir: %w", err)
	}
	defer os.RemoveAll(filepath.Join(d.workingDir, repoRelativePath))

	testDestination, err := os.MkdirTemp(d.storageRoot, "overlayfs-test-*")
	if err != nil {
		return fmt.Errorf("creating testDestination temp dir: %w", err)
	}
	defer os.RemoveAll(testDestination)

	if err := d.CreateDirectorySnapshot(context.Background(), testSource, testDestination, filter.FilterFunc(func(string) bool { return true }), &SnapshotStatistics{}); err != nil {
		return fmt.Errorf("testing create snapshot: %w", err)
	}
	defer d.Close([]string{testDestination})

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
	RegisterDriver("stacked-overlayfs", func(storageRoot string) Driver {
		if err := os.MkdirAll(filepath.Join(storageRoot, "stacked-overlayfs"), 0755); err != nil {
			// TODO overlayfs hack
			// need better then panic
			panic(err)
		}

		return &StackedOverlayFSDriver{
			storageRoot: storageRoot,
			workingDir:  filepath.Join(storageRoot, "stacked-overlayfs"),
		}
	})
}
