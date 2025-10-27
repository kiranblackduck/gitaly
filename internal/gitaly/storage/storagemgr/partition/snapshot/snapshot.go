package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/gitstorage"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/mode/permission"
	"gitlab.com/gitlab-org/gitaly/v18/internal/helper"
)

// ModeReadOnlyDirectory is the mode given to directories in read-only snapshots.
// It gives the owner read and execute permissions on directories.
const ModeReadOnlyDirectory fs.FileMode = fs.ModeDir | permission.OwnerRead | permission.OwnerExecute

// snapshotStatistics contains statistics related to the snapshot.
type snapshotStatistics struct {
	// creationDuration is the time taken to create the snapshot.
	creationDuration time.Duration
	// directoryCount is the total number of directories created in the snapshot.
	directoryCount int
	// fileCount is the total number of files linked in the snapshot.
	fileCount int
}

// RepositoryStatistics contains statistics related to the repository.
type RepositoryStatistics struct {
	// DirectoryCount is the total number of directories created in the snapshot.
	DirectoryCount int
	// FileCount is the total number of files linked in the snapshot.
	FileCount int
	// MaxDirectoryDepth is the maximum directory nesting depth encountered in the snapshot.
	MaxDirectoryDepth int
	// MaxFilesInSingleDirectory is the maximum number of files found in any single directory.
	MaxFilesInSingleDirectory int
	// HasKeepFiles indicates whether the repository has .keep files in the objects/pack/ directory.
	HasKeepFiles bool
	// HasLogsDirectory indicates whether the repository has a logs/ directory.
	HasLogsDirectory bool
}

// snapshot is a snapshot of a file system's state.
type snapshot struct {
	// root is the absolute path of the snapshot.
	root string
	// prefix is the snapshot root relative to the storage root.
	prefix string
	// readOnly indicates whether the snapshot is a read-only snapshot.
	readOnly bool
	// stats contains statistics related to the snapshot.
	stats snapshotStatistics
	// repositoryPaths contains the paths of individual repository subvolumes
	// that need to be cleaned up. The root itself is just a regular directory.
	repositoryPaths []string
}

// Root returns the root of the snapshot's file system.
func (s *snapshot) Root() string {
	return s.root
}

// Prefix returns the prefix of the snapshot within the original root file system.
func (s *snapshot) Prefix() string {
	return s.prefix
}

// RelativePath returns the given relative path rewritten to point to the relative
// path in the snapshot.
func (s *snapshot) RelativePath(relativePath string) string {
	return filepath.Join(s.prefix, relativePath)
}

// Closes removes the snapshot.
// func (s *snapshot) Close() error {
// 	if s.readOnly {
// 		// Make the directories writable again so we can remove the snapshot.
// 		if err := s.setDirectoryMode(mode.Directory); err != nil {
// 			return fmt.Errorf("make writable: %w", err)
// 		}
// 	}

// 	if err := os.RemoveAll(s.root); err != nil {
// 		return fmt.Errorf("remove all: %w", err)
// 	}

// 	return nil
// }

func (s *snapshot) Close() error {
	var errs []error
	closeTime := time.Now()
	// ... (Permissions code remains the same, as file operations generally need to be sequential)
	if s.readOnly {
		// First, make all btrfs subvolumes writable
		for _, repoPath := range s.repositoryPaths {
			// Make the subvolume writable
			_ = setBtrfsReadOnly(context.Background(), repoPath, false)

			// Restore write permissions to directories inside the subvolume
			// so we can delete files
			_ = storage.SetDirectoryMode(repoPath, mode.Directory)
		}
		// Restore write permissions to parent directories
		_ = os.Chmod(s.root, mode.Directory)
		for _, repoPath := range s.repositoryPaths {
			dir := filepath.Dir(repoPath)
			for dir != s.root && dir != "." && dir != "/" {
				_ = os.Chmod(dir, mode.Directory)
				dir = filepath.Dir(dir)
			}
		}
	}


	// Use a WaitGroup for concurrency
	var wg sync.WaitGroup
	errChan := make(chan error, len(s.repositoryPaths))

	// Now delete individual repository subvolumes concurrently
	for _, repoPath := range s.repositoryPaths {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			// Use the btrfs subvolume delete command directly, it is designed for this
			if err := deleteBtrfsSnapshot(context.Background(), path, false); err != nil {
				errChan <- fmt.Errorf("delete repository snapshot %s: %w", path, err)
			}
		}(repoPath)
	}
	wg.Wait()
	close(errChan)

	for err := range errChan {
		errs = append(errs, err)
	}

	// Finally delete the root
	if err := os.RemoveAll(s.root); err != nil {
		errs = append(errs, fmt.Errorf("delete snapshot root %s: %w", s.root, err))
	}
	if len(errs) > 0 {
		return errors.Join(errs...)
	}
	fmt.Printf("close snapshot took: %v\n", time.Since(closeTime))

	return nil
}


