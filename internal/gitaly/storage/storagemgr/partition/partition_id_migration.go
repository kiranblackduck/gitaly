package partition

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/dgraph-io/badger/v4"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/keyvalue"
	"gitlab.com/gitlab-org/gitaly/v18/internal/safe"
)

var (
	// db key to track partition ID format migration
	partitionIDFormatMigrationKey = []byte("partition_id_format_migration_status")
)

// RaftPartitionMigrator handles migrations between partition structures and partition ID formats
type PartitionIDMigrator struct {
	storageName   string
	partitionsDir string
	db            keyvalue.Store
}

// NewPartitionIDMigrator creates a new partition ID migrator instance
func NewPartitionIDMigrator(absoluteStateDir, storageName string, db keyvalue.Store) (*PartitionIDMigrator, error) {
	partitionsDir, err := getPartitionsDir(absoluteStateDir)
	if err != nil {
		return nil, fmt.Errorf("determining partitions directory: %w", err)
	}

	return &PartitionIDMigrator{
		storageName:   storageName,
		partitionsDir: partitionsDir,
		db:            db,
	}, nil
}

// Forward migrates from the old to new partition structure and partition ID format
func (m *PartitionIDMigrator) Forward() error {
	// Then, migrate partition structure for raft replica model
	if err := m.partitionIDMigration(); err != nil {
		if backwardErr := m.Backward(); backwardErr != nil {
			return fmt.Errorf("partition restructure migration failed: %w, and reversion also failed: %w", err, backwardErr)
		}
		return fmt.Errorf("partition restructure migration: %w", err)
	}

	if err := cleanupOldPartitionStructure(m.partitionsDir); err != nil {
		return fmt.Errorf("cleanup old partition structure: %w", err)
	}

	if err := m.updateMigrationInDB(); err != nil {
		return fmt.Errorf("update migration status: %w", err)
	}

	return nil
}

// Backward handles the reverse migration to restore the old structure
// from the new one.
// Note: This assumes that the new structure is correctly set up and working.
func (m *PartitionIDMigrator) Backward() error {
	// First, undo partition structure migration
	if err := m.undoPartitionRestructureMigration(); err != nil {
		return fmt.Errorf("undoing partition restructure: %w", err)
	}

	if err := cleanupNewPartitionStructure(m.partitionsDir); err != nil {
		return fmt.Errorf("cleanup new partition structure: %w", err)
	}

	if err := m.deleteMigrationInDB(); err != nil {
		return fmt.Errorf("delete migration status: %w", err)
	}

	return nil
}

// BEFORE MIGRATION:
//
//	── partitions
//	   ├── 59 # First two chars of hash(partitionID)
//	   │   └── 94  # Next two chars of hash(partitionID)
//	   │       └── 12345 # Numeric partitionID
//	   │           └── wal # Write-ahead log directory
//	   │               ├── 0000000000000001 # Log sequence number
//	   │               │   ├── MANIFEST
//	   │               │   └── RAFT
//	   │               └── 0000000000000002
//	   │                   ├── MANIFEST
//	   │                   └── RAFT
//
// AFTER MIGRATION:
//
//	── partitions
//	   ├── 59
//	   │   └── 94
//	   │       └── 12345
//	   │           └── wal
//	   │               ├── 0000000000000001
//	   │               │   ├── MANIFEST
//	   │               │   └── RAFT
//	   │               └── 0000000000000002
//	   │                   ├── MANIFEST
//	   │                   └── RAFT
//	   └── a8
//	       └── 42
//	            └── testStorage_12345
//	                └── wal
//	                    ├── 0000000000000001
//	                    │   ├── MANIFEST
//	                    │   └── RAFT
//	                    └── 0000000000000002
//	                        ├── MANIFEST
//	                        └── RAFT
//
// partitionIDMigration restructures partitions from the old directory structure
// to correspond to new partition ID format. It also updates the badger DB keys.
func (m *PartitionIDMigrator) partitionIDMigration() error {
	// Track all directories that need to be synced
	dirsToSync := make(map[string]struct{})

	err := filepath.Walk(m.partitionsDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}

		// Skip the base path itself
		if path == m.partitionsDir {
			return nil
		}

		// Get relative path from state directory
		relPath, err := filepath.Rel(m.partitionsDir, path)
		if err != nil {
			return err
		}

		matches := pathPattern.FindStringSubmatch(relPath)
		if len(matches) == 0 {
			// Path doesn't match our pattern, skip it
			return nil
		}
		// It matched, third capture group will be partitionID
		partitionID := matches[3]
		_, newWalDir := pathForMigratedDir(m.storageName, m.partitionsDir, partitionID)

		// Add dir to be synced
		dirsToSync[newWalDir] = struct{}{}

		// For files and directories beyond the /wal level
		// Get components after /wal by removing the matched prefix
		subPath := strings.TrimPrefix(relPath, matches[0])
		// Remove leading separator if present
		subPath = strings.TrimPrefix(subPath, string(os.PathSeparator))
		newPath := filepath.Join(newWalDir, subPath)
		if info.IsDir() {
			if err := os.MkdirAll(newPath, info.Mode().Perm()); err != nil {
				return fmt.Errorf("failed to create directory %s: %w", newPath, err)
			}
		} else if info.Mode().IsRegular() {
			if err := os.Link(path, newPath); err != nil {
				return fmt.Errorf("failed to hardlink file from %s to %s: %w", path, newPath, err)
			}
		}

		return nil
	})
	if err != nil {
		return err
	}

	syncer := safe.NewSyncer()
	for dir := range dirsToSync {
		if err := syncer.SyncRecursive(context.Background(), dir); err != nil {
			return fmt.Errorf("syncing new replica structure: %w", err)
		}
	}

	// Migrate badger DB keys from uint64 to string format
	if err := m.migrateBadgerDBKeys(); err != nil {
		return fmt.Errorf("migrate badger DB keys: %w", err)
	}

	return nil
}

