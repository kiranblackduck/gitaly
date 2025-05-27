package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/featureflag"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/catfile"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gitcmd"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/housekeeping"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/keyvalue"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/keyvalue/databasemgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
	nodeimpl "gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/node"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/raftmgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/snapshot"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

func TestNewLeftoverFileMigration(t *testing.T) {
	if !testhelper.IsWALEnabled() {
		t.Skip("Test only works when WAL is enabled because leftover file migration need WAL to apply changes.")
	}

	logger := testhelper.SharedLogger(t)
	cfg := testcfg.Build(t)
	ctx := testhelper.Context(t)
	// Enabled LeftoverMigration feature flag.
	ctx = featureflag.ContextWithFeatureFlag(ctx, featureflag.LeftoverMigration, true)
	// Disabled snapshotFilter feature flag.
	ctx = featureflag.ContextWithFeatureFlag(ctx, featureflag.SnapshotFilter, false)

	// Setup node for transaction.
	cmdFactory := gittest.NewCommandFactory(t, cfg)
	catfileCache := catfile.NewCache(cfg)
	t.Cleanup(catfileCache.Stop)
	localRepoFactory := localrepo.NewFactory(logger, config.NewLocator(cfg), cmdFactory, catfileCache)
	leftoverFileMigration := NewLeftoverFileMigration(MoveToGarbageFolder)
	node := setupNodeForTransaction(t, ctx, cfg, logger, cmdFactory, localRepoFactory, []Migration{leftoverFileMigration})
	t.Cleanup(node.Close)

	// Setup repository for leftover migration.
	setup := setupRepoForLeftoverMigration(t, ctx, cfg)

	// manually create transaction
	originalRepo := &gitalypb.Repository{
		StorageName:  setup.repo.GetStorageName(),
		RelativePath: setup.repo.GetRelativePath(),
	}
	if tx := storage.ExtractTransaction(ctx); tx != nil {
		originalRepo = tx.OriginalRepository(originalRepo)
	}
	storageHandle, err := node.GetStorage(setup.repo.GetStorageName())
	require.NoError(t, err)

	tx, err := storageHandle.Begin(ctx, storage.TransactionOptions{
		ReadOnly:     false,
		RelativePath: originalRepo.GetRelativePath(),
	})
	require.NoError(t, err)
	_, err = tx.Commit(ctx)
	require.NoError(t, err)

	// Apply WAL & check the result of migration.
	applyWAL(t, ctx, setup.repo, node)

	// Verify files are moved correctly after migration.
	err = filepath.WalkDir(setup.repoPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}

		if d.IsDir() {
			return nil
		}

		if strings.Contains(path, snapshot.TransactionGarbagePath) {
			relPath, err := filepath.Rel(filepath.Join(setup.repoPath, snapshot.TransactionGarbagePath), path)
			require.NoError(t, err)
			require.Contains(t, setup.filesToRemove, relPath, fmt.Sprintf("%s in the %s",
				path, snapshot.TransactionGarbagePath))
			return nil
		}

		relPath, err := filepath.Rel(setup.repoPath, path)
		require.NoError(t, err)

		require.Contains(t, setup.filesToStay, relPath, fmt.Sprintf("%s in the repo", relPath))

		return nil
	})
	require.NoError(t, err)
}

type leftoverMigrationSetup struct {
	repoPath      string
	filesToStay   map[string]struct{}
	filesToRemove map[string]struct{}
	repo          *gitalypb.Repository
}