// setDirectoryMode walks the snapshot and sets each directory's mode to the given mode.
func (s *snapshot) setDirectoryMode(mode fs.FileMode) error {
	return storage.SetDirectoryMode(s.root, mode)
}

// newSnapshot creates a new file system snapshot of the given root directory. The snapshot is created by copying
// the directory hierarchy and hard linking the files in place. The copied directory hierarchy is placed
// at snapshotRoot. Only files within Git directories are included in the snapshot. The provided relative
// paths are used to select the Git repositories that are included.
//
// snapshotRoot must be a subdirectory within storageRoot. The prefix of the snapshot within the root file system
// can be retrieved by calling Prefix.
func newSnapshot(ctx context.Context, storageRoot, snapshotRoot string, relativePaths []string, snapshotFilter Filter, readOnly bool) (_ *snapshot, returnedErr error) {
	began := time.Now()

	snapshotPrefix, err := filepath.Rel(storageRoot, snapshotRoot)
	if err != nil {
		return nil, fmt.Errorf("rel snapshot prefix: %w", err)
	}

	s := &snapshot{root: snapshotRoot, prefix: snapshotPrefix, readOnly: readOnly}

	defer func() {
		if returnedErr != nil {
			if err := s.Close(); err != nil {
				returnedErr = errors.Join(returnedErr, fmt.Errorf("close: %w", err))
			}
		}
	}()

	// Create all repository snapshots (they handle their own read-only conversion internally)
	if err := createRepositorySnapshots(ctx, storageRoot, snapshotRoot, relativePaths, snapshotFilter, readOnly, s); err != nil {
		return nil, fmt.Errorf("create repository snapshots: %w", err)
	}

	if readOnly {
		// Now that we've finished creating the snapshot, change the directory permissions to read-only
		// to prevent writing in the snapshot.
		if err := setParentDirectoriesReadOnly(s); err != nil {
			return nil, fmt.Errorf("make parent directories read-only: %w", err)
		}
	}

	s.stats.creationDuration = time.Since(began)
	return s, nil
}

// setParentDirectoriesReadOnly makes all parent directories (non-subvolume directories) read-only.
// This is called after all repository snapshots have been created.
func setParentDirectoriesReadOnly(s *snapshot) error {
	// Walk the snapshot root and make directories read-only, but skip the repository subvolumes
	// since they were already made read-only by createBtrfsSnapshotAndFilter
	repoPathSet := make(map[string]struct{})
	for _, repoPath := range s.repositoryPaths {
		repoPathSet[repoPath] = struct{}{}
	}

	return filepath.Walk(s.root, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if !info.IsDir() {
			return nil
		}

		// Skip repository subvolumes - they're already read-only
		if _, isRepoPath := repoPathSet[path]; isRepoPath {
			return fs.SkipDir
		}

		// Make this parent directory read-only
		if err := os.Chmod(path, ModeReadOnlyDirectory); err != nil {
			return fmt.Errorf("chmod %s: %w", path, err)
		}

		return nil
	})
}

