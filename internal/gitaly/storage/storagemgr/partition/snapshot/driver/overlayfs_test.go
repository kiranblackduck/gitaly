//go:build linux

package driver

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
)

func TestOverlayFSDriver_Name(t *testing.T) {
	driver := &OverlayFSDriver{}
	require.Equal(t, "overlayfs", driver.Name())
}

func TestOverlayFSDriver_CheckCompatibility(t *testing.T) {
	driver := &OverlayFSDriver{}

	if runtime.GOOS != "linux" {
		err := driver.CheckCompatibility()
		require.Error(t, err)
		require.Contains(t, err.Error(), "overlayfs driver requires Linux")
		return
	}

	// On Linux, the compatibility check should work with rootless overlayfs
	require.NoError(t, driver.CheckCompatibility())
}

func TestOverlayFSDriver_CreateDirectorySnapshot(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("overlayfs driver only supported on Linux")
	}

	driver := &OverlayFSDriver{}
	require.NoError(t, driver.CheckCompatibility())

	ctx := testhelper.Context(t)

	// Create a temporary directory structure for testing
	tempDir := testhelper.TempDir(t)
	originalDir := filepath.Join(tempDir, "original")
	snapshotRoot := testhelper.TempDir(t)
	snapshotDir := filepath.Join(snapshotRoot, "snapshot")

	// Create original directory with some test files
	require.NoError(t, os.MkdirAll(originalDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(originalDir, "file1.txt"), []byte("content1"), 0644))
	require.NoError(t, os.Mkdir(filepath.Join(originalDir, "subdir"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(originalDir, "subdir", "file2.txt"), []byte("content2"), 0644))

	// Create snapshot directory
	require.NoError(t, os.MkdirAll(snapshotDir, 0755))

	// Create snapshot with a filter that accepts all files
	stats := &SnapshotStatistics{}
	acceptAllFilter := filter.FilterFunc(func(path string) bool { return true })

	err := driver.CreateDirectorySnapshot(ctx, originalDir, snapshotDir, acceptAllFilter, stats, 0)
	require.NoError(t, err)

	// Verify the snapshot was created
	require.DirExists(t, snapshotDir)
	require.FileExists(t, filepath.Join(snapshotDir, "file1.txt"))
	require.DirExists(t, filepath.Join(snapshotDir, "subdir"))
	require.FileExists(t, filepath.Join(snapshotDir, "subdir", "file2.txt"))

	require.NoError(t, os.WriteFile(filepath.Join(snapshotDir, "file1.txt"), []byte("new content"), 0644),
		"should be able to write to writable snapshot")

	// Write to file should not affect the original directory
	require.Equal(t, "new content", string(testhelper.MustReadFile(t, filepath.Join(snapshotDir, "file1.txt"))))
	require.Equal(t, "content1", string(testhelper.MustReadFile(t, filepath.Join(originalDir, "file1.txt"))))

	// Verify overlay directories were created
	require.DirExists(t, driver.getOverlayUpper(snapshotDir))
	require.DirExists(t, driver.getOverlayWork(snapshotDir))

	// Clean up
	require.NoError(t, driver.Close([]string{snapshotDir}))
	require.NoDirExists(t, driver.getOverlayUpper(snapshotDir))
	require.NoDirExists(t, driver.getOverlayWork(snapshotDir))
}

func TestOverlayFSDriver_Registration(t *testing.T) {
	logger := testhelper.NewLogger(t)
	drivers := GetRegisteredDrivers()
	require.Contains(t, drivers, "overlayfs")

	driver, err := NewDriver("overlayfs", "", logger)
	if runtime.GOOS != "linux" {
		require.Error(t, err)
		require.Contains(t, err.Error(), "overlayfs driver requires Linux")
		return
	}

	// On Linux, check if the driver can be created
	if err != nil {
		// If creation fails, it should be due to missing overlay or namespace support
		require.Contains(t, err.Error(), "compatibility check failed")
		return
	}

	require.NotNil(t, driver)
	require.Equal(t, "overlayfs", driver.Name())
}
