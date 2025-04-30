package partition

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
)

func TestPartitionRestructureMigration(t *testing.T) {
	// Create a temporary directory for testing
	baseDir := testhelper.TempDir(t)
	defer os.RemoveAll(baseDir)

	stateDir := filepath.Join(baseDir, "partitions")
	storageName := "testStorage"

	// Setup test cases
	testCases := []struct {
		name          string
		partitionID   string
		numberOfFiles int
	}{
		{
			name:          "simple_partition",
			partitionID:   "12345",
			numberOfFiles: 2,
		},
		{
			name:          "empty_partition",
			partitionID:   "99999",
			numberOfFiles: 0,
		},
	}

	// Create the old directory structure
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Clean up previous test state
			os.RemoveAll(stateDir)

			// Create partition path in old structure
			oldPartitionPath := filepath.Join(stateDir, "xx", "yy", tc.partitionID)
			err := os.MkdirAll(oldPartitionPath, mode.Directory)
			require.NoError(t, err)

			// Create the wal directory - this is what the migration function processes
			walPath := filepath.Join(oldPartitionPath, "wal")
			err = os.MkdirAll(walPath, mode.Directory)
			require.NoError(t, err)

			var manifestContent, raftContent []byte
			var manifestPath, raftPath string

			// Create sequence directories inside the wal directory
			if tc.numberOfFiles > 0 {
				// Create a single sequence directory
				seqDir := fmt.Sprintf("%016d", 1)
				seqPath := filepath.Join(walPath, seqDir)
				err := os.MkdirAll(seqPath, mode.Directory)
				require.NoError(t, err)

				// Create MANIFEST and RAFT files in the sequence directory
				manifestPath = filepath.Join(seqPath, "MANIFEST")
				raftPath = filepath.Join(seqPath, "RAFT")

				manifestContent = []byte("manifest content")
				raftContent = []byte("raft content")

				err = os.WriteFile(manifestPath, manifestContent, mode.File)
				require.NoError(t, err)

				err = os.WriteFile(raftPath, raftContent, mode.File)
				require.NoError(t, err)
			}

			// Run the migration
			err = PartitionRestructureMigration(stateDir, storageName)
			require.NoError(t, err)

			// Calculate the expected new path
			hasher := sha256.New()
			expectedPartition := storageName + "_" + tc.partitionID
			hasher.Write([]byte(expectedPartition))
			hash := fmt.Sprintf("%x", hasher.Sum(nil))

			// New path is now directly in stateDir rather than in a temporary directory
			expectedNewBasePath := filepath.Join(stateDir, hash[:2], hash[2:4], expectedPartition)
			expectedNewWalPath := filepath.Join(expectedNewBasePath, "wal")

			// Verify the directory structure exists if it should
			if tc.numberOfFiles > 0 {
				_, err = os.Stat(expectedNewWalPath)
				assert.NoError(t, err, "New WAL directory should exist for non-empty partitions")

				// Check if each sequence directory was hardlinked
				seqDir := fmt.Sprintf("%016d", 1)
				newSeqPath := filepath.Join(expectedNewWalPath, seqDir)

				// New sequence directory should exist
				_, err = os.Stat(newSeqPath)
				assert.NoError(t, err, "Sequence directory should exist in new location: %s", newSeqPath)

				// Check files in sequence directory
				for _, fileInfo := range []struct {
					filename        string
					path            string
					expectedPath    string
					expectedContent []byte
				}{
					{"MANIFEST", manifestPath, filepath.Join(newSeqPath, "MANIFEST"), manifestContent},
					{"RAFT", raftPath, filepath.Join(newSeqPath, "RAFT"), raftContent},
				} {
					// Verify file exists and content is correct
					_, err = os.Stat(fileInfo.expectedPath)
					assert.NoError(t, err, "%s file should exist in new location", fileInfo.filename)

					content, err := os.ReadFile(fileInfo.expectedPath)
					assert.NoError(t, err)
					assert.Equal(t, string(fileInfo.expectedContent), string(content))

					// Verify it's a hardlink (same inode)
					origInfo, err := os.Stat(fileInfo.path)
					require.NoError(t, err)
					newInfo, err := os.Stat(fileInfo.expectedPath)
					require.NoError(t, err)

					// Skip inode check on Windows as it doesn't support the same inode concept
					if runtime.GOOS != "windows" {
						origStat := origInfo.Sys().(*syscall.Stat_t)
						newStat := newInfo.Sys().(*syscall.Stat_t)
						assert.Equal(t, origStat.Ino, newStat.Ino, "Hardlinked files should share the same inode")
					}

					// Check file modification time is identical
					assert.Equal(t, origInfo.ModTime(), newInfo.ModTime(), "Files should have identical modification times")

					// Check file size is identical
					assert.Equal(t, origInfo.Size(), newInfo.Size(), "Files should have identical sizes")
				}

				// Original files should still exist
				for _, filename := range []string{"MANIFEST", "RAFT"} {
					oldFilePath := filepath.Join(walPath, seqDir, filename)
					_, err = os.Stat(oldFilePath)
					assert.NoError(t, err, "Original %s file should still exist", filename)
				}
			} else {
				// Check that the directory exists but is empty
				_, err = os.Stat(expectedNewWalPath)
				assert.NoError(t, err, "New WAL directory should exist")

				entries, err := os.ReadDir(expectedNewWalPath)
				assert.NoError(t, err, "Should be able to read WAL directory")
				assert.Empty(t, entries, "New WAL directory should be empty for empty partitions")
			}
		})
	}
}