// BEFORE MIGRATION:
//
//	── partitions
//	   └── a8
//	       └── 42
//	           └── testStorage_12345
//	               └── wal
//	                   └── 0000000000000001
//	                       ├── MANIFEST
//	                       └── RAFT
//
// AFTER MIGRATION:
//
//	── partitions
//	   ├── 59
//	   │   └── 94
//	   │       └── 12345
//	   │           └── wal
//	   │               └── 0000000000000001
//	   │                   ├── MANIFEST
//	   │                   └── RAFT
//	   └── a8
//	       └── 42
//	           └── testStorage_12345
//	               └── wal
//	                   └── 0000000000000001
//	                       ├── MANIFEST
//	                       └── RAFT
//
// undoPartitionRestructureMigration reverses the partition migration by creating hardlinks
// from the new structure back to the old structure. This is the opposite of PartitionRestructureMigration.
func (m *PartitionIDMigrator) undoPartitionRestructureMigration() error {
	// Track directories that need to be synced
	dirsToSync := make(map[string]struct{})

	err := filepath.Walk(m.partitionsDir, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return os.MkdirAll(path, info.Mode().Perm())
			}
			return err
		}

		// Skip the base path itself
		if path == m.partitionsDir {
			return nil
		}

		// Get relative path from partitionsDir
		relPath, err := filepath.Rel(m.partitionsDir, path)
		if err != nil {
			return err
		}

		// Check if this is a WAL directory in the new structure
		matches := replicaPartitionPattern.FindStringSubmatch(relPath)
		if len(matches) == 0 {
			return nil // Skip if not matching the expected pattern
		}

		// Extract components from the matches
		partitionID := matches[4]
		oldPartition := storage.ComputePartition(partitionID)
		oldWalPath := filepath.Join(m.partitionsDir, oldPartition)

		// Add the old WAL path to directories to sync
		dirsToSync[oldWalPath] = struct{}{}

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
				// Create hardlink for the file
				if err := os.Link(subPath, oldSubPath); err != nil {
					return fmt.Errorf("failed to create hardlink from %s to %s: %w", subPath, oldSubPath, err)
				}
			}

			return nil
		})
	})
	if err != nil {
		return err
	}

	// Sync all directories at once after all files have been created
	syncer := safe.NewSyncer()
	for dir := range dirsToSync {
		if err := syncer.SyncRecursive(context.Background(), dir); err != nil {
			return fmt.Errorf("syncing old replica structure: %w", err)
		}
	}

	// Undo badger DB key migration
	if err := m.undoBadgerDBKeyMigration(); err != nil {
		return fmt.Errorf("undo badger DB key migration: %w", err)
	}

	return nil
}

func (m *PartitionIDMigrator) updateMigrationInDB() error {
	return m.db.Update(func(txn keyvalue.ReadWriter) error {
		// just set any value as the presence of a key is sufficient
		if err := txn.Set(partitionIDFormatMigrationKey, []byte(nil)); err != nil {
			return fmt.Errorf("set entry: %w", err)
		}

		return nil
	})
}

