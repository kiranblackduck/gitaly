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
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/gitstorage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode/permission"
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
	// tempRoot is the temporary filtered directory used before creating the btrfs snapshot.
	// This needs to be cleaned up if the snapshot creation fails.
	tempRoot string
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
func (s *snapshot) Close() error {
	var errs []error

	// Clean up temp subvolume if it exists (from the filtering step)
	if s.tempRoot != "" {
		if err := deleteBtrfsSnapshot(context.Background(), s.tempRoot, false); err != nil {
			errs = append(errs, fmt.Errorf("remove temp subvolume: %w", err))
		}
	}

	// Delete the btrfs subvolume snapshot
	if err := deleteBtrfsSnapshot(context.Background(), s.root, s.readOnly); err != nil {
		errs = append(errs, fmt.Errorf("delete btrfs snapshot: %w", err))
	}

	if len(errs) > 0 {
		return errors.Join(errs...)
	}

	return nil
}

// deleteBtrfsSnapshot deletes a btrfs subvolume snapshot.
// If the snapshot is read-only, it first changes it to read-write before deletion.
func deleteBtrfsSnapshot(ctx context.Context, snapshotPath string, readOnly bool) error {
	// Check if the snapshot exists
	if _, err := os.Stat(snapshotPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// Already deleted or never created
			return nil
		}
		return fmt.Errorf("stat snapshot: %w", err)
	}

	// If the snapshot is read-only, we must first change it to read-write
	// before we can delete it
	if readOnly {
		// Use btrfs property set to change read-only to false
		cmd := exec.CommandContext(ctx, "btrfs", "property", "set", "-ts", snapshotPath, "ro", "false")
		
		if output, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("btrfs property set ro=false failed: %w, output: %s", err, string(output))
		}
	}

	// Now delete the subvolume
	// This is the ONLY way to properly delete a btrfs subvolume
	cmd := exec.CommandContext(ctx, "btrfs", "subvolume", "delete", snapshotPath)

	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("btrfs subvolume delete failed: %w, output: %s", err, string(output))
	}

	return nil
}

// setDirectoryMode walks the snapshot and sets each directory's mode to the given mode.
func (s *snapshot) setDirectoryMode(mode fs.FileMode) error {
	return storage.SetDirectoryMode(s.root, mode)
}

// newSnapshot creates a new file system snapshot of the given root directory. The snapshot is created by:
// 1. First creating a btrfs subvolume for the temporary filtered view
// 2. Creating a filtered view with hard links in that subvolume
// 3. Then creating a btrfs snapshot of that filtered subvolume
// 4. Finally removing the temporary filtered subvolume
//
// snapshotRoot must be a subdirectory within storageRoot. The prefix of the snapshot within the root file system
// can be retrieved by calling Prefix.
func newSnapshot(ctx context.Context, storageRoot, snapshotRoot string, relativePaths []string, snapshotFilter Filter, readOnly bool) (_ *snapshot, returnedErr error) {
	began := time.Now()

	snapshotPrefix, err := filepath.Rel(storageRoot, snapshotRoot)
	if err != nil {
		return nil, fmt.Errorf("rel snapshot prefix: %w", err)
	}

	// Create a temporary directory path for the filtered view
	tempRoot := snapshotRoot + ".filtered-temp"
	
	s := &snapshot{
		root:     snapshotRoot,
		prefix:   snapshotPrefix,
		readOnly: readOnly,
		tempRoot: tempRoot,
	}

	defer func() {
		if returnedErr != nil {
			if err := s.Close(); err != nil {
				returnedErr = errors.Join(returnedErr, fmt.Errorf("close: %w", err))
			}
		}
	}()

	// Step 1: Create a btrfs subvolume for the filtered view
	// This is required because you can only snapshot btrfs subvolumes, not regular directories
	if err := createBtrfsSubvolume(ctx, tempRoot); err != nil {
		return nil, fmt.Errorf("create temp subvolume: %w", err)
	}

	// Step 2: Create filtered view with hard links in the subvolume
	if err := createRepositorySnapshots(ctx, storageRoot, tempRoot, relativePaths, snapshotFilter, &s.stats); err != nil {
		return nil, fmt.Errorf("create filtered view: %w", err)
	}

	// Step 3: Create btrfs snapshot from the filtered subvolume
	if err := createBtrfsSnapshot(ctx, tempRoot, snapshotRoot, readOnly); err != nil {
		return nil, fmt.Errorf("create btrfs snapshot: %w", err)
	}

	// Step 4: Clean up the temp subvolume
	if err := deleteBtrfsSnapshot(ctx, tempRoot, false); err != nil {
		return nil, fmt.Errorf("delete temp subvolume: %w", err)
	}
	s.tempRoot = "" // Mark as cleaned up

	// Note: We no longer need to set directory permissions after snapshot creation
	// because btrfs read-only snapshots are enforced at the filesystem level via the -r flag

	s.stats.creationDuration = time.Since(began)
	return s, nil
}