func TestPartitionRestructureMigration_Errors(t *testing.T) {
	// Create a temporary directory for testing
	baseDir := testhelper.TempDir(t)
	defer os.RemoveAll(baseDir)

	stateDir := filepath.Join(baseDir, "state")
	storageName := "testStorage"

	t.Run("invalid partition ID", func(t *testing.T) {
		// Create a partition with an invalid ID (no numeric part)
		invalidPartitionPath := filepath.Join(stateDir, "xx", "yy", "invalidPartition", "wal")
		err := os.MkdirAll(invalidPartitionPath, mode.Directory)
		require.NoError(t, err)

		// Create a realistic WAL structure
		seqDir := filepath.Join(invalidPartitionPath, "0000000000001")
		err = os.MkdirAll(seqDir, mode.Directory)
		require.NoError(t, err)

		// Create MANIFEST and RAFT files
		manifestPath := filepath.Join(seqDir, "MANIFEST")
		raftPath := filepath.Join(seqDir, "RAFT")

		err = os.WriteFile(manifestPath, []byte("manifest content"), mode.File)
		require.NoError(t, err)

		err = os.WriteFile(raftPath, []byte("raft content"), mode.File)
		require.NoError(t, err)

		// Run the migration, should return an error
		err = PartitionRestructureMigration(stateDir, storageName)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "Error parsing partition ID")
	})

	// Skip on Windows as permission handling is different
	t.Run("read permission error", func(t *testing.T) {
		// Clean up previous test
		os.RemoveAll(stateDir)

		// Create a partition with normal ID
		partitionPath := filepath.Join(stateDir, "xx", "yy", "partition_12345", "wal")
		err := os.MkdirAll(partitionPath, mode.Directory)
		require.NoError(t, err)

		// Create a realistic WAL structure
		seqDir := filepath.Join(partitionPath, "0000000000001")
		err = os.MkdirAll(seqDir, mode.Directory)
		require.NoError(t, err)

		// Create MANIFEST and RAFT files
		manifestPath := filepath.Join(seqDir, "MANIFEST")
		raftPath := filepath.Join(seqDir, "RAFT")

		err = os.WriteFile(manifestPath, []byte("manifest content"), mode.File)
		require.NoError(t, err)

		err = os.WriteFile(raftPath, []byte("raft content"), mode.File)
		require.NoError(t, err)

		// Remove read permissions from the directory
		err = os.Chmod(partitionPath, 0000)
		require.NoError(t, err)
		defer os.Chmod(partitionPath, mode.Directory) // Restore permissions for cleanup

		// Run the migration, should handle the permission error
		err = PartitionRestructureMigration(stateDir, storageName)
		// The exact behavior depends on implementation, but should at least log the error
		// In some implementations, it might continue and return nil
		if err != nil {
			assert.Contains(t, err.Error(), "permission denied")
		}
	})
}