// CheckMigrationStatus is used to validate whether the entire migration was complete
func (m *PartitionIDMigrator) CheckMigrationStatus() (bool, error) {
	var migrated bool
	err := m.db.View(func(txn keyvalue.ReadWriter) error {
		_, err := txn.Get(partitionIDFormatMigrationKey)
		if err != nil {
			if errors.Is(err, badger.ErrKeyNotFound) {
				migrated = false
				return nil
			}
			return fmt.Errorf("get: %w", err)
		}
		migrated = true
		return nil
	})

	return migrated, err
}

func (m *PartitionIDMigrator) deleteMigrationInDB() error {
	return m.db.Update(func(txn keyvalue.ReadWriter) error {
		if err := txn.Delete(partitionIDFormatMigrationKey); err != nil {
			return fmt.Errorf("delete partition ID format migration key: %w", err)
		}

		return nil
	})
}

// migrateBadgerDBKeys migrates all badger DB keys from uint64 to string format
func (m *PartitionIDMigrator) migrateBadgerDBKeys() error {
	return m.db.Update(func(txn keyvalue.ReadWriter) error {
		// Create iterator to scan all partition-related keys
		iter := txn.NewIterator(keyvalue.IteratorOptions{
			Prefix: []byte("p/"), // PrefixPartition
		})
		defer iter.Close()

		var keysToMigrate []struct {
			oldKey []byte
			newKey []byte
			value  []byte
		}

		for iter.Rewind(); iter.Valid(); iter.Next() {
			item := iter.Item()
			oldKey := item.Key()

			// Extract the partition ID from the old key
			unprefixedKey := oldKey[2:] // Remove "p/" prefix

			// Partition IDs in old format are always 8 bytes
			if len(unprefixedKey) < 8 {
				continue // Skip malformed keys
			}

			partitionIDBytes := unprefixedKey[:8]
			keySuffix := unprefixedKey[8:] // Everything after the 8-byte partition ID

			// Parse as uint64 (old format)
			val := binary.BigEndian.Uint64(partitionIDBytes)
			newPartitionID := storage.GetRaftPartitionName(m.storageName, strconv.FormatUint(val, 10))

			// Create new key with string format
			newKey := append([]byte("p/"), append([]byte(newPartitionID), keySuffix...)...)

			// Get the value
			value, err := item.ValueCopy(nil)
			if err != nil {
				return fmt.Errorf("copy value for key %q: %w", oldKey, err)
			}

			keysToMigrate = append(keysToMigrate, struct {
				oldKey []byte
				newKey []byte
				value  []byte
			}{
				oldKey: append([]byte(nil), oldKey...),
				newKey: newKey,
				value:  value,
			})
		}

		// Migrate the keys
		for _, keyMigration := range keysToMigrate {
			// Set the new key
			if err := txn.Set(keyMigration.newKey, keyMigration.value); err != nil {
				return fmt.Errorf("set new key %q: %w", keyMigration.newKey, err)
			}

			// Delete the old key
			if err := txn.Delete(keyMigration.oldKey); err != nil {
				return fmt.Errorf("delete old key %q: %w", keyMigration.oldKey, err)
			}
		}

		// Also handle partition assignments
		assignmentIter := txn.NewIterator(keyvalue.IteratorOptions{
			Prefix: []byte("partition_assignment/"),
		})
		defer assignmentIter.Close()

		var assignmentsToUpdate []struct {
			key   []byte
			value []byte
		}

		for assignmentIter.Rewind(); assignmentIter.Valid(); assignmentIter.Next() {
			item := assignmentIter.Item()
			key := item.Key()

			oldValue, err := item.ValueCopy(nil)
			if err != nil {
				return fmt.Errorf("copy assignment value for key %q: %w", key, err)
			}

			// If the value is 8 bytes, it's likely the old uint64 format
			if len(oldValue) == 8 {
				val := binary.BigEndian.Uint64(oldValue)
				newPartitionID := storage.GetRaftPartitionName(m.storageName, strconv.FormatUint(val, 10))
				newValue := []byte(newPartitionID) // New string format

				assignmentsToUpdate = append(assignmentsToUpdate, struct {
					key   []byte
					value []byte
				}{
					key:   append([]byte(nil), key...),
					value: newValue,
				})
			}
		}

		// Now update all assignments after iteration is complete
		for _, assignment := range assignmentsToUpdate {
			if err := txn.Set(assignment.key, assignment.value); err != nil {
				return fmt.Errorf("update assignment value for key %q: %w", assignment.key, err)
			}
		}

		return nil
	})
}