func setupRepoForLeftoverMigration(t *testing.T, ctx context.Context, cfg config.Cfg) leftoverMigrationSetup {
	t.Helper()

	repo, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
		SkipCreationViaService: true,
	})
	blobNum := 3
	refNum := 4

	filesToStay := make(map[string]struct{})
	filesToRemove := make(map[string]struct{})
	treeEntries := make([]gittest.TreeEntry, 0)

	for i := 0; i < blobNum; i++ {
		blob := gittest.WriteBlob(t, cfg, repoPath, []byte(strconv.Itoa(i)))
		filesToStay[oidToPath(blob)] = struct{}{}
		treeEntries = append(treeEntries, gittest.TreeEntry{Path: fmt.Sprintf("file%d", i), Mode: "100644", OID: blob})

		// produce some garbage .keep files for leftover migration
		dotKeepPath := filepath.Join("objects", "pack", fmt.Sprintf("pack-%d.keep", i))
		err := os.WriteFile(filepath.Join(repoPath, dotKeepPath), []byte{}, mode.File)
		require.NoError(t, err)
		filesToRemove[dotKeepPath] = struct{}{}
	}

	tree := gittest.WriteTree(t, cfg, repoPath, treeEntries)
	filesToStay[oidToPath(tree)] = struct{}{}

	for i := 0; i < refNum; i++ {
		branch := fmt.Sprintf("test%d", i)
		commit := gittest.WriteCommit(t, cfg, repoPath, gittest.WithTree(tree), gittest.WithBranch(branch))
		gittest.WriteRef(t, cfg, repoPath, git.ReferenceName(fmt.Sprintf("refs/heads/%d", i)), commit)

		filesToStay[oidToPath(commit)] = struct{}{}

		// file based ref backend
		if !testhelper.IsReftableEnabled() {
			filesToStay[filepath.Join("refs", "heads", branch)] = struct{}{}
			filesToStay[filepath.Join("refs", "heads", fmt.Sprintf("%d", i))] = struct{}{}

			// produce some garbage .lock files for leftover migration
			dotLockPath := filepath.Join("refs", "heads", fmt.Sprintf("%d.lock", i))
			err := os.WriteFile(filepath.Join(repoPath, dotLockPath), []byte{}, mode.File)
			require.NoError(t, err)
			filesToRemove[dotLockPath] = struct{}{}
		}

	}
	if testhelper.IsReftableEnabled() {
		reftablePath := filepath.Join(repoPath, "reftable")
		walkErr := filepath.WalkDir(reftablePath, func(path string, d fs.DirEntry, err error) error {
			if d.IsDir() {
				return nil
			}
			relPath, relPathErr := filepath.Rel(repoPath, path)
			require.NoError(t, relPathErr)
			filesToStay[relPath] = struct{}{}
			return nil
		})
		require.NoError(t, walkErr)
	}

	filesToStay["config"] = struct{}{}
	filesToStay["HEAD"] = struct{}{}
	filesToStay[filepath.Join("refs", "heads")] = struct{}{}

	// produce a garbage description file for leftover migration
	err := os.WriteFile(filepath.Join(repoPath, "description"), []byte{}, mode.File)
	require.NoError(t, err)
	filesToRemove["description"] = struct{}{}

	return leftoverMigrationSetup{
		repoPath:      repoPath,
		filesToStay:   filesToStay,
		filesToRemove: filesToRemove,
		repo:          repo,
	}
}

func setupNodeForTransaction(t *testing.T, ctx context.Context, cfg config.Cfg,
	logger log.Logger, cmdFactory gitcmd.CommandFactory,
	localRepoFactory localrepo.Factory, migrations []Migration,
) *nodeimpl.Manager {
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		keyvalue.NewBadgerStore,
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	raftNode, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	raftFactory := raftmgr.DefaultFactoryWithNode(cfg.Raft, raftNode)

	partitionFactoryOptions := []partition.FactoryOption{
		partition.WithCmdFactory(cmdFactory),
		partition.WithRepoFactory(localRepoFactory),
		partition.WithMetrics(partition.NewMetrics(housekeeping.NewMetrics(cfg.Prometheus))),
		partition.WithRaftConfig(cfg.Raft),
		partition.WithRaftFactory(raftFactory),
	}

	node, err := nodeimpl.NewManager(
		cfg.Storages,
		storagemgr.NewFactory(
			logger,
			dbMgr,
			NewFactory(
				partition.NewFactory(partitionFactoryOptions...),
				NewMetrics(),
				migrations,
			),
			config.DefaultMaxInactivePartitions,
			storagemgr.NewMetrics(cfg.Prometheus),
		),
	)
	require.NoError(t, err)
	return node
}

func applyWAL(t *testing.T, ctx context.Context, repo *gitalypb.Repository, node storage.Node) {
	nodeStorage, err := node.GetStorage(repo.GetStorageName())
	require.NoError(t, err)

	// Start a transaction to ensure the WAL is fully applied. This test is still
	// accessing the repository directly in the storage.
	tx, err := nodeStorage.Begin(ctx, storage.TransactionOptions{
		ReadOnly:     true,
		RelativePath: repo.GetRelativePath(),
	})
	require.NoError(t, err)
	defer func() {
		require.NoError(t, tx.Rollback(ctx))
	}()
}

func oidToPath(oid git.ObjectID) string {
	return filepath.Join("objects", oid.String()[0:2], oid.String()[2:])
}