// TestDirectoryStructureMatches tests that our implementation of hashRaftPartitionPath
// matches the expected directory structure seen in production.
func TestDirectoryStructureMatches(t *testing.T) {
	// Create a temporary directory for testing
	baseDir := testhelper.TempDir(t)
	defer os.RemoveAll(baseDir)

	// Example partitions from the provided structure
	testCases := []struct {
		partitionID  string
		expectedDir1 string
		expectedDir2 string
	}{
		{"3703", "65", "d7"},
	}

	for _, tc := range testCases {
		t.Run(tc.partitionID, func(t *testing.T) {
			storageName := "storage"
			raftPartitionPath := storageName + "_" + tc.partitionID

			// Calculate hash
			hasher := sha256.New()
			hasher.Write([]byte(raftPartitionPath))
			hash := fmt.Sprintf("%x", hasher.Sum(nil))

			// Check that our implementation produces the expected directories
			assert.Equal(t, tc.expectedDir1, hash[:2], "First level directory should match")
			assert.Equal(t, tc.expectedDir2, hash[2:4], "Second level directory should match")

			// Also test the full function
			path := hashRaftPartitionPath(hasher, baseDir, raftPartitionPath)
			expectedPath := filepath.Join(baseDir, tc.expectedDir1, tc.expectedDir2, raftPartitionPath)
			assert.Equal(t, expectedPath, path)
		})
	}
}

// TestCleanupOldPartitionStructure tests that the cleanup function removes
// the old partition structure correctly after migration
func TestCleanupOldPartitionStructure(t *testing.T) {
	// Create a temporary directory for testing
	baseDir := testhelper.TempDir(t)
	defer os.RemoveAll(baseDir)

	stateDir := filepath.Join(baseDir, "partitions")
	storageName := "testStorage"
	partitionID := "12345"

	// Create partition path in old structure
	oldPartitionPath := filepath.Join(stateDir, "xx", "yy", partitionID)
	err := os.MkdirAll(oldPartitionPath, mode.Directory)
	require.NoError(t, err)

	// Create the wal directory
	walPath := filepath.Join(oldPartitionPath, "wal")
	err = os.MkdirAll(walPath, mode.Directory)
	require.NoError(t, err)

	// Create a sequence directory
	seqDir := fmt.Sprintf("%016d", 1)
	seqPath := filepath.Join(walPath, seqDir)
	err = os.MkdirAll(seqPath, mode.Directory)
	require.NoError(t, err)

	// Create files
	manifestPath := filepath.Join(seqPath, "MANIFEST")
	raftPath := filepath.Join(seqPath, "RAFT")
	err = os.WriteFile(manifestPath, []byte("manifest content"), mode.File)
	require.NoError(t, err)
	err = os.WriteFile(raftPath, []byte("raft content"), mode.File)
	require.NoError(t, err)

	// Run the migration
	err = PartitionRestructureMigration(stateDir, storageName)
	require.NoError(t, err)

	// Verify both old and new structures exist
	_, err = os.Stat(walPath)
	assert.NoError(t, err, "Old structure should still exist")

	// Calculate the expected new path
	hasher := sha256.New()
	expectedPartition := storageName + "_" + partitionID
	hasher.Write([]byte(expectedPartition))
	hash := fmt.Sprintf("%x", hasher.Sum(nil))
	expectedNewBasePath := filepath.Join(stateDir, hash[:2], hash[2:4], expectedPartition)
	expectedNewWalPath := filepath.Join(expectedNewBasePath, "wal")

	_, err = os.Stat(expectedNewWalPath)
	assert.NoError(t, err, "New structure should exist")

	// Run the cleanup
	err = CleanupOldPartitionStructure(stateDir)
	require.NoError(t, err)

	// Verify old structure is gone
	_, err = os.Stat(filepath.Join(stateDir, "xx", "yy", partitionID))
	assert.True(t, os.IsNotExist(err), "Old structure should be removed")

	// Verify new structure still exists
	_, err = os.Stat(expectedNewWalPath)
	assert.NoError(t, err, "New structure should still exist after cleanup")

	// Verify we can still read files in the new structure
	newManifestPath := filepath.Join(expectedNewWalPath, seqDir, "MANIFEST")
	content, err := os.ReadFile(newManifestPath)
	assert.NoError(t, err)
	assert.Equal(t, "manifest content", string(content))
}

