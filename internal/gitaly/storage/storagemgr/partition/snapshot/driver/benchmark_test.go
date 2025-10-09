package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
)

// BenchmarkDriver_Snapshots tests snapshot creation with various file counts and concurrency levels
func BenchmarkDriver_Snapshots(b *testing.B) {
	//fileCounts := []int{10, 50, 100, 500, 1000, 5000, 50_000}
	fileCounts := []int{10}

	drivers := []struct {
		name   string
		driver Driver
	}{
		//{"DeepClone", &DeepCloneDriver{}},
		//{"OverlayFS", &OverlayFSDriver{}},
		{"StackedOverlayFS", &StackedOverlayFSDriver{}},
	}

	for _, driver := range drivers {
		// Skip overlayfs on non-Linux systems
		if strings.Contains(driver.name, "OverlayFS") && runtime.GOOS != "linux" {
			continue
		}

		for _, fileCount := range fileCounts {
			name := fmt.Sprintf("%s_Files%d", driver.name, fileCount)
			b.Run(name, func(b *testing.B) {
				ctx := testhelper.Context(b)
				sourceDir := setupBenchmarkRepository(b, fileCount, driver.name)

				// Skip overlayfs if compatibility check fails
				if strings.Contains(driver.name, "OverlayFS") {
					if err := driver.driver.CheckCompatibility(); err != nil {
						b.Skip("OverlayFS compatibility check failed:", err)
					}
				}

				b.ReportAllocs()
				b.ResetTimer()
				start := time.Now()

				b.RunParallel(func(pb *testing.PB) {
					for pb.Next() {
						snapshotRoot := b.TempDir()
						snapshotDir := filepath.Join(snapshotRoot, "snapshot")
						stats := &SnapshotStatistics{}

						err := driver.driver.CreateDirectorySnapshot(ctx, sourceDir, snapshotDir, nil, stats)
						assert.NoError(b, err)
						assert.NoError(b, driver.driver.Close([]string{snapshotDir}))
						assert.NoDirExists(b, snapshotDir)
					}
				})

				elapsed := time.Since(start)
				snapshotsPerSecond := float64(b.N) / elapsed.Seconds()
				b.ReportMetric(snapshotsPerSecond, "snapshots/sec")
			})
		}
	}
}

// BenchmarkDriver_FileSize tests performance with different file sizes
func BenchmarkDriver_FileSize(b *testing.B) {
	fileSizes := []int{
		1024,              // 1KB
		10 * 1024,         // 10KB
		100 * 1024,        // 100KB
		1024 * 1024,       // 1MB
		10 * 1024 * 1024,  // 10MB
		100 * 1024 * 1024, // 100MB
	}
	fileCount := 50

	drivers := []struct {
		name   string
		driver Driver
	}{
		{"DeepClone", &DeepCloneDriver{}},
		{"OverlayFS", &OverlayFSDriver{}},
		{"StackedOverlayFS", &StackedOverlayFSDriver{}},
	}

	for _, driver := range drivers {
		// Skip overlayfs on non-Linux systems
		if driver.name == "OverlayFS" && runtime.GOOS != "linux" {
			continue
		}

		for _, size := range fileSizes {
			b.Run(fmt.Sprintf("%s_Size%dB", driver.name, size), func(b *testing.B) {
				ctx := testhelper.Context(b)
				sourceDir := b.TempDir()
				lowerDirs := setupPackfiles(b, sourceDir, fileCount, size, driver.name)
				// Skip overlayfs if compatibility check fails
				if driver.name == "OverlayFS" {
					if err := driver.driver.CheckCompatibility(); err != nil {
						b.Skip("OverlayFS compatibility check failed:", err)
					}
				} else {
					lowerDirs = []string{sourceDir}
				}
				b.ReportAllocs()
				b.ResetTimer()
				start := time.Now()

				for i := 0; i < b.N; i++ {
					snapshotRoot := b.TempDir()
					snapshotDir := filepath.Join(snapshotRoot, "snapshot")
					stats := &SnapshotStatistics{}

					assert.NoError(b, driver.driver.CreateDirectorySnapshot(ctx, lowerDirs, snapshotDir, nil, stats))
					assert.NoError(b, driver.driver.Close([]string{snapshotDir}))
					assert.NoDirExists(b, snapshotDir)
				}

				elapsed := time.Since(start)
				snapshotsPerSecond := float64(b.N) / elapsed.Seconds()
				b.ReportMetric(snapshotsPerSecond, "snapshots/sec")
			})
		}
	}
}