// undoBadgerDBKeyMigration reverses the badger DB key migration from string back to uint64 format
func (m *PartitionIDMigrator) undoBadgerDBKeyMigration() error {
	return m.db.Update(func(txn keyvalue.ReadWriter) error {
		// Create iterator to scan all partition-related keys
		iter := txn.NewIterator(keyvalue.IteratorOptions{
			Prefix: []byte("p/"), // PrefixPartition
		})
		defer iter.Close()

		// Collect keys to migrate (can't modify while iterating)
		var keysToMigrate []struct {
			oldKey []byte
			newKey []byte
			value  []byte
		}

		for iter.Rewind(); iter.Valid(); iter.Next() {
			item := iter.Item()
			oldKey := item.Key()

			// Extract the partition ID from the key
			unprefixedKey := oldKey[2:] // Remove "p/" prefix

			// Find the first '/' to separate partition ID from the rest
			slashIndex := bytes.IndexByte(unprefixedKey, '/')
			if slashIndex == -1 {
				continue // Skip malformed keys
			}

			partitionIDBytes := unprefixedKey[:slashIndex]
			keySuffix := unprefixedKey[slashIndex:]

			// Try to parse as string (new format) and convert back to uint64
			partitionIDStr := string(partitionIDBytes)

			// Extract numeric part from storage_name_partitionID format
			prefix := m.storageName + "_"
			if strings.HasPrefix(partitionIDStr, prefix) {
				numericPart := strings.TrimPrefix(partitionIDStr, prefix)
				if val, parseErr := strconv.ParseUint(numericPart, 10, 64); parseErr == nil {
					// Create legacy uint64 key
					marshaled := make([]byte, 8) // binary.Size(uint64(0))
					binary.BigEndian.PutUint64(marshaled, val)
					newKey := append([]byte("p/"), append(marshaled, keySuffix...)...)

					// Get the value
					value, err := item.ValueCopy(nil)
					if err != nil {
						return fmt.Errorf("copy value for key %q: %w", oldKey, err)
					}

					keysToMigrate = append(keysToMigrate, struct {
						oldKey []byte
						newKey []byte
						value  []byte
					}{
						oldKey: append([]byte(nil), oldKey...),
						newKey: newKey,
						value:  value,
					})
				}
			}
		}
		// Migrate the keys
		for _, keyMigration := range keysToMigrate {
			// Set the new key
			if err := txn.Set(keyMigration.newKey, keyMigration.value); err != nil {
				return fmt.Errorf("set legacy key %q: %w", keyMigration.newKey, err)
			}

			// Delete the old key
			if err := txn.Delete(keyMigration.oldKey); err != nil {
				return fmt.Errorf("delete new key %q: %w", keyMigration.oldKey, err)
			}
		}

		// Reverse migrate partition assignment values from string back to uint64 format
		assignmentIter := txn.NewIterator(keyvalue.IteratorOptions{
			Prefix: []byte("partition_assignment/"),
		})
		defer assignmentIter.Close()

		var assignmentsToUpdate []struct {
			key   []byte
			value []byte
		}

		for assignmentIter.Rewind(); assignmentIter.Valid(); assignmentIter.Next() {
			item := assignmentIter.Item()
			key := item.Key()

			oldValue, err := item.ValueCopy(nil)
			if err != nil {
				return fmt.Errorf("copy assignment value for key %q: %w", key, err)
			}

			// Try to parse the value as a string partition ID and convert back to uint64
			partitionIDStr := string(oldValue)

			// Extract numeric part from storage_name_partitionID format
			prefix := m.storageName + "_"
			if strings.HasPrefix(partitionIDStr, prefix) {
				numericPart := strings.TrimPrefix(partitionIDStr, prefix)
				if val, parseErr := strconv.ParseUint(numericPart, 10, 64); parseErr == nil {
					// Convert back to uint64 binary format
					marshaled := make([]byte, 8)
					binary.BigEndian.PutUint64(marshaled, val)

					assignmentsToUpdate = append(assignmentsToUpdate, struct {
						key   []byte
						value []byte
					}{
						key:   append([]byte(nil), key...),
						value: marshaled,
					})
				}
			}
		}
		// Now update all assignments after iteration is complete
		for _, assignment := range assignmentsToUpdate {
			if err := txn.Set(assignment.key, assignment.value); err != nil {
				return fmt.Errorf("update assignment value for key %q: %w", assignment.key, err)
			}
		}

		return nil
	})
}
