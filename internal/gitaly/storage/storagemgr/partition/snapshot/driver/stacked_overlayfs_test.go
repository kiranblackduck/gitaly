//go:build linux

package driver

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"golang.org/x/sys/unix"
)

func TestStackedOverlayFSDriver_Name(t *testing.T) {
	driver := &StackedOverlayFSDriver{}
	require.Equal(t, "stacked-overlayfs", driver.Name())
}

func TestStackedOverlayFSDriver_CheckCompatibility(t *testing.T) {
	storageRoot := testhelper.TempDir(t)
	driver := &StackedOverlayFSDriver{
		storageRoot: storageRoot,
		workingDir:  filepath.Join(storageRoot, "stacked-overlayfs"),
	}

	if runtime.GOOS != "linux" {
		err := driver.CheckCompatibility()
		require.Error(t, err)
		require.Contains(t, err.Error(), "overlayfs driver requires Linux")
		return
	}

	// On Linux, the compatibility check should work with rootless overlayfs
	require.NoError(t, driver.CheckCompatibility())
}

// TestStackedOverlayFSDriver_CreateDirectorySnapshot want to verify this:
// 1, create a base dir, with files and dirs
// 2, create a mirror dir, where we can perform actions
// 3, perform operations on dir, each operation should have a lower layer presentation
// 4, stacked base with all the lower layers, and have a snapshot view
// 5, the mirror dir should be the same as the merged view
// Operations to verify
// - Create a new file -> new file in sealed layer
// - Delete file -> a whiteout character device file with the same name in sealed layer
// - Create dir -> new dir in sealed layer
// - Update an exising file -> new file in sealed layer
// - Rename file -> new file in sealed layer, a whiteout file with the old same in sealed layer
// - Rename dir -> new dir, a whiteout file with the old same, all entries in old dir has new ones in new dir
// - Delete dir -> a whiteout character device file with the same name in sealed layer
// - Change file permission -> new file in sealed layer
// - Change dir permission -> new dir in sealed layer
func TestStackedOverlayFSDriver_CreateDirectorySnapshot_StackedLayerCorrectness(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("overlayfs driver only supported on Linux")
	}

	storageRoot := testhelper.TempDir(t)
	logger := testhelper.NewLogger(t)
	driver := &StackedOverlayFSDriver{
		logger:      logger,
		storageRoot: storageRoot,
		workingDir:  filepath.Join(storageRoot, "stacked-overlayfs"),
	}
	require.NoError(t, driver.CheckCompatibility())

	ctx := testhelper.Context(t)

	// Create a temporary directory structure for testing
	repoRelativePath := "my-fake-repo"
	originalDir := filepath.Join(storageRoot, repoRelativePath)

	// Create original directory with some test files
	require.NoError(t, os.MkdirAll(originalDir, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(originalDir, "file1.txt"), []byte("content1"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(originalDir, "file-to-chmod.txt"), []byte("content1"), 0777))
	require.NoError(t, os.Mkdir(filepath.Join(originalDir, "dir-to-chmod"), 0777))
	require.NoError(t, os.Mkdir(filepath.Join(originalDir, "subdir"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(originalDir, "subdir", "file2.txt"), []byte("content2"), 0644))
	require.NoError(t, os.Mkdir(filepath.Join(originalDir, "dir-to-delete"), 0755))
	require.NoError(t, os.Mkdir(filepath.Join(originalDir, "dir-to-rename"), 0755))
	require.NoError(t, os.WriteFile(filepath.Join(originalDir, "dir-to-rename", "file-under-renamed-dir.txt"), []byte("my dir is renamed"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(originalDir, "file-to-delete.txt"), []byte("delete me"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(originalDir, "file-to-rename.txt"), []byte("rename me"), 0644))

	// Create mirror dir which is the hard link of base
	copeyFile := func(t *testing.T, src, dst string) {
		// Open source file
		sourceFile, err := os.Open(src)
		require.NoError(t, err)
		defer sourceFile.Close()

		// Create destination file
		destFile, err := os.Create(dst)
		require.NoError(t, err)
		defer destFile.Close()

		// Copy content
		_, err = io.Copy(destFile, sourceFile)
		require.NoError(t, err)

		// Ensure data is written to disk
		require.NoError(t, destFile.Sync())
	}
	mirrorDir := filepath.Join(storageRoot, "my-fake-repo-mirror")
	require.NoError(t, os.MkdirAll(mirrorDir, 0755))
	require.NoError(t, filepath.Walk(originalDir, func(path string, info os.FileInfo, err error) error {
		relPath, err := filepath.Rel(originalDir, path)
		require.NoError(t, err)
		targetAbsPath := filepath.Join(mirrorDir, relPath)
		if info.IsDir() {
			require.NoError(t, os.MkdirAll(targetAbsPath, 0755))
		} else {
			require.NoError(t, os.MkdirAll(filepath.Dir(targetAbsPath), 0755))
			copeyFile(t, path, targetAbsPath)
		}
		return nil
	}))

	// Perform actions on mirror
	// Sealed layer 1: new file
	sealedLayerDir := filepath.Join(driver.workingDir, repoRelativePath)
	s1 := filepath.Join(sealedLayerDir, "00001", "sealed")
	require.NoError(t, os.MkdirAll(s1, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "new-file1.txt"), []byte("new content1"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(s1, "new-file1.txt"), []byte("new content1"), 0644))

	// Sealed layer 2: delete a file
	s2 := filepath.Join(sealedLayerDir, "00002", "sealed")
	require.NoError(t, os.MkdirAll(s2, 0755))
	require.NoError(t, os.Remove(filepath.Join(mirrorDir, "file-to-delete.txt")))
	// Create whiteout (character device 0,0)
	whMode := unix.S_IFCHR | 0000
	whDev := unix.Mkdev(0, 0)
	require.NoError(t, unix.Mknod(filepath.Join(s2, "file-to-delete.txt"), uint32(whMode), int(whDev)))

	// Sealed layer 3: Create dir
	s3 := filepath.Join(sealedLayerDir, "00003", "sealed")
	require.NoError(t, os.MkdirAll(s3, 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(mirrorDir, "new-dir"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(s3, "new-dir"), 0755))

	// Sealed layer 4: Update an exising file
	s4 := filepath.Join(sealedLayerDir, "00004", "sealed")
	require.NoError(t, os.MkdirAll(s4, 0755))
	require.NoError(t, os.WriteFile(filepath.Join(mirrorDir, "file1.txt"), []byte("content1, I made a change"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(s4, "file1.txt"), []byte("content1, I made a change"), 0644))

	// Sealed layer 5: Rename file
	s5 := filepath.Join(sealedLayerDir, "00005", "sealed")
	require.NoError(t, os.MkdirAll(s5, 0755))
	require.NoError(t, os.Rename(filepath.Join(mirrorDir, "file-to-rename.txt"), filepath.Join(mirrorDir, "rename.txt")))
	// Create whiteout (character device 0,0)
	require.NoError(t, unix.Mknod(filepath.Join(s5, "file-to-rename.txt"), uint32(whMode), int(whDev)))
	require.NoError(t, os.WriteFile(filepath.Join(s5, "rename.txt"), []byte("rename me"), 0644))

	// sealed layer 6: Rename dir
	s6 := filepath.Join(sealedLayerDir, "00006", "sealed")
	require.NoError(t, os.MkdirAll(s6, 0755))
	require.NoError(t, os.Rename(filepath.Join(mirrorDir, "dir-to-rename"), filepath.Join(mirrorDir, "rename")))
	// Create whiteout (character device 0,0)
	require.NoError(t, unix.Mknod(filepath.Join(s6, "dir-to-rename"), uint32(whMode), int(whDev)))
	require.NoError(t, os.MkdirAll(filepath.Join(s6, "rename"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(s6, "rename", "file-under-renamed-dir.txt"), []byte("my dir is renamed"), 0644))

	// sealed layer 7: Delete dir
	s7 := filepath.Join(sealedLayerDir, "00007", "sealed")
	require.NoError(t, os.MkdirAll(s7, 0755))
	require.NoError(t, os.Remove(filepath.Join(mirrorDir, "dir-to-delete")))
	// Create whiteout (character device 0,0)
	require.NoError(t, unix.Mknod(filepath.Join(s7, "dir-to-delete"), uint32(whMode), int(whDev)))

	// sealed layer 8: Change file permission
	s8 := filepath.Join(sealedLayerDir, "00008", "sealed")
	require.NoError(t, os.MkdirAll(s8, 0755))
	require.NoError(t, os.Chmod(filepath.Join(mirrorDir, "file-to-chmod.txt"), 0644))
	require.NoError(t, os.WriteFile(filepath.Join(s8, "file-to-chmod.txt"), []byte("content1"), 0644))

	// sealed layer 9: Change dir permission
	s9 := filepath.Join(sealedLayerDir, "00009", "sealed")
	require.NoError(t, os.MkdirAll(s9, 0755))
	require.NoError(t, os.Chmod(filepath.Join(mirrorDir, "dir-to-chmod"), 0755))
	require.NoError(t, os.Mkdir(filepath.Join(s9, "dir-to-chmod"), 0755))

	// Create snapshot directory
	snapshotRoot := testhelper.TempDir(t)
	snapshotDir := filepath.Join(snapshotRoot, "snapshot")
	require.NoError(t, os.MkdirAll(snapshotDir, 0755))

	// Create snapshot with a filter that accepts all files
	stats := &SnapshotStatistics{}
	acceptAllFilter := filter.FilterFunc(func(path string) bool { return true })

	err := driver.CreateDirectorySnapshot(ctx, originalDir, snapshotDir, acceptAllFilter, stats, 0)
	require.NoError(t, err)

	// Verify the snapshot was created
	require.DirExists(t, snapshotDir)

	// Verify the snapshot dir is the same as mirror
	readFileContent := func(t *testing.T, file string) []byte {
		data, err := os.ReadFile(file)
		require.NoError(t, err)
		return data
	}
	require.NoError(t, filepath.Walk(snapshotDir, func(path string, info os.FileInfo, err error) error {
		relPath, err := filepath.Rel(snapshotDir, path)
		require.NoError(t, err)
		if relPath == "." {
			return nil
		}
		targetAbsPath := filepath.Join(mirrorDir, relPath)
		if info.IsDir() {
			require.DirExists(t, targetAbsPath)
		} else {
			require.FileExists(t, targetAbsPath)
			require.Equal(t, readFileContent(t, path), readFileContent(t, targetAbsPath))
		}
		return nil
	}))

	// Verify overlay directories were created
	require.DirExists(t, driver.getOverlayUpper(snapshotDir))
	require.DirExists(t, driver.getOverlayWork(snapshotDir))

	// Clean up
	require.NoError(t, driver.Close([]string{snapshotDir}))
	require.NoDirExists(t, driver.getOverlayUpper(snapshotDir))
	require.NoDirExists(t, driver.getOverlayWork(snapshotDir))
}

// TODO test the thread safety
func TestStackedOverlayFSDriver_CreateDirectorySnapshot_ThreadSafety(t *testing.T) {
	logger := testhelper.NewLogger(t)
	storageRoot := testhelper.TempDir(t)
	driver := &StackedOverlayFSDriver{
		logger:      logger,
		storageRoot: storageRoot,
		workingDir:  filepath.Join(storageRoot, "stacked-overlayfs"),
	}
	require.NoError(t, driver.CheckCompatibility())

	// driver.CreateDirectorySnapshot()
	// thread1 write a file1, but take long
	// thread2 starts after thread 1 and try to write file2
	// thread3 starts after thread 1 and try to write file3
	// Only thread1 should be successful and we should see file1 in the snapshot
	// thread2 and thread3 should fall back as reader

}

func TestStackedOverlayFSDriver_Registration(t *testing.T) {
	logger := testhelper.NewLogger(t)
	drivers := GetRegisteredDrivers()
	require.Contains(t, drivers, "stacked-overlayfs")

	driver, err := NewDriver("stacked-overlayfs", "", logger)
	if runtime.GOOS != "linux" {
		require.Error(t, err)
		require.Contains(t, err.Error(), "stacked-overlayfs driver requires Linux")
		return
	}

	// On Linux, check if the driver can be created
	if err != nil {
		// If creation fails, it should be due to missing overlay or namespace support
		require.Contains(t, err.Error(), "compatibility check failed")
		return
	}

	require.NotNil(t, driver)
	require.Equal(t, "stacked-overlayfs", driver.Name())
}
