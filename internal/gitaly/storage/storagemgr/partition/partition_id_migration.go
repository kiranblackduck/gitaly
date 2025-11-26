package partition

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/dgraph-io/badger/v4"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/keyvalue"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/storagemgr"
	"gitlab.com/gitlab-org/gitaly/v18/internal/safe"
)

var (
	// db key to track partition ID format migration
	partitionIDFormatMigrationKey = []byte("partition_id_format_migration_status")
	// db key prefix to track hash ID to uint64 ID mappings
	prefixIDMigrationMapping = []byte("id_migration_hash_mapping/")
	// matches xx/yy/hash (new path for pathToMigrate - full SHA256 hash, 64 hex chars)
	hashPartitionPattern = regexp.MustCompile(`^([a-z0-9]{2})/([a-z0-9]{2})/([a-z0-9]{64})$`)
)

// IDMigrator handles migrations between partition structures and partition ID formats
type IDMigrator struct {
	storageName   string
	partitionsDir string
	db            keyvalue.Store
}

// NewIDMigrator creates a new partition ID migrator instance
func NewIDMigrator(absoluteStateDir, storageName string, db keyvalue.Store) (*IDMigrator, error) {
	partitionsDir, err := getPartitionsDir(absoluteStateDir)
	if err != nil {
		return nil, fmt.Errorf("determining partitions directory: %w", err)
	}

	return &IDMigrator{
		storageName:   storageName,
		partitionsDir: partitionsDir,
		db:            db,
	}, nil
}