// createRepositorySnapshots creates btrfs snapshots of all repositories at the given relative paths
// and their alternates, then applies filtering to remove unwanted files.
func createRepositorySnapshots(ctx context.Context, storageRoot, snapshotRoot string, relativePaths []string,
	snapshotFilter Filter, readOnly bool, s *snapshot,
) error {
	// Create the root directory always to as the storage would also exist always.
	s.stats.directoryCount++

	if err := ensureDir0700(snapshotRoot); err != nil {
		return fmt.Errorf("mkdir snapshot root: %w", err)
	}

	snapshottedRepositories := make(map[string]struct{}, len(relativePaths))
	for _, relativePath := range relativePaths {
		if _, ok := snapshottedRepositories[relativePath]; ok {
			continue
		}

		if err := createParentDirectories(storageRoot, snapshotRoot, relativePath, &s.stats); err != nil {
			return fmt.Errorf("create parent directories: %w", err)
		}

		if err := storage.ValidateGitDirectory(filepath.Join(storageRoot, relativePath)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				// It's okay if the repository does not exist. We'll create a snapshot without the directory,
				// and the RPC handlers can handle the situation as best fit.
				continue
			}

			// The transaction logic doesn't require the snapshotted repository to be valid. We want to ensure
			// we only snapshot a 'leaf'/project directories in the storage. Otherwise relative paths like
			// `@hashed/xx` could attempt to snapshot an entire subtree. As Gitaly doesn't control the directory
			// hierarchy yet, we achieve this protection by only snapshotting valid Git directories.
			return fmt.Errorf("validate git directory: %w", err)
		}

		if err := createRepositorySnapshot(ctx, storageRoot, snapshotRoot, relativePath, snapshotFilter, readOnly, s); err != nil {
			return fmt.Errorf("create snapshot: %w", err)
		}

		snapshottedRepositories[relativePath] = struct{}{}

		// Read the repository's 'objects/info/alternates' file to figure out whether it is connected
		// to an alternate. If so, we need to include the alternate repository in the snapshot along
		// with the repository itself to ensure the objects from the alternate are also available.
		if alternate, err := gitstorage.ReadAlternatesFile(filepath.Join(snapshotRoot, relativePath)); err != nil && !errors.Is(err, gitstorage.ErrNoAlternate) {
			return fmt.Errorf("get alternate path: %w", err)
		} else if alternate != "" {
			// The repository had an alternate. The path is a relative from the repository's 'objects' directory
			// to the alternate's 'objects' directory. Build the relative path of the alternate repository.
			alternateRelativePath := filepath.Dir(filepath.Join(relativePath, "objects", alternate))
			if _, ok := snapshottedRepositories[alternateRelativePath]; ok {
				continue
			}

			if err := createParentDirectories(storageRoot, snapshotRoot, alternateRelativePath, &s.stats); err != nil {
				return fmt.Errorf("create parent directories: %w", err)
			}

			// Include the alternate repository in the snapshot as well.
			if err := createRepositorySnapshot(ctx,
				storageRoot,
				snapshotRoot,
				alternateRelativePath,
				snapshotFilter,
				readOnly,
				s,
			); err != nil {
				return fmt.Errorf("create alternate snapshot: %w", err)
			}

			snapshottedRepositories[alternateRelativePath] = struct{}{}
		}
	}
	return nil
}

// createParentDirectories creates the parent directory hierarchy of the repository. It also doesn't consider the
// permissions in the storage. While not 100% correct, we have no logic that cares about the storage hierarchy above
// repositories.
//
// The repository's directory itself is not yet created as whether it should be created depends on whether the
// repository exists or not.
func createParentDirectories(storageRoot, snapshotRoot, relativePath string, stats *snapshotStatistics) error {
	var (
		currentRelativePath string
		currentSuffix       = filepath.Dir(relativePath)
		hasMore             = true
	)

	for hasMore {
		var prefix string
		prefix, currentSuffix, hasMore = strings.Cut(currentSuffix, "/")
		currentRelativePath = filepath.Join(currentRelativePath, prefix)

		if _, err := os.Lstat(filepath.Join(storageRoot, currentRelativePath)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				break
			}

			return fmt.Errorf("stat parent directory: %w", err)
		}

		if err := os.Mkdir(filepath.Join(snapshotRoot, currentRelativePath), mode.Directory); err != nil {
			if errors.Is(err, fs.ErrExist) {
				// It's possible a parent directory has been already created as part of snapshotting
				// another repository into this snapshot. Continue as we don't know if all of the
				// parent directories have been created.
				continue
			}

			return fmt.Errorf("create parent directory: %w", err)
		}
		stats.directoryCount++
	}

	return nil
}

