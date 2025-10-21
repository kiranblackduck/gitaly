package tempdir

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

// Dir is a storage-scoped temporary directory.
type Dir struct {
	logger log.Logger
	path   string
}

// Path returns the absolute path of the temporary directory.
func (d Dir) Path() string {
	return d.path
}

// New returns the path of a new temporary directory for the given storage and a cleanup function
// that must be called to remove the directory.
func New(ctx context.Context, storageName string, logger log.Logger, locator storage.Locator) (Dir, func(), error) {
	return NewWithPrefix(ctx, storageName, "repo", logger, locator)
}

// NewWithPrefix returns the path of a new temporary directory for the given storage with a specific
// prefix used to create the temporary directory's name, and a cleanup function that must be called
// to remove the directory.
func NewWithPrefix(ctx context.Context, storageName, prefix string, logger log.Logger, locator storage.Locator) (Dir, func(), error) {
	dir, err := newDirectory(ctx, storageName, prefix, logger, locator)
	if err != nil {
		return Dir{}, nil, err
	}

	cleanup := func() {
		// First try to delete as btrfs subvolume
		cmd := exec.Command("btrfs", "subvolume", "delete", dir.path)
		if err := cmd.Run(); err == nil {
			// Successfully deleted as subvolume
			logger.WithError(err).WithField("temporary_directory", dir.path).ErrorContext(ctx, "failed to cleanup btrfs subvolume  temp dir")
		}
		if err := os.RemoveAll(dir.path); err != nil {
			logger.WithError(err).WithField("temporary_directory", dir.path).ErrorContext(ctx, "failed to cleanup temp dir")
		}
	}

	return dir, cleanup, nil
}

// NewWithoutContext returns a temporary directory for the given storage suitable which is not
// storage scoped. The temporary directory will thus not get cleaned up automatically.
func NewWithoutContext(storageName string, logger log.Logger, locator storage.Locator) (Dir, error) {
	prefix := fmt.Sprintf("%s-repositories.old.%d.", storageName, time.Now().Unix())
	return newDirectory(context.Background(), storageName, prefix, logger, locator)
}
// NewRepository is the same as New, but it returns a *gitalypb.Repository for the created directory
// as well as the bare path as a string, and a cleanup function that must be called to remove the directory.
func NewRepository(ctx context.Context, storageName string, logger log.Logger, locator storage.Locator) (*gitalypb.Repository, Dir, func(), error) {
	storagePath, err := locator.GetStorageByName(ctx, storageName)
	if err != nil {
		return nil, Dir{}, nil, err
	}

	dir, cleanup, err := New(ctx, storageName, logger, locator)
	if err != nil {
		return nil, Dir{}, nil, err
	}

	newRepo := &gitalypb.Repository{StorageName: storageName}
	newRepo.RelativePath, err = filepath.Rel(storagePath, dir.Path())
	if err != nil {
		// Clean up the directory if we fail after creating it
		cleanup()
		return nil, Dir{}, nil, err
	}

	return newRepo, dir, cleanup, nil
}

func newDirectory(ctx context.Context, storageName string, prefix string, logger log.Logger, loc storage.Locator) (Dir, error) {
	root, err := loc.TempDir(storageName)
	if err != nil {
		return Dir{}, fmt.Errorf("temp directory: %w", err)
	}

	if err := os.MkdirAll(root, mode.Directory); err != nil {
		return Dir{}, err
	}

	// Try to create as btrfs subvolume first, fall back to regular directory
	tempDir, err := createTempDirAsBtrfsSubvolume(ctx, root, prefix)
	if err != nil {
		// If btrfs creation fails (not on btrfs, or btrfs not available),
		// fall back to regular directory creation
		tempDir, err = os.MkdirTemp(root, prefix)
		if err != nil {
			return Dir{}, err
		}
	}

	return Dir{
		logger: logger,
		path:   tempDir,
	}, nil
}

// createTempDirAsBtrfsSubvolume creates a temporary directory as a btrfs subvolume.
// It returns an error if btrfs is not available or the operation fails.
func createTempDirAsBtrfsSubvolume(ctx context.Context, root, prefix string) (string, error) {
	// Check if we're on a btrfs filesystem
	cmd := exec.CommandContext(ctx, "stat", "-f", "-c", "%T", root)
	output, err := cmd.Output()
	if err != nil || strings.TrimSpace(string(output)) != "btrfs" {
		return "", fmt.Errorf("not a btrfs filesystem")
	}

	// Generate a unique name similar to os.MkdirTemp
	// Try up to 10000 times to create a unique subvolume
	for i := 0; i < 10000; i++ {
		// Create a name with random suffix
		name := prefix + randomString(10)
		path := filepath.Join(root, name)

		// Try to create the subvolume
		cmd := exec.CommandContext(ctx, "btrfs", "subvolume", "create", path)
		if err := cmd.Run(); err != nil {
			// If it already exists, try again with a new name
			if strings.Contains(err.Error(), "already exists") {
				continue
			}
			return "", fmt.Errorf("create btrfs subvolume: %w", err)
		}

		return path, nil
	}

	return "", fmt.Errorf("could not create unique btrfs subvolume after 10000 attempts")
}

// randomString generates a random string of the given length
func randomString(length int) string {
	const charset = "abcdefghijklmnopqrstuvwxyz0123456789"
	b := make([]byte, length)
	for i := range b {
		b[i] = charset[rand.Intn(len(charset))]
	}
	return string(b)
}