// createRepositorySnapshots creates a snapshot of the partition containing all repositories at the given relative paths
// and their alternates. The snapshotRoot must already be a btrfs subvolume.
func createRepositorySnapshots(ctx context.Context, storageRoot, snapshotRoot string, relativePaths []string,
	snapshotFilter Filter, stats *snapshotStatistics,
) error {
	// The snapshotRoot is already a btrfs subvolume created by the caller, so we don't create it here.
	// We just populate it with the filtered repository contents.

	snapshottedRepositories := make(map[string]struct{}, len(relativePaths))
	for _, relativePath := range relativePaths {
		if _, ok := snapshottedRepositories[relativePath]; ok {
			continue
		}

		if err := createParentDirectories(storageRoot, snapshotRoot, relativePath, stats); err != nil {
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

		if err := createRepositorySnapshot(ctx, storageRoot, snapshotRoot, relativePath, snapshotFilter, stats); err != nil {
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

			if err := createParentDirectories(storageRoot, snapshotRoot, alternateRelativePath, stats); err != nil {
				return fmt.Errorf("create parent directories: %w", err)
			}

			// Include the alternate repository in the snapshot as well.
			if err := createRepositorySnapshot(ctx,
				storageRoot,
				snapshotRoot,
				alternateRelativePath,
				snapshotFilter,
				stats,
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

// createRepositorySnapshot snapshots a repository's current state by creating a filtered view
// with hard links. This filtered view will later be used to create a btrfs snapshot.
func createRepositorySnapshot(ctx context.Context, storageRoot, snapshotRoot, relativePath string,
	snapshotFilter Filter, stats *snapshotStatistics,
) error {
	if err := createFilteredDirectory(ctx, 
		filepath.Join(storageRoot, relativePath),
		filepath.Join(snapshotRoot, relativePath),
		"", // Start with empty relative path for the repository root
		snapshotFilter, 
		stats); err != nil {
		return fmt.Errorf("create filtered directory: %w", err)
	}
	return nil
}

// createFilteredDirectory recursively creates a filtered view of a directory by creating the directory
// structure and hard linking files that match the filter. This creates a temporary filtered view
// that will be used as the source for a btrfs snapshot.
func createFilteredDirectory(ctx context.Context, originalDirectory, filteredDirectory, relativePathInRepo string, matcher Filter, stats *snapshotStatistics) error {
	// Check if the original directory exists
	entries, err := os.ReadDir(originalDirectory)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			// The directory being snapshotted does not exist. This is fine as the transaction
			// may be about to create it.
			return nil
		}
		return fmt.Errorf("read directory: %w", err)
	}

	// Create the filtered directory
	if err := os.Mkdir(filteredDirectory, mode.Directory); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("mkdir filtered directory: %w", err)
		}
	} else {
		stats.directoryCount++
	}

	// Process each entry in the directory
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}

		entryName := entry.Name()
		originalPath := filepath.Join(originalDirectory, entryName)
		filteredPath := filepath.Join(filteredDirectory, entryName)
		entryRelativePath := filepath.Join(relativePathInRepo, entryName)

		// Check if this entry matches the filter
		if !matcher.Matches(entryRelativePath) {
			continue
		}

		if entry.IsDir() {
			// Recursively create filtered subdirectory
			if err := createFilteredDirectory(ctx, originalPath, filteredPath, entryRelativePath, matcher, stats); err != nil {
				return fmt.Errorf("create filtered subdirectory: %w", err)
			}
		} else if entry.Type().IsRegular() {
			// Hard link the file
			if err := os.Link(originalPath, filteredPath); err != nil {
				return fmt.Errorf("link file %s: %w", entryRelativePath, err)
			}
			stats.fileCount++
		} else if entry.Type()&fs.ModeSymlink != 0 {
			// Handle symlinks by reading and recreating them
			target, err := os.Readlink(originalPath)
			if err != nil {
				return fmt.Errorf("readlink %s: %w", entryRelativePath, err)
			}
			if err := os.Symlink(target, filteredPath); err != nil {
				return fmt.Errorf("symlink %s: %w", entryRelativePath, err)
			}
			stats.fileCount++
		}
		// Skip other file types (devices, pipes, etc.)
	}

	return nil
}

// createBtrfsSubvolume creates a new btrfs subvolume at the specified path.
func createBtrfsSubvolume(ctx context.Context, path string) error {
	cmd := exec.CommandContext(ctx, "btrfs", "subvolume", "create", path)
	
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("btrfs subvolume create failed: %w, output: %s", err, string(output))
	}
	
	return nil
}

// createBtrfsSnapshot creates a btrfs subvolume snapshot from source to destination.
// The source should be a filtered directory containing only the files we want in the snapshot.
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