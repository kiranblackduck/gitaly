package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
)

// NewDefaultFilter creates a default filter for testing
func NewDefaultFilter() filter.FilterFunc {
	return func(path string) bool {
		// Simple filter that excludes worktrees directory
		return path != "worktrees"
	}
}

func TestDeepCloneDriver_Name(t *testing.T) {
	driver := &DeepCloneDriver{}
	require.Equal(t, "deepclone", driver.Name())
}

func TestDeepCloneDriver_CheckCompatibility(t *testing.T) {
	driver := &DeepCloneDriver{}
	require.NoError(t, driver.CheckCompatibility())
}

func TestDeepCloneDriver_CreateDirectorySnapshot(t *testing.T) {
	ctx := testhelper.Context(t)

	testCases := []struct {
		name          string
		setupFunc     func(t *testing.T, sourceDir string)
		filter        filter.Filter
		expectedStats SnapshotStatistics
		expectedError string
		validateFunc  func(t *testing.T, sourceDir, snapshotDir string)
	}{
		{
			name: "empty directory",
			setupFunc: func(t *testing.T, sourceDir string) {
				// Directory is already created by test setup
			},
			filter:        NewDefaultFilter(),
			expectedStats: SnapshotStatistics{DirectoryCount: 1, FileCount: 0},
			validateFunc: func(t *testing.T, sourceDir, snapshotDir string) {
				// Should have created the root directory
				stat, err := os.Stat(snapshotDir)
				require.NoError(t, err)
				require.True(t, stat.IsDir())
			},
		},
		{
			name: "single file",
			setupFunc: func(t *testing.T, sourceDir string) {
				require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "test.txt"), []byte("content"), 0o644))
			},
			filter:        NewDefaultFilter(),
			expectedStats: SnapshotStatistics{DirectoryCount: 1, FileCount: 1},
			validateFunc: func(t *testing.T, sourceDir, snapshotDir string) {
				// Check file exists and has same content
				content, err := os.ReadFile(filepath.Join(snapshotDir, "test.txt"))
				require.NoError(t, err)
				require.Equal(t, "content", string(content))

				// Check it's a hard link (same inode)
				sourceStat, err := os.Stat(filepath.Join(sourceDir, "test.txt"))
				require.NoError(t, err)
				snapshotStat, err := os.Stat(filepath.Join(snapshotDir, "test.txt"))
				require.NoError(t, err)
				require.Equal(t, sourceStat.Sys(), snapshotStat.Sys())
			},
		},
		{
			name: "nested directories with files",
			setupFunc: func(t *testing.T, sourceDir string) {
				require.NoError(t, os.MkdirAll(filepath.Join(sourceDir, "dir1", "subdir"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "dir1", "file1.txt"), []byte("file1"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "dir1", "subdir", "file2.txt"), []byte("file2"), 0o644))
			},
			filter:        NewDefaultFilter(),
			expectedStats: SnapshotStatistics{DirectoryCount: 3, FileCount: 2}, // root + dir1 + subdir
			validateFunc: func(t *testing.T, sourceDir, snapshotDir string) {
				// Check directory structure
				stat, err := os.Stat(filepath.Join(snapshotDir, "dir1"))
				require.NoError(t, err)
				require.True(t, stat.IsDir())

				stat, err = os.Stat(filepath.Join(snapshotDir, "dir1", "subdir"))
				require.NoError(t, err)
				require.True(t, stat.IsDir())

				// Check files
				content, err := os.ReadFile(filepath.Join(snapshotDir, "dir1", "file1.txt"))
				require.NoError(t, err)
				require.Equal(t, "file1", string(content))

				content, err = os.ReadFile(filepath.Join(snapshotDir, "dir1", "subdir", "file2.txt"))
				require.NoError(t, err)
				require.Equal(t, "file2", string(content))
			},
		},
		{
			name: "filtered files",
			setupFunc: func(t *testing.T, sourceDir string) {
				require.NoError(t, os.MkdirAll(filepath.Join(sourceDir, "worktrees"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "file1.txt"), []byte("file1"), 0o644))
				require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "worktrees", "file2.txt"), []byte("file2"), 0o644))
			},
			filter:        NewDefaultFilter(),                                  // This should filter out worktrees
			expectedStats: SnapshotStatistics{DirectoryCount: 1, FileCount: 1}, // root + file1.txt only
			validateFunc: func(t *testing.T, sourceDir, snapshotDir string) {
				// file1.txt should exist
				content, err := os.ReadFile(filepath.Join(snapshotDir, "file1.txt"))
				require.NoError(t, err)
				require.Equal(t, "file1", string(content))

				// worktrees directory should not exist
				_, err = os.Stat(filepath.Join(snapshotDir, "worktrees"))
				require.True(t, os.IsNotExist(err))
			},
		},
		{
			name: "source directory does not exist",
			setupFunc: func(t *testing.T, sourceDir string) {
				// Remove the source directory
				require.NoError(t, os.RemoveAll(sourceDir))
			},
			filter:        NewDefaultFilter(),
			expectedStats: SnapshotStatistics{DirectoryCount: 0, FileCount: 0},
			validateFunc: func(t *testing.T, sourceDir, snapshotDir string) {
				// When source doesn't exist, no files should be created but directory exists due to test setup
				entries, err := os.ReadDir(snapshotDir)
				require.NoError(t, err)
				require.Empty(t, entries, "snapshot directory should be empty when source doesn't exist")
			},
		},
		{
			name: "file permissions preserved",
			setupFunc: func(t *testing.T, sourceDir string) {
				require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "executable"), []byte("#!/bin/bash"), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "readonly"), []byte("readonly"), 0o444))
			},
			filter:        NewDefaultFilter(),
			expectedStats: SnapshotStatistics{DirectoryCount: 1, FileCount: 2},
			validateFunc: func(t *testing.T, sourceDir, snapshotDir string) {
				// Check that file permissions are preserved through hard links
				sourceStat, err := os.Stat(filepath.Join(sourceDir, "executable"))
				require.NoError(t, err)
				snapshotStat, err := os.Stat(filepath.Join(snapshotDir, "executable"))
				require.NoError(t, err)
				require.Equal(t, sourceStat.Mode(), snapshotStat.Mode())

				sourceStat, err = os.Stat(filepath.Join(sourceDir, "readonly"))
				require.NoError(t, err)
				snapshotStat, err = os.Stat(filepath.Join(snapshotDir, "readonly"))
				require.NoError(t, err)
				require.Equal(t, sourceStat.Mode(), snapshotStat.Mode())
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Setup source directory
			sourceDir := testhelper.TempDir(t)
			tc.setupFunc(t, sourceDir)

			// Setup snapshot directory
			snapshotDir := testhelper.TempDir(t)

			// Create driver and run snapshot
			driver := &DeepCloneDriver{}
			stats := &SnapshotStatistics{}

			err := driver.CreateDirectorySnapshot(ctx, []string{sourceDir}, snapshotDir, tc.filter, stats)

			if tc.expectedError != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectedError)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tc.expectedStats.DirectoryCount, stats.DirectoryCount)
			require.Equal(t, tc.expectedStats.FileCount, stats.FileCount)

			if tc.validateFunc != nil {
				tc.validateFunc(t, sourceDir, snapshotDir)
			}
		})
	}
}

