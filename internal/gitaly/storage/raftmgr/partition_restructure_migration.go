package raftmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
)

// PartitionRestructureMigration restructures partitions from the old directory structure
// to a new structure that will support raft's replica model.
func PartitionRestructureMigration(stateDir, storageName string) error {
	// Create a temporary new directory outside the original structure
	tempDir := stateDir + "_restructured"
	if err := os.MkdirAll(tempDir, mode.Directory); err != nil {
		return err
	}

	return filepath.Walk(stateDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			// Skip paths that no longer exist (already moved)
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}

		// Skip the base path itself
		if path == stateDir {
			return nil
		}

		// We're only interested in leaf directories in the old structure
		relPath, err := filepath.Rel(stateDir, path)
		if err != nil {
			return err
		}

		pathParts := strings.Split(relPath, string(os.PathSeparator))
		// leaf dir should be in format </xx/yy/partitionID/wal>
		if len(pathParts) != 4 || !info.IsDir() {
			return nil // Not a leaf directory in the expected structure so skip
		}

		// index 2 from </xx/yy/partitionID/wal>
		originalPartitionID := pathParts[2]

		// Extract the actual numerical partition ID from the recursively prefixed name
		// This regex will match the last occurrence of an underscore followed by digits at the end of the string
		re := regexp.MustCompile(`(\d+)$`)
		matches := re.FindStringSubmatch(originalPartitionID)

		var partitionID string
		if len(matches) > 1 {
			// We found the numeric part at the end
			partitionID = matches[1]
		} else {
			return fmt.Errorf("Error parsing partition ID in: %s", originalPartitionID)
		}

		// Create a clean raft partition path with just one storage name prefix
		raftPartitionPath := storageName + "_" + partitionID

		// Generate the hash
		hasher := sha256.New()
		hasher.Write([]byte(raftPartitionPath))

		// Create the new path with the hash-based structure
		newPath := filepath.Join(
			hashRaftPartitionPath(hasher, tempDir, raftPartitionPath),
			"wal",
		)
		// Create new directory structure
		if err := os.MkdirAll(newPath, mode.Directory); err != nil {
			return fmt.Errorf("failed to create new directory %s: %w", newPath, err)
		}

		// Move contents from old directory to new directory
		entries, err := os.ReadDir(path)
		if err != nil {
			return fmt.Errorf("failed to read directory %s: %w", path, err)
		}

		// Skip if the directory is empty
		if len(entries) == 0 {
			return nil
		}

		for _, entry := range entries {
			oldItemPath := filepath.Join(path, entry.Name())
			newItemPath := filepath.Join(newPath, entry.Name())

			if err := os.Rename(oldItemPath, newItemPath); err != nil {
				return fmt.Errorf("failed to move %s to %s: %w", oldItemPath, newItemPath, err)
			}
		}

		return nil
	})
}

// UndoPartitionRestructureMigration reverses the partition migration by moving files
// from the new structure back to the old structure
func UndoPartitionRestructureMigration(ctx context.Context, stateDir, storageName string) error {
	// The directory containing the new structure
	restructuredDir := stateDir + "_restructured"

	// First check if the restructured directory exists
	if _, err := os.Stat(restructuredDir); os.IsNotExist(err) {
		return fmt.Errorf("restructured directory %s does not exist", restructuredDir)
	}

	// Walk through the new structure
	err := filepath.Walk(restructuredDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}

		// Skip the base path itself
		if path == restructuredDir {
			return nil
		}

		// Get relative path from the restructured directory
		relPath, err := filepath.Rel(restructuredDir, path)
		if err != nil {
			return err
		}

		pathParts := strings.Split(relPath, string(os.PathSeparator))

		// We're only interested in the "wal" directories in the new structure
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
		// For the reverse migration, we'll use a deterministic way to generate xx/yy
		// Using a hash of the partitionID for consistency
		hasher := sha256.New()
		hasher.Write([]byte(partitionID))
		hash := hex.EncodeToString(hasher.Sum(nil))

		oldPath := filepath.Join(
			stateDir,
			hash[0:2],
			hash[2:4],
			partitionID,
			"wal",
		)

		// Create the directory structure
		if err := os.MkdirAll(oldPath, mode.Directory); err != nil {
			return fmt.Errorf("failed to create old directory structure %s: %w", oldPath, err)
		}

		// Get the contents of the current path (which is the wal directory in the new structure)
		entries, err := os.ReadDir(path)
		if err != nil {
			return fmt.Errorf("failed to read directory %s: %w", path, err)
		}

		// Skip if the directory is empty
		if len(entries) == 0 {
			return nil
		}

		// Move files from new structure to old structure
		for _, entry := range entries {
			newItemPath := filepath.Join(path, entry.Name())
			oldItemPath := filepath.Join(oldPath, entry.Name())

			if err := os.Rename(newItemPath, oldItemPath); err != nil {
				return fmt.Errorf("failed to move %s to %s: %w", newItemPath, oldItemPath, err)
			}
		}

		return nil
	})
	if err != nil {
		return fmt.Errorf("error during reverse migration: %w", err)
	}
	// if err := os.RemoveAll(restructuredDir); err != nil {
	// 	return fmt.Errorf("failed to remove restructured directory: %w", err)
	// }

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
		return nil // Or continue with your logic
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
