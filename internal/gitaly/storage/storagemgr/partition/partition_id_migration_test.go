package partition

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/dgraph-io/badger/v4"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/keyvalue"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper/testcfg"
)

func TestPartitionIDMigrator_Forward(t *testing.T) {
	t.Parallel()

	t.Run("successful migration", func(t *testing.T) {
		t.Parallel()
		// Create a new temp directory for this test
		tempDir := testhelper.TempDir(t)
		partitionsDir := filepath.Join(tempDir, "partitions")
		cfg := testcfg.Build(t, testcfg.WithStorages("testStorage"))

		logger := testhelper.SharedLogger(t)
		ctx := testhelper.Context(t)

		// Create partitions directory
		err := os.MkdirAll(filepath.Join(tempDir, "partitions"), mode.Directory)
		require.NoError(t, err, "Failed to create partitions directory")

		_, db := getTestDBManager(t, ctx, cfg, logger)

		// Setup old format DB keys for both partitions
		setupOldFormatDBKeys(t, db, "123")
		setupOldFormatDBKeys(t, db, "456")

		migrator, err := NewIDMigrator(partitionsDir, cfg.Storages[0].Name, db)
		require.NoError(t, err)

		// Setup old partition structure using the helper
		setupDirectory(t, partitionsDir, map[string]bool{
			"xx/yy/123/wal/0000000000000001/RAFT": false,
			"zz/yy/456/wal/0000000000000001/RAFT": false,
		})

		// Run the migration
		require.NoError(t, migrator.Forward())

		// Verify DB keys were migrated for both partitions
		verifyNewFormatDBKeys(t, db, cfg.Storages[0].Name, "123")
		verifyNewFormatDBKeys(t, db, cfg.Storages[0].Name, "456")

		// Verify old structure is gone, new structure should exist
		testhelper.RequireDirectoryState(t, partitionsDir, "", testhelper.DirectoryState{
			"/":      {Mode: mode.Directory},
			"/xx":    {Mode: mode.Directory},
			"/xx/yy": {Mode: mode.Directory}, // parent of partition 123 still remains
			"/zz":    {Mode: mode.Directory},
			"/zz/yy": {Mode: mode.Directory}, // parent of partition 456 still remains
			"/43":    {Mode: mode.Directory},
			"/43/02": {Mode: mode.Directory},
			"/43/02/4302ef58917c73c82721690cbf90475f82c7863dbdf8c73fe012ce5aed77ef8c":                           {Mode: mode.Directory},
			"/43/02/4302ef58917c73c82721690cbf90475f82c7863dbdf8c73fe012ce5aed77ef8c/wal":                       {Mode: mode.Directory},
			"/43/02/4302ef58917c73c82721690cbf90475f82c7863dbdf8c73fe012ce5aed77ef8c/wal/0000000000000001":      {Mode: mode.Directory},
			"/43/02/4302ef58917c73c82721690cbf90475f82c7863dbdf8c73fe012ce5aed77ef8c/wal/0000000000000001/RAFT": {Mode: mode.File, Content: content},
			"/7e":    {Mode: mode.Directory},
			"/7e/8d": {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a":                           {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal":                       {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal/0000000000000001":      {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal/0000000000000001/RAFT": {Mode: mode.File, Content: content},
		})

		assertPartitionIDMigrationKeyExists(t, migrator.db)
		migrated, err := migrator.CheckMigrationStatus()
		require.NoError(t, err)
		require.True(t, migrated)
	})

	t.Run("can be run multiple times", func(t *testing.T) {
		t.Parallel()

		// Create a new temp directory for this test
		tempDir := testhelper.TempDir(t)
		partitionsDir := filepath.Join(tempDir, "partitions")

		cfg := testcfg.Build(t, testcfg.WithStorages("testStorage"))

		logger := testhelper.SharedLogger(t)
		ctx := testhelper.Context(t)

		// Create partitions directory
		err := os.MkdirAll(filepath.Join(tempDir, "partitions"), mode.Directory)
		require.NoError(t, err, "Failed to create partitions directory")

		_, db := getTestDBManager(t, ctx, cfg, logger)

		// Setup old format DB keys
		setupOldFormatDBKeys(t, db, "123")

		migrator, err := NewIDMigrator(partitionsDir, cfg.Storages[0].Name, db)
		require.NoError(t, err)

		// Setup structure with read-only directory to cause cleanup error
		setupDirectory(t, partitionsDir, map[string]bool{
			"xx/yy/123/wal/0000000000000001": true, // partition directory
		})

		// Make the directory read-only on the parent to cause error during cleanup
		oldPartitionPath := filepath.Join(partitionsDir, "xx/yy")
		err = os.Chmod(oldPartitionPath, 0o500) // read-only
		require.NoError(t, err)

		// Run the migration - should complete the migration but fail during cleanup
		require.Error(t, migrator.Forward())

		// Restore permissions for cleanup
		assert.NoError(t, os.Chmod(oldPartitionPath, mode.Directory))

		// Since cleanup failed, old structure still exists
		testhelper.RequireDirectoryState(t, partitionsDir, "", testhelper.DirectoryState{
			"/":          {Mode: mode.Directory},
			"/xx":        {Mode: mode.Directory},
			"/xx/yy":     {Mode: mode.Directory},
			"/xx/yy/123": {Mode: mode.Directory}, // expected to not be cleaned up
			"/7e":        {Mode: mode.Directory},
			"/7e/8d":     {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a":                      {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal":                  {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal/0000000000000001": {Mode: mode.Directory},
		})
		assertPartitionIDMigrationKeyAbsent(t, migrator.db)
		migrated, err := migrator.CheckMigrationStatus()
		require.NoError(t, err)
		require.False(t, migrated)
		require.NoError(t, migrator.Forward())

		// /xx/yy/123 got cleaned up
		testhelper.RequireDirectoryState(t, partitionsDir, "", testhelper.DirectoryState{
			"/":      {Mode: mode.Directory},
			"/xx":    {Mode: mode.Directory},
			"/xx/yy": {Mode: mode.Directory},
			"/7e":    {Mode: mode.Directory},
			"/7e/8d": {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a":                      {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal":                  {Mode: mode.Directory},
			"/7e/8d/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal/0000000000000001": {Mode: mode.Directory},
		})
		assertPartitionIDMigrationKeyExists(t, migrator.db)
		migrated, err = migrator.CheckMigrationStatus()
		require.NoError(t, err)
		require.True(t, migrated)
	})
}

func TestPartitionIDMigrator_Backward(t *testing.T) {
	t.Parallel()

	t.Run("successful migration", func(t *testing.T) {
		t.Parallel()
		// Create a new temp directory for this test
		tempDir := testhelper.TempDir(t)
		partitionsDir := filepath.Join(tempDir, "partitions")
		cfg := testcfg.Build(t, testcfg.WithStorages("testStorage"))
		logger := testhelper.SharedLogger(t)
		ctx := testhelper.Context(t)

		// Create partitions directory
		err := os.MkdirAll(filepath.Join(tempDir, "partitions"), mode.Directory)
		require.NoError(t, err, "Failed to create partitions directory")

		_, db := getTestDBManager(t, ctx, cfg, logger)

		// Setup new format DB keys for both partitions
		setupNewFormatDBKeys(t, db, cfg.Storages[0].Name, "123")
		setupNewFormatDBKeys(t, db, cfg.Storages[0].Name, "456")

		migrator, err := NewIDMigrator(partitionsDir, cfg.Storages[0].Name, db)
		require.NoError(t, err)
		// Setup new partition structure using the helper
		setupDirectory(t, partitionsDir, map[string]bool{
			"xx/yy/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal/0000000000000001/RAFT": false,
			"zz/yy/4302ef58917c73c82721690cbf90475f82c7863dbdf8c73fe012ce5aed77ef8c/wal/0000000000000001/RAFT": false,
		})

		// Run the migration
		err = migrator.Backward()
		require.NoError(t, err)

		// Verify DB keys were reverted for both partitions
		verifyOldFormatDBKeys(t, db, cfg.Storages[0].Name, "123")
		verifyOldFormatDBKeys(t, db, cfg.Storages[0].Name, "456")

		testhelper.RequireDirectoryState(t, partitionsDir, "", testhelper.DirectoryState{
			"/":                                    {Mode: mode.Directory},
			"/xx":                                  {Mode: mode.Directory},
			"/xx/yy":                               {Mode: mode.Directory},
			"/zz":                                  {Mode: mode.Directory},
			"/zz/yy":                               {Mode: mode.Directory},
			"/b3":                                  {Mode: mode.Directory},
			"/b3/a8":                               {Mode: mode.Directory},
			"/b3/a8/456":                           {Mode: mode.Directory},
			"/b3/a8/456/wal":                       {Mode: mode.Directory},
			"/b3/a8/456/wal/0000000000000001":      {Mode: mode.Directory},
			"/b3/a8/456/wal/0000000000000001/RAFT": {Mode: mode.File, Content: content},
			"/a6":                                  {Mode: mode.Directory},
			"/a6/65":                               {Mode: mode.Directory},
			"/a6/65/123":                           {Mode: mode.Directory},
			"/a6/65/123/wal":                       {Mode: mode.Directory},
			"/a6/65/123/wal/0000000000000001":      {Mode: mode.Directory},
			"/a6/65/123/wal/0000000000000001/RAFT": {Mode: mode.File, Content: content},
		})
		assertPartitionIDMigrationKeyAbsent(t, migrator.db)
	})

	t.Run("can be run multiple times", func(t *testing.T) {
		t.Parallel()

		// Create a new temp directory for this test
		tempDir := testhelper.TempDir(t)
		partitionsDir := filepath.Join(tempDir, "partitions")
		cfg := testcfg.Build(t, testcfg.WithStorages("testStorage"))
		logger := testhelper.SharedLogger(t)
		ctx := testhelper.Context(t)

		// Create partitions directory
		err := os.MkdirAll(filepath.Join(tempDir, "partitions"), mode.Directory)
		require.NoError(t, err, "Failed to create partitions directory")

		_, db := getTestDBManager(t, ctx, cfg, logger)

		// Setup new format DB keys
		setupNewFormatDBKeys(t, db, cfg.Storages[0].Name, "123")

		migrator, err := NewIDMigrator(partitionsDir, cfg.Storages[0].Name, db)
		require.NoError(t, err)
		// Setup structure with read-only directory to cause cleanup error
		structure := map[string]bool{
			"qq/yy/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a/wal/0000000000000001/RAFT": false, // partition directory
		}

		// Creates all the parent dirs in the path specified
		setupDirectory(t, partitionsDir, structure)

		// Make the directory read-only on the parent to cause error during cleanup
		newPartitionPath := filepath.Join(partitionsDir, "qq/yy")
		require.NoError(t, os.Chmod(newPartitionPath, 0o500)) // read-only

		// Run the migration - should complete the migration but fail during cleanup
		require.Error(t, migrator.Backward())

		_, err = os.Stat(filepath.Join(partitionsDir, "qq/yy/7e8d5c8eba5c5e3f2f0e9a64e0f4537a7892f5991123a79e289af47ed1c7c75a"))
		assert.NoError(t, err, "Dir should exist as it didn't get cleaned up")

		// Restore permissions for cleanup
		assert.NoError(t, os.Chmod(newPartitionPath, mode.Directory))
		require.NoError(t, migrator.Backward())

		testhelper.RequireDirectoryState(t, partitionsDir, "", testhelper.DirectoryState{
			"/":                                    {Mode: mode.Directory},
			"/qq":                                  {Mode: mode.Directory},
			"/qq/yy":                               {Mode: mode.Directory},
			"/a6":                                  {Mode: mode.Directory},
			"/a6/65":                               {Mode: mode.Directory},
			"/a6/65/123":                           {Mode: mode.Directory},
			"/a6/65/123/wal":                       {Mode: mode.Directory},
			"/a6/65/123/wal/0000000000000001":      {Mode: mode.Directory},
			"/a6/65/123/wal/0000000000000001/RAFT": {Mode: mode.File, Content: content},
		})
		assertPartitionIDMigrationKeyAbsent(t, migrator.db)
	})
}

// assertPartitionIDMigrationKeyExists checks if the partition ID format migration key exists in the database
func assertPartitionIDMigrationKeyExists(t *testing.T, db keyvalue.Store) {
	require.NoError(t, db.View(func(txn keyvalue.ReadWriter) error {
		item, err := txn.Get(partitionIDFormatMigrationKey)
		require.NoError(t, err)
		require.NotNil(t, item) // Ensure we got a valid item
		return nil
	}))
}

// assertPartitionIDMigrationKeyAbsent checks if the partition ID format migration key is absent from the database
func assertPartitionIDMigrationKeyAbsent(t *testing.T, db keyvalue.Store) {
	require.NoError(t, db.View(func(txn keyvalue.ReadWriter) error {
		_, getErr := txn.Get(partitionIDFormatMigrationKey)
		require.ErrorIs(t, getErr, badger.ErrKeyNotFound)
		return nil
	}))
}

// setupOldFormatDBKeys creates DB keys in the old uint64 format for testing
func setupOldFormatDBKeys(t *testing.T, db keyvalue.Store, partitionID string) {
	t.Helper()

	require.NoError(t, db.Update(func(txn keyvalue.ReadWriter) error {
		// Create old format partition key (uint64)
		val, err := strconv.ParseUint(partitionID, 10, 64)
		require.NoError(t, err)

		marshaled := make([]byte, 8)
		binary.BigEndian.PutUint64(marshaled, val)

		// Set a partition key with old format
		oldPartitionKey := make([]byte, 0, 2+8+len("/test_key"))
		oldPartitionKey = append(oldPartitionKey, []byte("p/")...)
		oldPartitionKey = append(oldPartitionKey, marshaled...)
		oldPartitionKey = append(oldPartitionKey, []byte("/test_key")...)
		require.NoError(t, txn.Set(oldPartitionKey, []byte("test_value")))

		// Set a partition assignment key with old format value (use unique key per partition)
		assignmentKey := []byte("partition_assignment/test_repo_" + partitionID)
		require.NoError(t, txn.Set(assignmentKey, marshaled))

		return nil
	}))
}

// setupNewFormatDBKeys creates DB keys in the new hash format for testing
func setupNewFormatDBKeys(t *testing.T, db keyvalue.Store, storageName, partitionID string) {
	t.Helper()

	require.NoError(t, db.Update(func(txn keyvalue.ReadWriter) error {
		// Create new format partition key (hash)
		hashedPartitionID := getHashedPartitionID(storageName, partitionID)
		newPartitionKey := append([]byte("p/"), append([]byte(hashedPartitionID), []byte("/test_key")...)...)
		require.NoError(t, txn.Set(newPartitionKey, []byte("test_value")))

		// Set a partition assignment key with new format value (use unique key per partition)
		assignmentKey := []byte("partition_assignment/test_repo_" + partitionID)
		require.NoError(t, txn.Set(assignmentKey, []byte(hashedPartitionID)))

		// Store the hash mapping for undo operation
		hashMappingKey := append(prefixIDMigrationMapping, []byte(hashedPartitionID)...)
		require.NoError(t, txn.Set(hashMappingKey, []byte(partitionID)))

		return nil
	}))
}

// verifyNewFormatDBKeys verifies that DB keys have been migrated to the new hash format
func verifyNewFormatDBKeys(t *testing.T, db keyvalue.Store, storageName, partitionID string) {
	t.Helper()

	require.NoError(t, db.View(func(txn keyvalue.ReadWriter) error {
		// Verify new format partition key exists (hash-based)
		hashedPartitionID := getHashedPartitionID(storageName, partitionID)
		newPartitionKey := make([]byte, 0, 2+len(hashedPartitionID)+len("/test_key"))
		newPartitionKey = append(newPartitionKey, []byte("p/")...)
		newPartitionKey = append(newPartitionKey, []byte(hashedPartitionID)...)
		newPartitionKey = append(newPartitionKey, []byte("/test_key")...)

		item, err := txn.Get(newPartitionKey)
		require.NoError(t, err, "new format partition key should exist")

		value, err := item.ValueCopy(nil)
		require.NoError(t, err)
		require.Equal(t, "test_value", string(value))

		// Verify old format partition key does not exist
		val, err := strconv.ParseUint(partitionID, 10, 64)
		require.NoError(t, err)

		marshaled := make([]byte, 8)
		binary.BigEndian.PutUint64(marshaled, val)
		oldPartitionKey := make([]byte, 0, 2+8+len("/test_key"))
		oldPartitionKey = append(oldPartitionKey, []byte("p/")...)
		oldPartitionKey = append(oldPartitionKey, marshaled...)
		oldPartitionKey = append(oldPartitionKey, []byte("/test_key")...)

		_, err = txn.Get(oldPartitionKey)
		require.ErrorIs(t, err, badger.ErrKeyNotFound, "old format partition key should not exist")

		// Verify partition assignment value is in new hash format (use unique key per partition)
		assignmentKey := []byte("partition_assignment/test_repo_" + partitionID)
		item, err = txn.Get(assignmentKey)
		require.NoError(t, err)

		assignmentValue, err := item.ValueCopy(nil)
		require.NoError(t, err)
		require.Equal(t, hashedPartitionID, string(assignmentValue), "assignment value should be in new hash format")

		// Verify hash mapping exists
		hashMappingKey := append(prefixIDMigrationMapping, []byte(hashedPartitionID)...)
		item, err = txn.Get(hashMappingKey)
		require.NoError(t, err, "hash mapping should exist")

		mappingValue, err := item.ValueCopy(nil)
		require.NoError(t, err)
		require.Equal(t, partitionID, string(mappingValue), "hash mapping should map to original partition ID")

		return nil
	}))
}

// verifyOldFormatDBKeys verifies that DB keys have been reverted to the old uint64 format
func verifyOldFormatDBKeys(t *testing.T, db keyvalue.Store, storageName, partitionID string) {
	t.Helper()

	require.NoError(t, db.View(func(txn keyvalue.ReadWriter) error {
		// Verify old format partition key exists
		val, err := strconv.ParseUint(partitionID, 10, 64)
		require.NoError(t, err)

		marshaled := make([]byte, 8)
		binary.BigEndian.PutUint64(marshaled, val)
		oldPartitionKey := make([]byte, 0, 2+8+len("/test_key"))
		oldPartitionKey = append(oldPartitionKey, []byte("p/")...)
		oldPartitionKey = append(oldPartitionKey, marshaled...)
		oldPartitionKey = append(oldPartitionKey, []byte("/test_key")...)

		item, err := txn.Get(oldPartitionKey)
		require.NoError(t, err, "old format partition key should exist")

		value, err := item.ValueCopy(nil)
		require.NoError(t, err)
		require.Equal(t, "test_value", string(value))

		// Verify new format partition key does not exist (hash-based)
		hashedPartitionID := getHashedPartitionID(storageName, partitionID)
		newPartitionKey := make([]byte, 0, 2+len(hashedPartitionID)+len("/test_key"))
		newPartitionKey = append(newPartitionKey, []byte("p/")...)
		newPartitionKey = append(newPartitionKey, []byte(hashedPartitionID)...)
		newPartitionKey = append(newPartitionKey, []byte("/test_key")...)

		_, err = txn.Get(newPartitionKey)
		require.ErrorIs(t, err, badger.ErrKeyNotFound, "new format partition key should not exist")

		// Verify partition assignment value is in old format (use unique key per partition)
		assignmentKey := []byte("partition_assignment/test_repo_" + partitionID)
		item, err = txn.Get(assignmentKey)
		require.NoError(t, err)

		assignmentValue, err := item.ValueCopy(nil)
		require.NoError(t, err)
		require.Equal(t, marshaled, assignmentValue, "assignment value should be in old uint64 format")

		// Verify hash mapping does not exist
		hashMappingKey := append(prefixIDMigrationMapping, []byte(hashedPartitionID)...)
		_, err = txn.Get(hashMappingKey)
		require.ErrorIs(t, err, badger.ErrKeyNotFound, "hash mapping should not exist after backward migration")

		return nil
	}))
}