// ensureDir0700 creates path (and parents) and enforces 0700 permissions.
// This guarantees the created directory has owner-only permissions regardless of umask.
func ensureDir0700(path string) error {
	if err := os.MkdirAll(path, 0o700); err != nil {
		return fmt.Errorf("create parent directories: %w", err)
	}
	// Explicitly set permissions to 0700 to avoid umask influence and ensure tests that
	// assert specific directory modes are stable.
	if err := os.Chmod(path, 0o700); err != nil {
		return fmt.Errorf("set directory permissions: %w", err)
	}
	return nil
}

// createRepositorySnapshot snapshots a repository's current state at snapshotPath. This is done by
// recreating the repository's directory structure and hard linking the repository's files in their
// correct locations there. This effectively does a copy-free clone of the repository. Since the files
// are shared between the snapshot and the repository, they must not be modified. Git doesn't modify
// existing files but writes new ones so this property is upheld.
// func createRepositorySnapshot(ctx context.Context, storageRoot, snapshotRoot, relativePath string,
// 	snapshotFilter Filter, stats *snapshotStatistics,
// ) error {
// 	if err := createDirectorySnapshot(ctx, filepath.Join(storageRoot, relativePath),
// 		filepath.Join(snapshotRoot, relativePath),
// 		snapshotFilter, stats); err != nil {
// 		return fmt.Errorf("create directory snapshot: %w", err)
// 	}
// 	return nil
// }

// createRepositorySnapshot creates a snapshot of a repository using btrfs snapshots.
// The source repository is expected to be a btrfs subvolume for optimal performance.
// If the source is not a btrfs subvolume, it will be converted to one first.
func createRepositorySnapshot(ctx context.Context, storageRoot, snapshotRoot, relativePath string,
	snapshotFilter Filter, readOnly bool, s *snapshot,
) error {
	totalStart := time.Now()
	originalPath := filepath.Join(storageRoot, relativePath)
	snapshotPath := filepath.Join(snapshotRoot, relativePath)

	// Check if the original directory exists
	statStart := time.Now()
	if _, err := os.Stat(originalPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat original directory: %w", err)
	}
	fmt.Printf("os.Stat took: %v\n", time.Since(statStart))

	// Check if the source is a btrfs subvolume
	checkStart := time.Now()
	isBtrfsSubvolume, err := isBtrfsSubvolume(originalPath)
	fmt.Printf("isBtrfsSubvolume took: %v\n", time.Since(checkStart))

	if err != nil {
		return fmt.Errorf("check if btrfs subvolume: %w", err)
	}

	// If it's not a subvolume, convert it to one
	if !isBtrfsSubvolume {
		convertStart := time.Now()
		if err := convertToSubvolume(ctx, originalPath); err != nil {
			return fmt.Errorf("convert to subvolume: %w", err)
		}
		fmt.Printf("convertToSubvolume took: %v\n", time.Since(convertStart))
	}

	// Now create the btrfs snapshot and apply filtering
	snapshotStart := time.Now()
	if err := createBtrfsSnapshotAndFilter(ctx, originalPath, snapshotPath, snapshotFilter, readOnly, s); err != nil {
		return fmt.Errorf("create btrfs snapshot and filter: %w", err)
	}
	fmt.Printf("createBtrfsSnapshotAndFilter took: %v\n", time.Since(snapshotStart))

	// Track this repository subvolume for cleanup
	s.repositoryPaths = append(s.repositoryPaths, snapshotPath)

	fmt.Printf("TOTAL createRepositorySnapshot took: %v\n", time.Since(totalStart))
	return nil
}