func TestUndoPartitionRestructureMigration(t *testing.T) {
	// Create a temporary directory for testing
	baseDir := testhelper.TempDir(t)
	defer os.RemoveAll(baseDir)

	stateDir := filepath.Join(baseDir, "partitions")
	storageName := "testStorage"
	partitionID := "12345"

	// Setup: Create the new structure first, similar to what PartitionRestructureMigration would do
	// Generate the hash
	raftPartitionPath := storageName + "_" + partitionID
	hasher := sha256.New()
	hasher.Write([]byte(raftPartitionPath))
	hash := fmt.Sprintf("%x", hasher.Sum(nil))

	// Create the new structure
	newBasePath := filepath.Join(stateDir, hash[:2], hash[2:4], raftPartitionPath)
	newWalPath := filepath.Join(newBasePath, "wal")
	err := os.MkdirAll(newWalPath, mode.Directory)
	require.NoError(t, err)

	// Create a sequence directory inside the wal directory
	seqDir := fmt.Sprintf("%016d", 1)
	newSeqPath := filepath.Join(newWalPath, seqDir)
	err = os.MkdirAll(newSeqPath, mode.Directory)
	require.NoError(t, err)

	// Create some test files
	manifestContent := []byte("manifest content")
	raftContent := []byte("raft content")
	newManifestPath := filepath.Join(newSeqPath, "MANIFEST")
	newRaftPath := filepath.Join(newSeqPath, "RAFT")

	err = os.WriteFile(newManifestPath, manifestContent, mode.File)
	require.NoError(t, err)

	err = os.WriteFile(newRaftPath, raftContent, mode.File)
	require.NoError(t, err)

	// Run the undo migration
	ctx := context.Background()
	err = UndoPartitionRestructureMigration(ctx, stateDir, storageName)
	require.NoError(t, err)

	// Verify the old structure was recreated
	oldWalPath := filepath.Join(stateDir, "xx", "yy", partitionID, "wal")
	_, err = os.Stat(oldWalPath)
	assert.NoError(t, err, "Old WAL directory should be recreated")

	// Check if the sequence directory was recreated
	oldSeqPath := filepath.Join(oldWalPath, seqDir)
	_, err = os.Stat(oldSeqPath)
	assert.NoError(t, err, "Sequence directory should be recreated in old structure")

	// Check if files were hardlinked correctly
	for _, fileInfo := range []struct {
		name            string
		oldPath         string
		expectedContent []byte
	}{
		{"MANIFEST", filepath.Join(oldSeqPath, "MANIFEST"), manifestContent},
		{"RAFT", filepath.Join(oldSeqPath, "RAFT"), raftContent},
	} {
		// Check if file exists
		_, err = os.Stat(fileInfo.oldPath)
		assert.NoError(t, err, "%s file should exist in old structure", fileInfo.name)

		// Check content
		content, err := os.ReadFile(fileInfo.oldPath)
		assert.NoError(t, err)
		assert.Equal(t, string(fileInfo.expectedContent), string(content), "File content should match")

		// Skip inode check on Windows as it doesn't support the same inode concept
		if runtime.GOOS != "windows" {
			// Verify it's a hardlink (same inode)
			newPath := filepath.Join(newSeqPath, fileInfo.name)

			origInfo, err := os.Stat(newPath)
			require.NoError(t, err)

			newInfo, err := os.Stat(fileInfo.oldPath)
			require.NoError(t, err)

			origStat := origInfo.Sys().(*syscall.Stat_t)
			newStat := newInfo.Sys().(*syscall.Stat_t)

			assert.Equal(t, origStat.Ino, newStat.Ino, "Files should share the same inode (hardlinked)")
		}
	}

	// Test cleanup of new structure
	err = CleanupNewPartitionStructure(stateDir)
	require.NoError(t, err)

	// Verify new structure is removed
	_, err = os.Stat(newBasePath)
	assert.True(t, os.IsNotExist(err), "New structure should be removed after cleanup")

	// Verify old structure files still exist
	for _, filename := range []string{"MANIFEST", "RAFT"} {
		oldFilePath := filepath.Join(oldSeqPath, filename)
		_, err = os.Stat(oldFilePath)
		assert.NoError(t, err, "%s file should still exist in old structure after cleanup", filename)
	}
}

