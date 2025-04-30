package raftmgr

import (
	"context"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
)

// stateDir must be in /partitions
// PartitionRestructureMigration restructures partitions from the old directory structure
// to a new structure that will support raft's replica model.
func PartitionRestructureMigration(stateDir, storageName string) error {
	// Use a single Walk function with a more comprehensive path check
	return filepath.Walk(stateDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}

		// Skip the base path itself
		if path == stateDir {
			return nil
		}

		// Get relative path from state directory
		relPath, err := filepath.Rel(stateDir, path)
		if err != nil {
			return err
		}

		pathParts := strings.Split(relPath, string(os.PathSeparator))

		// Check if this path follows the old structure pattern
		// We need at least xx/yy/partitionID/wal to identify a partition
		if len(pathParts) < 4 || pathParts[3] != "wal" {
			return nil
		}

		// Check if the third component is a numeric partition ID
		originalPartitionID := pathParts[2]
		re := regexp.MustCompile(`(\d+)$`)
		matches := re.FindStringSubmatch(originalPartitionID)

		if len(matches) <= 1 {
			return fmt.Errorf("Error parsing partition ID in: %s", originalPartitionID) // Not a valid partition ID
		}

		partitionID := matches[1]
		raftPartitionPath := storageName + "_" + partitionID

		// Generate hash for new path
		hasher := sha256.New()
		hasher.Write([]byte(raftPartitionPath))
		hash := fmt.Sprintf("%x", hasher.Sum(nil))

		// Determine the base of the new path
		newWalDir := filepath.Join(
			stateDir,
			hash[:2],
			hash[2:4],
			raftPartitionPath,
			"wal",
		)

		// For files and directories beyond the /wal level
		if len(pathParts) > 4 {
			// Get the path components after "wal"
			subPath := filepath.Join(pathParts[4:]...)
			newPath := filepath.Join(newWalDir, subPath)

			if info.IsDir() {
				if err := os.MkdirAll(newPath, info.Mode().Perm()); err != nil {
					return fmt.Errorf("failed to create directory %s: %w", newPath, err)
				}
			} else if info.Mode().IsRegular() {
				// Ensure parent directory exists
				if err := os.MkdirAll(filepath.Dir(newPath), mode.Directory); err != nil {
					return fmt.Errorf("failed to create parent directory for %s: %w", newPath, err)
				}

				// Create hardlink
				if err := os.Link(path, newPath); err != nil {
					return fmt.Errorf("failed to hardlink file from %s to %s: %w", path, newPath, err)
				}
			}
		} else if len(pathParts) == 4 {
			// This is the wal directory itself, just create it
			if err := os.MkdirAll(newWalDir, info.Mode().Perm()); err != nil {
				return fmt.Errorf("failed to create directory %s: %w", newWalDir, err)
			}
		}

		return nil
	})
}

// CleanupOldPartitionStructure removes the old partition structure after confirming
// that the migration was successful. This function should only be called after
// verifying that the new structure works correctly.
func CleanupOldPartitionStructure(stateDir string) error {
	// Walk through the old structure and remove directories that match the old pattern
	return filepath.Walk(stateDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}

		// Skip the base path itself
		if path == stateDir {
			return nil
		}

		relPath, err := filepath.Rel(stateDir, path)
		if err != nil {
			return err
		}

		pathParts := strings.Split(relPath, string(os.PathSeparator))

		// Only look at directories that match the old structure pattern
		// The old structure should have exactly 4 levels: /xx/yy/partitionID/wal
		if len(pathParts) == 4 && pathParts[3] == "wal" && info.IsDir() {

			// verify it is an old structure by checking partitionID for numeric match
			originalPartitionID := pathParts[2]

			// Extract the actual numerical partition ID from the recursively prefixed name
			re := regexp.MustCompile(`^\d+$`)
			matches := re.MatchString(originalPartitionID)

			var partitionID string

			if matches {
				// The entire string is numeric
				partitionID = originalPartitionID
			} else {
				return nil
			}
			// Get the parent directory path (/xx/yy/partitionID)
			parentDir := filepath.Join(stateDir, pathParts[0], pathParts[1], partitionID)

			// Remove the whole parent directory and its contents
			if err := os.RemoveAll(parentDir); err != nil {
				return fmt.Errorf("failed to remove old directory structure %s: %w", parentDir, err)
			}

			// Skip processing its contents since we removed the whole directory
			return filepath.SkipDir
		}

		return nil
	})
}