// createBtrfsSnapshotAndFilter creates a btrfs snapshot and applies filtering.
func createBtrfsSnapshotAndFilter(ctx context.Context, originalPath, snapshotPath string,
	snapshotFilter Filter, readOnly bool, s *snapshot,
) error {
	// Create btrfs snapshot - always create as writable initially
	if err := createBtrfsSnapshot(ctx, originalPath, snapshotPath, false); err != nil {
		return fmt.Errorf("create btrfs snapshot: %w", err)
	}

	// Apply the filter by removing unwanted files/directories from the snapshot
	filterStart := time.Now()
	if err := applyFilterToSnapshot(ctx, snapshotPath, snapshotFilter, &s.stats); err != nil {
		return fmt.Errorf("apply filter to snapshot: %w", err)
	}
	fmt.Printf("applyFilterToSnapshot took: %v\n", time.Since(filterStart))

	// If we're making a read-only snapshot, make the btrfs subvolume read-only
	if readOnly {
		// First, set all directories within this subvolume to read-only permissions
		// This changes the actual permission bits that will be visible to users
		if err := storage.SetDirectoryMode(snapshotPath, ModeReadOnlyDirectory); err != nil {
			return fmt.Errorf("set directory mode: %w", err)
		}
		// Make the btrfs subvolume read-only
		// This protects the files without needing to change directory permissions
		if err := setBtrfsReadOnly(ctx, snapshotPath, true); err != nil {
			return fmt.Errorf("make snapshot read-only: %w", err)
		}
	}

	return nil
}

// applyFilterToSnapshot walks through the snapshot and removes files/directories that don't match the filter.
func applyFilterToSnapshot(ctx context.Context, snapshotPath string, matcher Filter, stats *snapshotStatistics) error {
	// We need to walk the snapshot and remove files that don't match the filter
	// We collect paths to remove first, then remove them in reverse order (deepest first)
	var pathsToRemove []string

	err := filepath.Walk(snapshotPath, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}

		if err := ctx.Err(); err != nil {
			return err
		}

		relativePath, err := filepath.Rel(snapshotPath, path)
		if err != nil {
			return fmt.Errorf("rel: %w", err)
		}

		// Skip the root directory
		if relativePath == "." {
			return nil
		}

		if !matcher.Matches(relativePath) {
			pathsToRemove = append(pathsToRemove, path)
			if info.IsDir() {
				return fs.SkipDir
			}
		} else {
			// Count the files and directories that we're keeping
			if info.IsDir() {
				stats.directoryCount++
			} else if info.Mode().IsRegular() {
				stats.fileCount++
			}
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("walk snapshot: %w", err)
	}

	// Remove paths in reverse order (deepest first)
	for i := len(pathsToRemove) - 1; i >= 0; i-- {
		if err := os.RemoveAll(pathsToRemove[i]); err != nil {
			return fmt.Errorf("remove filtered path %s: %w", pathsToRemove[i], err)
		}
	}

	return nil
}

// createBtrfsSnapshot creates a btrfs subvolume snapshot from source to destination.
// If readOnly is true, the snapshot will be created as a read-only subvolume.
func createBtrfsSnapshot(ctx context.Context, source, destination string, readOnly bool) error {
	// Build the btrfs subvolume snapshot command
	args := []string{"subvolume", "snapshot"}

	// Add read-only flag if requested
	if readOnly {
		args = append(args, "-r")
	}

	args = append(args, source, destination)

	cmd := exec.CommandContext(ctx, "btrfs", args...)

	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("btrfs snapshot failed: %w, output: %s", err, string(output))
	}

	return nil
}

// isBtrfsSubvolume checks if the given path is a btrfs subvolume.
func isBtrfsSubvolume(path string) (bool, error) {
	var stat syscall.Stat_t
	if err := syscall.Stat(path, &stat); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, nil
		}
		return false, fmt.Errorf("stat path: %w", err)
	}

	// Btrfs subvolumes always have inode number 256
	// This is BTRFS_FIRST_FREE_OBJECTID
	fmt.Printf("isBtrfsSubvolume: path=%s, inode=%d\n", path, stat.Ino)
	return stat.Ino == 256, nil
}

// convertToSubvolume converts a regular directory to a btrfs subvolume in place.
func convertToSubvolume(ctx context.Context, path string) error {
	fmt.Println("Converting to btrfs subvolume:", path)
	// Acquire an exclusive lock on the repository
	lockPath := path + ".lock"
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0644)
	if err != nil {
		return fmt.Errorf("acquire lock: %w", err)
	}
	defer func() {
		lockFile.Close()
		os.Remove(lockPath)
	}()

	tempPath := path + ".subvol-temp"

	// Clean up any existing temp subvolume from previous failed attempts
	if _, err := os.Stat(tempPath); err == nil {
		if err := deleteBtrfsSnapshot(ctx, tempPath, false); err != nil {
			return fmt.Errorf("cleanup existing temp subvolume: %w", err)
		}
	}

	// Create new subvolume with temporary name
	cmd := exec.CommandContext(ctx, "btrfs", "subvolume", "create", tempPath)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("create subvolume: %w, output: %s", err, string(output))
	}

	var cleanupTemp bool = true
	defer func() {
		if cleanupTemp {
			_ = deleteBtrfsSnapshot(ctx, tempPath, false)
		}
	}()