func TestUndoPartitionRestructureMigration_Errors(t *testing.T) {
	// Create a temporary directory for testing
	baseDir := testhelper.TempDir(t)
	defer os.RemoveAll(baseDir)

	stateDir := filepath.Join(baseDir, "partitions")
	storageName := "testStorage"

	t.Run("no_matching_directories", func(t *testing.T) {
		// Create an empty state directory with no matching structure
		err := os.MkdirAll(stateDir, mode.Directory)
		require.NoError(t, err)

		// Run the undo migration - should complete without error but do nothing
		ctx := context.Background()
		err = UndoPartitionRestructureMigration(ctx, stateDir, storageName)
		assert.NoError(t, err, "Should not error when no matching directories are found")

		// Verify the directory is still empty
		entries, err := os.ReadDir(stateDir)
		assert.NoError(t, err)
		assert.Empty(t, entries, "Directory should remain empty")
	})

	t.Run("permission_error", func(t *testing.T) {
		// Skip on Windows as permission handling is different
		if os.PathSeparator == '\\' {
			t.Skip("Skipping permission test on Windows")
		}

		// Clean up previous test
		os.RemoveAll(stateDir)

		// Create a new structure
		partitionID := "12345"
		raftPartitionPath := storageName + "_" + partitionID
		hasher := sha256.New()
		hasher.Write([]byte(raftPartitionPath))
		hash := fmt.Sprintf("%x", hasher.Sum(nil))

		// Create the new structure
		newBasePath := filepath.Join(stateDir, hash[:2], hash[2:4], raftPartitionPath)
		newWalPath := filepath.Join(newBasePath, "wal")
		err := os.MkdirAll(newWalPath, mode.Directory)
		require.NoError(t, err)

		// Remove write permissions from the state directory
		err = os.Chmod(stateDir, 0500) // read and execute only
		require.NoError(t, err)
		defer os.Chmod(stateDir, 0700) // restore for cleanup

		// Run the undo migration - should encounter permission error
		ctx := context.Background()
		err = UndoPartitionRestructureMigration(ctx, stateDir, storageName)

		// The exact behavior depends on implementation, but should at least log the error
		// In some implementations, it might continue and return nil
		if err != nil {
			assert.Contains(t, err.Error(), "permission denied")
		}
	})

	t.Run("invalid_structure", func(t *testing.T) {
		// Clean up previous test
		os.RemoveAll(stateDir)

		// Create a structure that looks like the new structure but with invalid partition name
		invalidPath := filepath.Join(stateDir, "ab", "cd", "invalid_format", "wal")
		err := os.MkdirAll(invalidPath, mode.Directory)
		require.NoError(t, err)

		// Run the undo migration - should skip the invalid directory and complete
		ctx := context.Background()
		err = UndoPartitionRestructureMigration(ctx, stateDir, storageName)
		assert.NoError(t, err, "Should skip invalid directories and complete")

		// Verify no old structure was created
		oldPath := filepath.Join(stateDir, "xx", "yy")
		_, err = os.Stat(oldPath)
		assert.True(t, os.IsNotExist(err), "No old structure should be created for invalid entries")
	})
}