func TestDeepCloneDriver_CreateDirectorySnapshot_SpecialFiles(t *testing.T) {
	ctx := testhelper.Context(t)
	sourceDir := testhelper.TempDir(t)
	snapshotDir := testhelper.TempDir(t)

	// Create a symlink (should be unsupported)
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "target"), []byte("target"), 0o644))
	require.NoError(t, os.Symlink("target", filepath.Join(sourceDir, "symlink")))

	driver := &DeepCloneDriver{}
	stats := &SnapshotStatistics{}

	err := driver.CreateDirectorySnapshot(ctx, []string{sourceDir}, snapshotDir, NewDefaultFilter(), stats)
	require.Error(t, err)
	require.Contains(t, err.Error(), "unsupported file mode")
}

func TestDeepCloneDriver_CreateDirectorySnapshot_LargeDirectory(t *testing.T) {
	if testing.Short() {
		t.Skip("skipping large directory test in short mode")
	}

	ctx := testhelper.Context(t)
	sourceDir := testhelper.TempDir(t)
	snapshotDir := testhelper.TempDir(t)

	// Create a directory with many files and subdirectories
	const numDirs = 10
	const numFilesPerDir = 50

	for i := 0; i < numDirs; i++ {
		dirPath := filepath.Join(sourceDir, fmt.Sprintf("dir%d", i), "subdir", "level", "deep", "nested", "path", "here", "finally", "target")
		require.NoError(t, os.MkdirAll(dirPath, 0o755))

		for j := 0; j < numFilesPerDir; j++ {
			filePath := filepath.Join(dirPath, fmt.Sprintf("file_%d_%d.txt", i, j))
			content := fmt.Sprintf("content for file %d %d", i, j)
			require.NoError(t, os.WriteFile(filePath, []byte(content), 0o644))
		}
	}

	driver := &DeepCloneDriver{}
	stats := &SnapshotStatistics{}

	err := driver.CreateDirectorySnapshot(ctx, []string{sourceDir}, snapshotDir, NewDefaultFilter(), stats)
	require.NoError(t, err)

	expectedFileCount := numDirs * numFilesPerDir
	require.Equal(t, expectedFileCount, stats.FileCount)
	require.Greater(t, stats.DirectoryCount, numDirs) // Should have created the nested structure
}