// Copy contents from old directory to new subvolume
	cmd = exec.CommandContext(ctx, "cp", "-a", path+"/.", tempPath+"/")
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("copy contents: %w, output: %s", err, string(output))
	}


	// Atomic swap using rename
	backupPath := path + ".old-backup"
	
	// Rename old to backup
	if err := os.Rename(path, backupPath); err != nil {
		return fmt.Errorf("backup old directory: %w", err)
	}
	
	// Ensure cleanup of backup
	defer func() {
		if cleanupTemp {
			// Restore backup if something failed
			_ = os.Rename(backupPath, path)
		} else {
			// Remove backup on success
			_ = os.RemoveAll(backupPath)
		}
	}()

	// Rename subvolume to original path
	if err := os.Rename(tempPath, path); err != nil {
		return fmt.Errorf("rename subvolume: %w", err)
	}

	cleanupTemp = false
	return nil
}

// setBtrfsReadOnly sets or unsets the read-only property of a btrfs subvolume.
func setBtrfsReadOnly(ctx context.Context, path string, readOnly bool) error {
	value := "false"
	if readOnly {
		value = "true"
	}

	cmd := exec.CommandContext(ctx, "btrfs", "property", "set", "-ts", path, "ro", value)

	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("btrfs property set ro=%s failed: %w for path: %s, output: %s", value, err, path, string(output))
	}

	return nil
}

// deleteBtrfsSnapshot deletes a btrfs subvolume snapshot.
// If the snapshot is read-only, it first changes it to read-write before deletion.
func deleteBtrfsSnapshot(ctx context.Context, snapshotPath string, wasReadOnly bool) error {
	// Check if the snapshot exists
	if _, err := os.Stat(snapshotPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat snapshot: %w", err)
	}

	// If it was a read-only snapshot, ensure it's writable before deletion
	if wasReadOnly {
		// Try to make it writable (ignore errors - it might not be a subvolume)
		_ = setBtrfsReadOnly(ctx, snapshotPath, false)

		// Also restore directory write permissions
		_ = storage.SetDirectoryMode(snapshotPath, mode.Directory)
	}

	// Try to delete as a btrfs subvolume first
	cmd := exec.CommandContext(ctx, "btrfs", "subvolume", "delete", snapshotPath)
	// fmt.Println("Deleting btrfs subvolume:", snapshotPath)
	if err := cmd.Run(); err != nil {
	// If that failed, try regular removal
		if err := os.RemoveAll(snapshotPath); err != nil {
			return fmt.Errorf("failed to delete %s as subvolume or directory: %w", snapshotPath, err)
		}
	} 

	return nil
}

// createDirectorySnapshot recursively recreates the directory structure from originalDirectory into
// snapshotDirectory and hard links files into the same locations in snapshotDirectory.
//
// matcher is needed to track which paths we want to include in the snapshot.
func createDirectorySnapshot(ctx context.Context, originalDirectory, snapshotDirectory string, matcher Filter, stats *snapshotStatistics) error {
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

		if !matcher.Matches(relativePath) {
			if info.IsDir() {
				return fs.SkipDir
			}
			return nil
		}

		newPath := filepath.Join(snapshotDirectory, relativePath)
		if info.IsDir() {
			stats.directoryCount++
			if err := os.Mkdir(newPath, info.Mode().Perm()); err != nil {
				return fmt.Errorf("create dir: %w", err)
			}
		} else if info.Mode().IsRegular() {
			stats.fileCount++
			if err := helper.ReflinkWithPermissions(oldPath, newPath); err != nil {
				return fmt.Errorf("link file: %w", err)
			}
		} else {
			return fmt.Errorf("unsupported file mode: %q", info.Mode())
		}

		return nil
	}); err != nil {
		return fmt.Errorf("walk: %w", err)
	}

	return nil
}