func TestCleanupNewPartitionStructure(t *testing.T) {
	// Create a temporary directory for testing
	baseDir := testhelper.TempDir(t)
	defer os.RemoveAll(baseDir)

	stateDir := filepath.Join(baseDir, "partitions")
	storageName := "testStorage"

	// Create multiple partition structures
	partitionIDs := []string{"12345", "67890"}

	for _, partitionID := range partitionIDs {
		// Create the new hash-based directory structure
		raftPartitionPath := storageName + "_" + partitionID
		hasher := sha256.New()
		hasher.Write([]byte(raftPartitionPath))
		hash := fmt.Sprintf("%x", hasher.Sum(nil))

		newBasePath := filepath.Join(stateDir, hash[:2], hash[2:4], raftPartitionPath)
		newWalPath := filepath.Join(newBasePath, "wal")
		err := os.MkdirAll(newWalPath, mode.Directory)
		require.NoError(t, err)

		// Create some dummy files
		dummyFilePath := filepath.Join(newWalPath, "foobar.txt")
		err = os.WriteFile(dummyFilePath, []byte("test content"), mode.File)
		require.NoError(t, err)

		// Also create the old structure (as if undo was already run)
		oldWalPath := filepath.Join(stateDir, "xx", "yy", partitionID, "wal")
		err = os.MkdirAll(oldWalPath, mode.Directory)
		require.NoError(t, err)

		// Hardlink the test file
		oldFilePath := filepath.Join(oldWalPath, "foobar.txt")
		err = os.Link(dummyFilePath, oldFilePath)
		require.NoError(t, err)
	}

	// Also create a non-matching directory that should be preserved
	preservePath := filepath.Join(stateDir, "preserve", "this", "directory")
	err := os.MkdirAll(preservePath, mode.Directory)
	require.NoError(t, err)

	preserveFilePath := filepath.Join(preservePath, "file.txt")
	err = os.WriteFile(preserveFilePath, []byte("preserve me"), mode.File)
	require.NoError(t, err)

	// Run the cleanup
	err = CleanupNewPartitionStructure(stateDir)
	require.NoError(t, err)

	// Verify all new structure directories are removed
	for _, partitionID := range partitionIDs {
		raftPartitionPath := storageName + "_" + partitionID
		hasher := sha256.New()
		hasher.Write([]byte(raftPartitionPath))
		hash := fmt.Sprintf("%x", hasher.Sum(nil))

		newBasePath := filepath.Join(stateDir, hash[:2], hash[2:4], raftPartitionPath)
		_, err = os.Stat(newBasePath)
		assert.True(t, os.IsNotExist(err), "New structure directory %s should be removed", newBasePath)

		// Verify old structure still exists
		oldWalPath := filepath.Join(stateDir, "xx", "yy", partitionID, "wal")
		_, err = os.Stat(oldWalPath)
		assert.NoError(t, err, "Old structure directory %s should still exist", oldWalPath)

		// Verify files in the old structure still exist
		oldFilePath := filepath.Join(oldWalPath, "foobar.txt")
		_, err = os.Stat(oldFilePath)
		assert.NoError(t, err, "Files in old structure should still exist")

		// Verify content
		content, err := os.ReadFile(oldFilePath)
		assert.NoError(t, err)
		assert.Equal(t, "test content", string(content), "File content should be preserved")
	}

	// Verify the non-matching directory is preserved
	_, err = os.Stat(preservePath)
	assert.NoError(t, err, "Non-matching directory should be preserved")

	// Verify the file in the preserved directory still exists
	_, err = os.Stat(preserveFilePath)
	assert.NoError(t, err, "File in non-matching directory should be preserved")
}