// mockFilter implements Filter for testing
type mockFilter struct {
	matchFunc func(path string) bool
}

func (f mockFilter) Matches(path string) bool {
	return f.matchFunc(path)
}

func TestDeepCloneDriver_CreateDirectorySnapshot_CustomFilter(t *testing.T) {
	ctx := testhelper.Context(t)
	sourceDir := testhelper.TempDir(t)
	snapshotDir := testhelper.TempDir(t)

	// Setup files
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "keep.txt"), []byte("keep"), 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "skip.log"), []byte("skip"), 0o644))
	require.NoError(t, os.MkdirAll(filepath.Join(sourceDir, "keepdir"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "keepdir", "file.txt"), []byte("keep"), 0o644))

	// Custom filter that skips .log files
	filter := mockFilter{
		matchFunc: func(path string) bool {
			return filepath.Ext(path) != ".log"
		},
	}

	driver := &DeepCloneDriver{}
	stats := &SnapshotStatistics{}

	err := driver.CreateDirectorySnapshot(ctx, []string{sourceDir}, snapshotDir, filter, stats)
	require.NoError(t, err)

	// Should have keep.txt and the directory structure, but not skip.log
	require.Equal(t, 2, stats.FileCount)      // keep.txt + keepdir/file.txt
	require.Equal(t, 2, stats.DirectoryCount) // root + keepdir

	// Verify files
	_, err = os.Stat(filepath.Join(snapshotDir, "keep.txt"))
	require.NoError(t, err)

	_, err = os.Stat(filepath.Join(snapshotDir, "skip.log"))
	require.True(t, os.IsNotExist(err))

	_, err = os.Stat(filepath.Join(snapshotDir, "keepdir", "file.txt"))
	require.NoError(t, err)
}

func TestDeepCloneDriver_Close(t *testing.T) {
	ctx := testhelper.Context(t)
	sourceDir := testhelper.TempDir(t)
	snapshotRoot := testhelper.TempDir(t)
	snapshotDir := filepath.Join(snapshotRoot, "snapshot")

	// Setup source
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "test.txt"), []byte("content"), 0o644))

	driver := &DeepCloneDriver{}
	stats := &SnapshotStatistics{}

	err := driver.CreateDirectorySnapshot(ctx, []string{sourceDir}, snapshotDir, NewDefaultFilter(), stats)
	require.NoError(t, err)

	// Verify snapshot exists
	_, err = os.Stat(snapshotDir)
	require.NoError(t, err)

	// Close should clean up the snapshot
	err = driver.Close([]string{snapshotDir})
	require.NoError(t, err)

	// Snapshot directory should be removed
	_, err = os.Stat(snapshotDir)
	require.True(t, os.IsNotExist(err))
}

func TestDeepCloneDriver_CloseWritableSnapshot(t *testing.T) {
	ctx := testhelper.Context(t)
	sourceDir := testhelper.TempDir(t)
	snapshotRoot := testhelper.TempDir(t)
	snapshotDir := filepath.Join(snapshotRoot, "snapshot")

	// Setup source
	require.NoError(t, os.WriteFile(filepath.Join(sourceDir, "test.txt"), []byte("content"), 0o644))

	driver := &DeepCloneDriver{}
	stats := &SnapshotStatistics{}

	// Create snapshot in writable mode
	err := driver.CreateDirectorySnapshot(ctx, []string{sourceDir}, snapshotDir, NewDefaultFilter(), stats)
	require.NoError(t, err)

	// Verify snapshot exists and is writable
	info, err := os.Stat(snapshotDir)
	require.NoError(t, err)
	require.NotEqual(t, "dr-x------", info.Mode().String()) // Should not be read-only

	// Close should still clean up the snapshot
	err = driver.Close([]string{snapshotDir})
	require.NoError(t, err)

	// Snapshot directory should be removed
	_, err = os.Stat(snapshotDir)
	require.True(t, os.IsNotExist(err))
}