// Forward migrates from the old to new partition structure and partition ID format
func (m *IDMigrator) Forward() error {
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
func (m *IDMigrator) Backward() error {
	// First, undo partition structure migration
	if err := m.undoPartitionRestructureMigration(); err != nil {
		return fmt.Errorf("undoing partition restructure: %w", err)
	}

	if err := m.cleanupHashBasedPartitionStructure(); err != nil {
		return fmt.Errorf("cleanup hash-based partition structure: %w", err)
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
func (m *IDMigrator) partitionIDMigration() error {
	// Track all directories that need to be synced
	dirsToSync := make(map[string]struct{})
	// Track hash to partition ID mapping for undo operation as we can not
	// reverse the hash to figure out the original partition ID
	hashToPartitionID := make(map[string]string)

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
		newPartitionID, newWalDir := pathToMigrate(m.storageName, m.partitionsDir, partitionID)

		// Store the mapping for undo operation
		hashToPartitionID[newPartitionID] = partitionID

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

	// Store the hash to partition ID mapping in the DB for undo operation
	if err := m.storeHashMapping(hashToPartitionID); err != nil {
		return fmt.Errorf("store hash mapping: %w", err)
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
func (m *IDMigrator) undoPartitionRestructureMigration() error {
	// Track directories that need to be synced
	dirsToSync := make(map[string]struct{})

	// Load the hash to partition ID mapping from the database
	hashToPartitionID, err := m.loadHashMapping()
	if err != nil {
		return fmt.Errorf("load hash mapping: %w", err)
	}

	err = filepath.Walk(m.partitionsDir, func(path string, info fs.FileInfo, err error) error {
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

		// Check if this is a directory in the new hash-based structure
		matches := hashPartitionPattern.FindStringSubmatch(relPath)
		if len(matches) == 0 {
			return nil // Skip if not matching the expected pattern
		}

		// Extract the hash from the matches
		hash := matches[3]

		// Look up the partition ID from our map
		partitionID, ok := hashToPartitionID[hash]
		if !ok {
			// If we can't find it in the map, skip this directory
			return nil
		}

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
	if err := m.undoBadgerDBKeyMigration(hashToPartitionID); err != nil {
		return fmt.Errorf("undo badger DB key migration: %w", err)
	}

	// Delete the hash mapping from the database
	if err := m.deleteHashMapping(); err != nil {
		return fmt.Errorf("delete hash mapping: %w", err)
	}

	return nil
}

func (m *IDMigrator) updateMigrationInDB() error {
	return m.db.Update(func(txn keyvalue.ReadWriter) error {
		// just set any value as the presence of a key is sufficient
		if err := txn.Set(partitionIDFormatMigrationKey, []byte(nil)); err != nil {
			return fmt.Errorf("set entry: %w", err)
		}

		return nil
	})
}

// CheckMigrationStatus is used to validate whether the entire migration was complete
func (m *IDMigrator) CheckMigrationStatus() (bool, error) {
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

func (m *IDMigrator) deleteMigrationInDB() error {
	return m.db.Update(func(txn keyvalue.ReadWriter) error {
		if err := txn.Delete(partitionIDFormatMigrationKey); err != nil {
			return fmt.Errorf("delete partition ID format migration key: %w", err)
		}

		return nil
	})
}

// migrateBadgerDBKeys migrates all badger DB keys from uint64 to string format
func (m *IDMigrator) migrateBadgerDBKeys() error {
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
			newPartitionID := getHashedPartitionID(m.storageName, strconv.FormatUint(val, 10))

			// Create new key with hashed string format
			newKey := append([]byte(storagemgr.PrefixPartition), append([]byte(newPartitionID), keySuffix...)...)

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
				newPartitionID := getHashedPartitionID(m.storageName, strconv.FormatUint(val, 10))
				newValue := []byte(newPartitionID)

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

// undoBadgerDBKeyMigration reverses the badger DB key migration from hash back to uint64 format
func (m *IDMigrator) undoBadgerDBKeyMigration(hashToPartitionID map[string]string) error {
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

			// Extract the hash from the key
			unprefixedKey := oldKey[2:] // Remove "p/" prefix

			// Find the first '/' to separate hash from the rest
			slashIndex := bytes.IndexByte(unprefixedKey, '/')
			if slashIndex == -1 {
				continue // Skip malformed keys
			}

			hashBytes := unprefixedKey[:slashIndex]
			keySuffix := unprefixedKey[slashIndex:]

			// Look up the partition ID from the hash
			partitionID, ok := hashToPartitionID[string(hashBytes)]
			if !ok {
				continue // Skip if we don't have a mapping for this hash
			}

			// Convert partition ID to uint64
			val, parseErr := strconv.ParseUint(partitionID, 10, 64)
			if parseErr != nil {
				continue // Skip if partition ID is not a valid uint64
			}

			// Create legacy uint64 key
			marshaled := make([]byte, 8)
			binary.BigEndian.PutUint64(marshaled, val)
			newKey := make([]byte, 0, 2+8+len(keySuffix))
			newKey = append(newKey, []byte("p/")...)
			newKey = append(newKey, marshaled...)
			newKey = append(newKey, keySuffix...)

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

			// The value is a hash (64 hex chars)
			hash := string(oldValue)
			if len(hash) != 64 {
				continue // Skip non-hash values
			}

			// Look up the partition ID from the hash
			partitionID, ok := hashToPartitionID[hash]
			if !ok {
				continue // Skip if we don't have a mapping for this hash
			}

			// Convert partition ID to uint64
			val, parseErr := strconv.ParseUint(partitionID, 10, 64)
			if parseErr != nil {
				continue // Skip if partition ID is not a valid uint64
			}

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
		// Now update all assignments after iteration is complete
		for _, assignment := range assignmentsToUpdate {
			if err := txn.Set(assignment.key, assignment.value); err != nil {
				return fmt.Errorf("update assignment value for key %q: %w", assignment.key, err)
			}
		}

		return nil
	})
}

// storeHashMapping stores the hash to partition ID mapping in the database
func (m *IDMigrator) storeHashMapping(hashToPartitionID map[string]string) error {
	return m.db.Update(func(txn keyvalue.ReadWriter) error {
		for hash, partitionID := range hashToPartitionID {
			key := append(prefixIDMigrationMapping, []byte(hash)...)
			if err := txn.Set(key, []byte(partitionID)); err != nil {
				return fmt.Errorf("store hash mapping for %s: %w", hash, err)
			}
		}
		return nil
	})
}

// loadHashMapping loads the hash to partition ID mapping from the database
func (m *IDMigrator) loadHashMapping() (map[string]string, error) {
	hashToPartitionID := make(map[string]string)
	err := m.db.View(func(txn keyvalue.ReadWriter) error {
		iter := txn.NewIterator(keyvalue.IteratorOptions{
			Prefix: prefixIDMigrationMapping,
		})
		defer iter.Close()

		for iter.Rewind(); iter.Valid(); iter.Next() {
			item := iter.Item()
			key := item.Key()

			// Extract hash from key (remove "id_migration_hash_mapping/" prefix)
			hash := string(key[26:])

			value, err := item.ValueCopy(nil)
			if err != nil {
				return fmt.Errorf("copy value for hash %s: %w", hash, err)
			}

			hashToPartitionID[hash] = string(value)
		}

		return nil
	})

	return hashToPartitionID, err
}

// deleteHashMapping removes all hash mapping entries from the database
func (m *IDMigrator) deleteHashMapping() error {
	return m.db.Update(func(txn keyvalue.ReadWriter) error {
		iter := txn.NewIterator(keyvalue.IteratorOptions{
			Prefix: prefixIDMigrationMapping,
		})
		defer iter.Close()

		var keysToDelete [][]byte
		for iter.Rewind(); iter.Valid(); iter.Next() {
			keysToDelete = append(keysToDelete, append([]byte(nil), iter.Item().Key()...))
		}

		for _, key := range keysToDelete {
			if err := txn.Delete(key); err != nil {
				return fmt.Errorf("delete hash mapping key %q: %w", key, err)
			}
		}

		return nil
	})
}

// cleanupHashBasedPartitionStructure removes the hash-based partition structure after undoing the migration
func (m *IDMigrator) cleanupHashBasedPartitionStructure() error {
	// Walk through the new structure and remove directories that match the hash pattern
	dirsToRemove := make(map[string]struct{})
	syncer := safe.NewSyncer()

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

		// Only look at directories
		if !info.IsDir() {
			return nil
		}

		relPath, err := filepath.Rel(m.partitionsDir, path)
		if err != nil {
			return err
		}

		// Look for directories in the hash-based structure format: /xx/yy/hash
		matches := hashPartitionPattern.FindStringSubmatch(relPath)
		if len(matches) > 0 && relPath == matches[0] {
			dirsToRemove[path] = struct{}{}

			// Skip processing this directory's contents
			return filepath.SkipDir
		}

		return nil
	})
	if err != nil {
		return err
	}

	// Now remove all identified directories
	for dir := range dirsToRemove {
		if err := os.RemoveAll(dir); err != nil {
			return fmt.Errorf("failed to remove hash-based directory structure %s: %w", dir, err)
		}

		// Sync immediate parent
		if err := syncer.SyncParent(context.Background(), dir); err != nil {
			return fmt.Errorf("syncing deleted files: %w", err)
		}
	}

	return nil
}

func getHashedPartitionID(storageName, partitionID string) string {
	targetPartitionName := storage.GetRaftPartitionName(storageName, partitionID)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(targetPartitionName)))
}

func pathToMigrate(storageName, partitionsBase, partitionID string) (newPartitionID string, absolutePath string) {
	hash := getHashedPartitionID(storageName, partitionID)
	hashedPath := fmt.Sprintf("%s/%s/%s", hash[:2], hash[2:4], hash)

	return hash,
		filepath.Join(
			partitionsBase,
			hashedPath,
			"wal",
		)
}
