package gittest

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/config"
)

func CleanUpOverlayFsSnapshotLowerDir(tb testing.TB, cfg config.Cfg, relativePath string, opts *CreateRepositoryConfig) {
	// TODO verlayfs hack: remove test repos's "stacked-overlayfs"
	// In some test case, we didn't use any grpc to create content, so the base and sealed layer won't record it.
	// So verlayfs snapshot see it as empty.
	// We can manually delete the base and sealed layers, so that the snapshot driver will rebuild them based on
	// up-to-date data
	storage := cfg.Storages[0]
	require.Greater(tb, len(cfg.Storages), 0, "Storage should be at least 1")
	if opts != nil && (opts.Storage != config.Storage{}) {
		storage = opts.Storage
	}
	require.NoError(tb, os.RemoveAll(filepath.Join(storage.Path, "stacked-overlayfs", relativePath)))
}
