package raftmgr

import (
	"context"
	"fmt"
	"io"
	"io/ioutil"
	"math/rand"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/wal"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

// Size constants for readability
const (
	KB = 1024
	MB = 1024 * KB
	GB = 1024 * MB
)

// benchConfig defines a benchmark configuration with varying file counts and entry sizes
type benchConfig struct {
	fileCount int
	entrySize int64
	name      string
}

// benchConfigs defines the benchmark matrix
var benchConfigs = []benchConfig{
	{fileCount: 10, entrySize: 0, name: "10Files_Empty"},
	{fileCount: 100, entrySize: 0, name: "100Files_Empty"},
	{fileCount: 10, entrySize: 10 * KB, name: "10Files_10KB"},
	{fileCount: 100, entrySize: 10 * KB, name: "100Files_10KB"},
	{fileCount: 1, entrySize: 100 * MB, name: "10Files_100MB"},
	{fileCount: 10, entrySize: 100 * MB, name: "10Files_100MB"},
	{fileCount: 1, entrySize: 1 * GB, name: "10Files_100MB"},
}

// createTestData generates test data with the specified number of files and total size
func createTestData(b *testing.B, fileCount int, totalSize int64) string {
	b.Helper()

	// Create a temporary directory for the test data
	tempDir, err := ioutil.TempDir("", "benchmark_test_data")
	require.NoError(b, err)

	// Calculate size per file (approximately)
	var sizePerFile int64
	if fileCount > 0 {
		sizePerFile = totalSize / int64(fileCount)
	}

	// Create the test files
	for i := 0; i < fileCount; i++ {
		filePath := filepath.Join(tempDir, fmt.Sprintf("file-%d", i))

		// For the last file, adjust size to ensure exact total size
		fileSize := sizePerFile
		if i == fileCount-1 && fileCount > 0 {
			fileSize = totalSize - (sizePerFile * int64(i))
		}

		// Create file with random data
		if fileSize > 0 {
			data := make([]byte, fileSize)
			_, err = rand.Read(data)
			require.NoError(b, err)

			err = os.WriteFile(filePath, data, 0o644)
			require.NoError(b, err)
		} else {
			// Create empty file
			f, err := os.Create(filePath)
			require.NoError(b, err)
			require.NoError(b, f.Close())
		}
	}

	// Create a WAL entry with the test data
	entryDir := filepath.Join(tempDir, "entry")
	require.NoError(b, os.Mkdir(entryDir, 0o755))

	// Create a simple manifest for the entry
	entry := wal.NewEntry(entryDir)
	entry.SetKey([]byte("benchmark-key"), []byte("benchmark-value"))

	// Write the manifest
	ctx := context.Background()
	require.NoError(b, wal.WriteManifest(ctx, entryDir, &gitalypb.LogEntry{
		Operations: entry.Operations(),
	}))

	return entryDir
}

// copyDir recursively copies a directory tree, attempting to preserve permissions.
func copyDir(source, destination string) error {
	// Get properties of source directory
	srcInfo, err := os.Stat(source)
	if err != nil {
		return err
	}

	// Create the destination directory
	if err = os.MkdirAll(destination, srcInfo.Mode()); err != nil {
		return err
	}

	entries, err := os.ReadDir(source)
	if err != nil {
		return err
	}

	for _, entry := range entries {
		srcPath := filepath.Join(source, entry.Name())
		dstPath := filepath.Join(destination, entry.Name())

		if entry.IsDir() {
			// Create subdirectories recursively
			if err = copyDir(srcPath, dstPath); err != nil {
				return err
			}
		} else {
			// Copy regular files
			srcFile, err := os.Open(srcPath)
			if err != nil {
				return err
			}
			defer srcFile.Close()

			dstFile, err := os.Create(dstPath)
			if err != nil {
				return err
			}
			defer dstFile.Close()

			if _, err = io.Copy(dstFile, srcFile); err != nil {
				return err
			}

			// Get and set file mode
			srcInfo, err := os.Stat(srcPath)
			if err != nil {
				return err
			}
			if err = os.Chmod(dstPath, srcInfo.Mode()); err != nil {
				return err
			}
		}
	}
	return nil
}

// BenchmarkCompareEntryCreation benchmarks and compares entry creation between
// Raft replica and local log manager for different configurations
func BenchmarkEntryInsertion(b *testing.B) {
	// createRaftReplicaForBenchMark := func(t testing.TB, ctx context.Context, raftCfg config.Raft, partitionID storage.PartitionID, metrics *Metrics) (*Replica, error) {
	// 	logger := testhelper.NewLogger(t)
	// 	cfg := testcfg.Build(t)
	//
	// 	storageName := cfg.Storages[0].Name
	// 	stagingDir := testhelper.TempDir(t)
	// 	stateDir := testhelper.TempDir(t)
	// 	posTracker := log.NewPositionTracker()
	//
	// 	dbMgr := openTestDB(t, ctx, cfg, logger)
	//
	// 	db, err := dbMgr.GetDB(storageName)
	// 	require.NoError(t, err)
	//
	// 	logStore, err := NewReplicaLogStore(storageName, partitionID, raftCfg, db, stagingDir, stateDir, &mockConsumer{}, posTracker, logger, metrics)
	// 	require.NoError(t, err)
	//
	// 	raftNode, err := NewNode(cfg, logger, dbMgr, nil)
	// 	require.NoError(t, err)
	//
	// 	raftFactory := DefaultFactoryWithNode(raftCfg, raftNode)
	//
	// 	manager, err := raftFactory(storageName, partitionID, logStore, logger, metrics)
	//
	// 	return manager, err
	// }
	//
	for _, bc := range benchConfigs {
		// Create test data once outside the benchmark loop
		fixturePath := createTestData(b, bc.fileCount, bc.entrySize)
		defer os.RemoveAll(filepath.Dir(fixturePath))

		// Create benchmark for this configuration
		b.Run(bc.name, func(b *testing.B) {
			// Run sub-benchmark for Raft replica
			b.Run("Raft replica", func(b *testing.B) {
				ctx := testhelper.Context(b)

				raftCfg := raftConfigsForTest(b)
				partitionID := storage.PartitionID(1)
				metrics := NewMetrics()
				replica, err := createRaftReplica(b, ctx, raftCfg, partitionID, metrics)
				require.NoError(b, err)
				defer func() { testhelper.MustClose(b, replica) }()

				err = replica.Initialize(ctx, 0)
				require.NoError(b, err)

				b.ResetTimer()
				b.ReportAllocs()

				entriesDir := testhelper.TempDir(b)
				began := time.Now()
				for i := 0; i < b.N; i++ {
					b.StopTimer()
					entryPath := filepath.Join(entriesDir, fmt.Sprintf("%d", i))
					err = copyDir(fixturePath, entryPath)
					b.StartTimer()

					if err != nil {
						b.Fatal(err)
					}

					// Create an entry via the Replica
					_, err = replica.AppendLogEntry(entryPath)
					if err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				b.ReportMetric(float64(b.N)/time.Since(began).Seconds(), "ops/s")
			})

			// Run sub-benchmark for Local log manager
			// b.Run("Local log manager", func(b *testing.B) {
			// 	ctx := testhelper.Context(b)
			//
			// 	stagingDir := testhelper.TempDir(b)
			// 	stateDir := testhelper.TempDir(b)
			// 	posTracker := log.NewPositionTracker()
			//
			// 	// First, create a local (non-Raft) log manager and add some entries
			// 	localLog := log.NewManager("test-storage", 1, stagingDir, stateDir, nil, posTracker)
			// 	defer func() { testhelper.MustClose(b, localLog) }()
			//
			// 	err := localLog.Initialize(ctx, 0)
			// 	require.NoError(b, err)
			//
			// 	b.ResetTimer()
			// 	b.ReportAllocs()
			//
			// 	entriesDir := testhelper.TempDir(b)
			// 	began := time.Now()
			// 	for i := 0; i < b.N; i++ {
			// 		b.StopTimer()
			// 		entryPath := filepath.Join(entriesDir, fmt.Sprintf("%d", i))
			// 		err := copyDir(fixturePath, entryPath)
			// 		b.StartTimer()
			//
			// 		if err != nil {
			// 			b.Fatal(err)
			// 		}
			//
			// 		// Create an entry via the local log manager
			// 		_, err = localLog.AppendLogEntry(entryPath)
			// 		if err != nil {
			// 			b.Fatal(err)
			// 		}
			// 	}
			// 	b.StopTimer()
			// 	b.ReportMetric(float64(b.N)/time.Since(began).Seconds(), "ops/s")
			// })
		})
	}
}

// benchmarkConsumer is a mock implementation of storage.LogConsumer for testing in benchmarks
type benchmarkConsumer struct{}

func (m *benchmarkConsumer) NotifyNewEntries(storageName string, ptnID storage.PartitionID, oldestLSN, latestLSN storage.LSN) {
}
