package driver

import (
	"context"
	"fmt"
	"io/fs"
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode/permission"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot/filter"
	logger "gitlab.com/gitlab-org/gitaly/v16/internal/log"
)

// DefaultDriverName is the name of the default snapshot driver.
const DefaultDriverName = "deepclone"

// ModeReadOnlyDirectory is the mode given to directories in read-only snapshots.
// It gives the owner read and execute permissions on directories.
const ModeReadOnlyDirectory fs.FileMode = fs.ModeDir | permission.OwnerRead | permission.OwnerExecute

// SnapshotStatistics contains statistics related to the snapshot creation process.
type SnapshotStatistics struct {
	// creationDuration is the time taken to create the snapshot.
	CreationDuration time.Duration
	// directoryCount is the total number of directories created in the snapshot.
	DirectoryCount int
	// fileCount is the total number of files linked in the snapshot.
	FileCount int
}

// Driver is the interface that snapshot drivers must implement to create directory snapshots.
type Driver interface {
	// Name returns the name of the driver.
	Name() string
	// CheckCompatibility checks if the driver is compatible with the current system.
	// This is called once when the driver is selected to ensure it can function properly.
	CheckCompatibility() error
	// CreateDirectorySnapshot creates a snapshot from originalDirectory to snapshotDirectory
	// using the provided filter and updating the provided statistics.
	CreateDirectorySnapshot(ctx context.Context, originalDirectory, snapshotDirectory string, filter filter.Filter,
		stats *SnapshotStatistics, currentLSN storage.LSN) error
	// Close cleans up the snapshot at the given path. This may involve changing permissions
	// or performing other cleanup operations before removing the snapshot directory.
	Close(snapshotPaths []string) error
	// PathForStageFile returns the path for the staging file within the snapshot directory.
	PathForStageFile(snapshotDirectory string) string
}

// driverRegistry holds all registered snapshot drivers.
var driverRegistry = make(map[string]func(string, logger.Logger) Driver)

// RegisterDriver registers a snapshot driver with the given name.
func RegisterDriver(name string, factory func(string, logger.Logger) Driver) {
	driverRegistry[name] = factory
}

// NewDriver creates a new driver instance by name and performs compatibility checks.
func NewDriver(name string, storageRoot string, logger logger.Logger) (Driver, error) {
	factory, exists := driverRegistry[name]
	if !exists {
		return nil, fmt.Errorf("unknown snapshot driver: %q", name)
	}

	driver := factory(storageRoot, logger)
	if err := driver.CheckCompatibility(); err != nil {
		return nil, fmt.Errorf("driver %q compatibility check failed: %w", name, err)
	}

	return driver, nil
}

// GetRegisteredDrivers returns a list of all registered driver names.
func GetRegisteredDrivers() []string {
	var drivers []string
	for name := range driverRegistry {
		drivers = append(drivers, name)
	}
	return drivers
}

func init() {
	// Register the deepclone driver as the default
	RegisterDriver("deepclone", func(string, logger.Logger) Driver {
		return &DeepCloneDriver{}
	})
}
