//go:build linux

package driver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
	logger "gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"golang.org/x/sys/unix"
)

const (
	lowerDirXattr     = "user.gtl.ovl.lo"
	relativePathXattr = "user.gtl.rel"
)

// OverlayFSDriver implements the Driver interface using Linux rootless overlayfs
// to create copy-on-write snapshots. This driver uses user and mount namespaces
// to create overlay mounts without requiring root privileges.
type StackedOverlayFSDriver struct {
	logger           logger.Logger
	baseLayerLockMgr sync.Map
	storageRoot      string
	workingDir       string

	sealedCache *LayerCache
	ovlMgr      *StackedOvlManager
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
func (d *StackedOverlayFSDriver) CreateDirectorySnapshot(ctx context.Context, originalDirectory, snapshotDirectory string, matcher filter.Filter,
	stats *SnapshotStatistics, currentLSN storage.LSN) error {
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
	defer func() {
		stats.CreationDuration = time.Since(startTime)
		d.logger.Info(fmt.Sprintf("snapshot %s CreationDuration is %d ms", snapshotDirectory, stats.CreationDuration.Milliseconds()))
	}()

	base, sealed, err := d.ovlMgr.Layers(ctx, originalDirectory, repoRelativePath, currentLSN)
	slices.Reverse(sealed)
	lowerDirs := append(sealed, base)
	lower := strings.Join(lowerDirs, ":")
	lowerDirCalculation := time.Since(startTime)
	lowerDirCalculationNow := time.Now()

	upperDir := d.getOverlayUpper(snapshotDirectory)
	workDir := d.getOverlayWork(snapshotDirectory)

	for _, dir := range []string{upperDir, workDir, snapshotDirectory} {
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create upper and work directory %s: %w", dir, err)
		}
	}
	mountingTimePrepare := time.Since(lowerDirCalculationNow)
	mountingTimePrepareNow := time.Now()

	if err := d.mountOverlay(lower, upperDir, workDir, snapshotDirectory, len(lowerDirs)); err != nil {
		return fmt.Errorf("mount overlay: %w", err)
	}
	if err := d.ovlMgr.TrackUsage(repoRelativePath, lower, 1); err != nil {
		return fmt.Errorf("track lower layer usage: %w", err)
	}
	if err := unix.Setxattr(snapshotDirectory, lowerDirXattr, []byte(lower), 0); err != nil {
		return fmt.Errorf("failed to set xattr gitaly.ovl.lower: %v\n", err)
	}
	if err := unix.Setxattr(snapshotDirectory, relativePathXattr, []byte(repoRelativePath), 0); err != nil {
		return fmt.Errorf("failed to set xattr gitaly.ovl.lower: %v\n", err)
	}
	mountingTime := time.Since(mountingTimePrepareNow)
	d.logger.Info(
		fmt.Sprintf("mount overlay time consumption %s: lowerDirCalculation %d, mountingTimePrepare %d, mountingTime %d",
			snapshotDirectory, lowerDirCalculation.Milliseconds(),
			mountingTimePrepare.Milliseconds(), mountingTime.Milliseconds()))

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
	//tempBase := readOnlyBase + ".tmp"
	tempBase := readOnlyBase
	if err := os.MkdirAll(tempBase, 0755); err != nil {
		return fmt.Errorf("create temp dir: %w", err)
	}
	//defer os.RemoveAll(tempBase)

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
	//if err := os.Rename(tempBase, readOnlyBase); err != nil {
	//	return fmt.Errorf("rename: %w", err)
	//}

	// Create base dir in lower dir cache
	//d.lowerDirCache[repoRelativePath] = []string{readOnlyBase}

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
	opts := fmt.Sprintf("lowerdir=%s,upperdir=%s,workdir=%s,userxattr", lower, upper, work)
	d.logger.Info(fmt.Sprintf("snapshot %s with options %s", merged, opts))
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

	if err := d.CreateDirectorySnapshot(context.Background(), testSource, testDestination, filter.FilterFunc(func(string) bool { return true }), &SnapshotStatistics{}, 0); err != nil {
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

		var lower, repoRelativePath string
		buf := make([]byte, 1024*4)
		n, err := unix.Getxattr(snapshotPath, lowerDirXattr, buf)
		if err != nil {
			errs = append(errs, fmt.Errorf("getting xattr %s: %w", snapshotPath, err))
		}
		if n > 0 {
			lower = string(buf[:n])
		}
		n, err = unix.Getxattr(snapshotPath, relativePathXattr, buf)
		if err != nil {
			errs = append(errs, fmt.Errorf("getting xattr %s: %w", snapshotPath, err))
		}
		if n > 0 {
			repoRelativePath = string(buf[:n])
		}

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
		if err := d.ovlMgr.TrackUsage(repoRelativePath, lower, -1); err != nil {
			errs = append(errs, fmt.Errorf("tracking %s: %w", snapshotPath, err))
		}
		if err := d.ovlMgr.Cleanup(repoRelativePath); err != nil {
			d.ovlMgr.logger.Warn(err.Error())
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
	RegisterDriver("stacked-overlayfs", func(storageRoot string, logger logger.Logger) Driver {

		workingDir := filepath.Join(storageRoot, "stacked-overlayfs")
		if err := os.MkdirAll(workingDir, 0755); err != nil {
			// TODO overlayfs hack
			// need better then panic
			panic(err)
		}

		ovlMgr := NewStackedOvlManager(logger, storageRoot, workingDir)

		return &StackedOverlayFSDriver{
			logger:      logger,
			storageRoot: storageRoot,
			workingDir:  workingDir,
			sealedCache: NewLayerCache(logger, workingDir, 1000*time.Second),
			ovlMgr:      ovlMgr,
		}
	})
}