// setupBenchmarkRepository creates a test repository with the specified number of files
func setupBenchmarkRepository(b *testing.B, fileCount int, driverName string) []string {
	sourceDir := b.TempDir()
	var sealedLayerDir string
	sealedLayers := make([]string, 0)
	if driverName == "StackedOverlayFS" {
		sealedLayerDir = b.TempDir()
		sealedLayers = append(sealedLayers, sourceDir)
	}

	// Create a realistic Git repository structure
	dirs := []string{
		"objects/pack",
		"objects/info",
		"refs/heads",
		"refs/tags",
		"hooks",
	}

	for _, dir := range dirs {
		require.NoError(b, os.MkdirAll(filepath.Join(sourceDir, dir), 0o755))
	}

	// Create some standard Git files
	gitFiles := map[string]string{
		"HEAD":        "ref: refs/heads/main\n",
		"config":      "[core]\n\trepositoryformatversion = 0\n",
		"packed-refs": "# pack-refs with: peeled fully-peeled sorted\n",
	}

	for filename, content := range gitFiles {
		require.NoError(b, os.WriteFile(filepath.Join(sourceDir, filename), []byte(content), 0o644))
	}

	refsDir := filepath.Join(sourceDir, "refs/heads")
	require.NoError(b, os.MkdirAll(refsDir, 0o755))

	for i := 0; i < fileCount/4*3; i++ {
		refName := fmt.Sprintf("branch-%d", i)
		refSHA := fmt.Sprintf("%040x", i)
		content := fmt.Sprintf("%s %s\n", refSHA, refName)
		if driverName == "StackedOverlayFS" {
			sealedLayer := filepath.Join(sealedLayerDir, fmt.Sprintf("r%d", i))
			refsDir = filepath.Join(sealedLayer, "refs/heads")
			require.NoError(b, os.MkdirAll(refsDir, 0o755))
			sealedLayers = append(sealedLayers, sealedLayer)
		}
		require.NoError(b, os.WriteFile(filepath.Join(refsDir, refName), []byte(content), 0o644))

	}

	if driverName == "StackedOverlayFS" {
		packfileSealedLayers := setupPackfiles(b, sourceDir, fileCount/4, 1024, driverName)
		sealedLayers = append(sealedLayers, packfileSealedLayers[1:]...) // packfileSealedLayers[1:] takes out sourceDir
		return sealedLayers
	}
	setupPackfiles(b, sourceDir, fileCount/4, 1024, driverName)
	return []string{sourceDir}
}

func setupPackfiles(b *testing.B, sourceDir string, fileCount, fileSize int, driverName string) []string {
	// Create Git repository structure
	require.NoError(b, os.MkdirAll(filepath.Join(sourceDir, "objects/pack"), 0o755))

	var sealedLayerDir string
	sealedLayers := make([]string, 0)
	if driverName == "StackedOverlayFS" {
		sealedLayerDir = b.TempDir()
		sealedLayers = append(sealedLayers, sourceDir)
	}

	// Create pack files with specified size
	content := make([]byte, fileSize)
	for i := range content {
		content[i] = byte(i % 256)
	}

	for i := 0; i < fileCount; i++ {
		packName := fmt.Sprintf("pack-%040x", i)

		if driverName == "StackedOverlayFS" {
			sealedLayer := filepath.Join(sealedLayerDir, fmt.Sprintf("p%d", i))
			require.NoError(b, os.MkdirAll(filepath.Join(sealedLayer, "objects/pack"), 0o755))
			sealedLayers = append(sealedLayers, sealedLayer)
			require.NoError(b, os.WriteFile(filepath.Join(sealedLayer, "objects/pack", packName+".pack"), content, 0o644))
			require.NoError(b, os.WriteFile(filepath.Join(sealedLayer, "objects/pack", packName+".idx"), []byte("IDX"), 0o644))
		} else {
			require.NoError(b, os.WriteFile(filepath.Join(sourceDir, "objects/pack", packName+".pack"), content, 0o644))
			require.NoError(b, os.WriteFile(filepath.Join(sourceDir, "objects/pack", packName+".idx"), []byte("IDX"), 0o644))
		}

	}

	if driverName == "StackedOverlayFS" {
		return sealedLayers
	}

	return []string{sourceDir}
}