// UndoPartitionRestructureMigration reverses the partition migration by creating hardlinks
// from the new structure back to the old structure. This is the opposite of PartitionRestructureMigration.
func UndoPartitionRestructureMigration(ctx context.Context, stateDir, storageName string) error {
	// Walk through the new hash-based structure in stateDir
	return filepath.Walk(stateDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}

		// Skip the base path itself
		if path == stateDir {
			return nil
		}

		// Get relative path from stateDir
		relPath, err := filepath.Rel(stateDir, path)
		if err != nil {
			return err
		}

		pathParts := strings.Split(relPath, string(os.PathSeparator))

		// Find WAL directories in the new structure format
		// Format should be </hash0:2/hash2:4/storageName_partitionID/wal>
		if len(pathParts) != 4 || pathParts[3] != "wal" || !info.IsDir() {
			return nil
		}

		// Extract the partition ID from the format "storageName_partitionID"
		partitionDirName := pathParts[2]
		if !strings.HasPrefix(partitionDirName, storageName+"_") {
			return nil // Skip if not matching the expected pattern
		}

		partitionID := strings.TrimPrefix(partitionDirName, storageName+"_")

		// Create the old structure path - we want xx/yy/partitionID/wal
		// For simplicity, we'll use "xx" and "yy" as the top directories
		oldBasePath := filepath.Join(stateDir, "xx", "yy", partitionID)
		oldWalPath := filepath.Join(oldBasePath, "wal")

		// Create the old directory structure
		if err := os.MkdirAll(oldWalPath, mode.Directory); err != nil {
			return fmt.Errorf("failed to create old directory structure %s: %w", oldWalPath, err)
		}

		// Use filepath.Walk again to process all subdirectories and files in the WAL directory
		return filepath.Walk(path, func(subPath string, subInfo fs.FileInfo, err error) error {
			if err != nil {
				return err
			}

			// Skip the WAL directory itself as we've already created it
			if subPath == path {
				return nil
			}

			// Get the relative path from the new WAL directory
			relSubPath, err := filepath.Rel(path, subPath)
			if err != nil {
				return fmt.Errorf("failed to get relative path for %s: %w", subPath, err)
			}

			// Create the corresponding path in the old structure
			oldSubPath := filepath.Join(oldWalPath, relSubPath)

			if subInfo.IsDir() {
				// Create directory with same permissions
				if err := os.MkdirAll(oldSubPath, subInfo.Mode().Perm()); err != nil {
					return fmt.Errorf("failed to create directory %s: %w", oldSubPath, err)
				}
			} else if subInfo.Mode().IsRegular() {
				// Create parent directories if needed
				if err := os.MkdirAll(filepath.Dir(oldSubPath), mode.Directory); err != nil {
					return fmt.Errorf("failed to create parent directory for %s: %w", oldSubPath, err)
				}

				// Create hardlink for the file
				if err := os.Link(subPath, oldSubPath); err != nil {
					return fmt.Errorf("failed to create hardlink from %s to %s: %w", subPath, oldSubPath, err)
				}
			}
			return nil
		})
	})
}

// CleanupNewPartitionStructure removes the new partition structure after undoing the migration
func CleanupNewPartitionStructure(stateDir string) error {
	// Walk through the new structure and remove directories that match the pattern
	dirsToRemove := make(map[string]struct{})

	// First, identify all the new structure directories
	err := filepath.Walk(stateDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}

		// Skip the base path itself
		if path == stateDir {
			return nil
		}

		relPath, err := filepath.Rel(stateDir, path)
		if err != nil {
			return err
		}

		pathParts := strings.Split(relPath, string(os.PathSeparator))

		// Look for directories in the new structure format: /hash0:2/hash2:4/storageName_partitionID/wal
		if len(pathParts) == 4 && pathParts[3] == "wal" && info.IsDir() {
			// Check if the directory name matches the expected pattern (storageName_partitionID)
			if strings.Contains(pathParts[2], "_") {
				// Add the parent directory to our removal list
				parentDir := filepath.Join(stateDir, pathParts[0], pathParts[1], pathParts[2])
				dirsToRemove[parentDir] = struct{}{}

				// Skip processing this directory's contents
				return filepath.SkipDir
			}
		}

		return nil
	})

	if err != nil {
		return err
	}

	// Now remove all identified directories
	for dir := range dirsToRemove {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("failed to remove new directory structure %s: %w", dir, err)
		}
	}

	return nil
}

// FinalizePartitionMigration will swap the directories after migration is complete
func FinalizePartitionMigration(stateDir string) error {
	tempDir := stateDir + "_restructured"
	backupDir := stateDir + "_backup"

	if _, err := os.Stat(stateDir); os.IsNotExist(err) {
		// Source directory doesn't exist, handle accordingly
		if err := os.MkdirAll(stateDir, mode.Directory); err != nil {
			return fmt.Errorf("failed to create backup directory: %w", err)
		}
	}

	if _, err := os.Stat(backupDir); err == nil {
		// Backup directory exists, remove it first
		if err := os.RemoveAll(backupDir); err != nil {
			return fmt.Errorf("failed to remove existing backup directory: %w", err)
		}
	}
	// First, rename the original directory to a backup
	if err := os.Rename(stateDir, backupDir); err != nil {
		return fmt.Errorf("failed to backup original directory: %w", err)
	}

	// Then, rename the temp directory to the original name
	if err := os.Rename(tempDir, stateDir); err != nil {
		// Try to recover if this fails
		if renameErr := os.Rename(backupDir, stateDir); renameErr != nil {
			return fmt.Errorf("critical error: failed to restore directory after migration failure: %w (original error: %w)", renameErr, err)
		}
		return fmt.Errorf("failed to move restructured directory: %w", err)
	}

	// Successfully migrated, remove the backup later if needed
	return nil
}
