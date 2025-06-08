package migration

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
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
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

func TestNewLeftoverFileMigration(t *testing.T) {
	// setup node
	logger := testhelper.SharedLogger(t)
	cfg := testcfg.Build(t)
	ctx := testhelper.Context(t)
	cmdFactory := gittest.NewCommandFactory(t, cfg)
	catfileCache := catfile.NewCache(cfg)
	t.Cleanup(catfileCache.Stop)
	localRepoFactory := localrepo.NewFactory(logger, config.NewLocator(cfg), cmdFactory, catfileCache)
	// leftoverFileMigration := NewLeftoverFileMigration(localRepoFactory, DeleteDirectly)
	leftoverFileMigration := NewLeftoverFileMigration(localRepoFactory, MoveToGarbageFolder)
	node := setupNodeForTransaction(t, ctx, cfg, logger, cmdFactory, localRepoFactory, []Migration{leftoverFileMigration})
	t.Cleanup(node.Close)

	// setup repo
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
	err = tx.Commit(ctx)
	require.NoError(t, err)

	applyWAL(t, ctx, setup.repo, node)

	// check all files the left are what we expect them to be
	acttualReftableFileCount := 0
	expectedReftableFileCount := 0
	if testhelper.IsReftableEnabled() {
		expectedReftableFileCount = 2
	}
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
		if !testhelper.IsReftableEnabled() {
			require.Contains(t, setup.filesToStay, path)
			return nil
		}

		if filepath.Dir(path) == filepath.Join(setup.repoPath, "reftable") && filepath.Ext(path) == ".ref" {
			acttualReftableFileCount++
		} else {
			require.Contains(t, setup.filesToStay, path)
		}

		return nil
	})
	require.NoError(t, err)
	require.Equal(t, expectedReftableFileCount, acttualReftableFileCount)
}

type leftoverMigrationSetup struct {
	repoPath    string
	filesToStay []string
	repo        *gitalypb.Repository
}

func setupRepoForLeftoverMigration(t *testing.T, ctx context.Context, cfg config.Cfg) leftoverMigrationSetup {
	t.Helper()

	repo, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
		SkipCreationViaService: true,
	})

	blobNum := 3
	refNum := 4
	filesToStay := make([]string, 0)
	treeEntries := make([]gittest.TreeEntry, 0)

	err := os.WriteFile(filepath.Join(repoPath, "description"), []byte{}, mode.File)
	require.NoError(t, err)

	for i := 0; i < blobNum; i++ {
		blob := gittest.WriteBlob(t, cfg, repoPath, []byte(strconv.Itoa(i)))
		filesToStay = append(filesToStay, filepath.Join(repoPath, "objects", blob.String()[0:2], blob.String()[2:]))
		treeEntries = append(treeEntries, gittest.TreeEntry{Path: fmt.Sprintf("file%d", i), Mode: "100644", OID: blob})

		err := os.WriteFile(filepath.Join(repoPath, "objects", "pack", fmt.Sprintf("pack-%d.keep", i)), []byte{}, mode.File)
		require.NoError(t, err)
	}

	tree := gittest.WriteTree(t, cfg, repoPath, treeEntries)
	filesToStay = append(filesToStay, filepath.Join(repoPath, "objects", tree.String()[0:2], tree.String()[2:]))

	for i := 0; i < refNum; i++ {
		branch := fmt.Sprintf("test%d", i)
		commit := gittest.WriteCommit(t, cfg, repoPath, gittest.WithTree(tree), gittest.WithBranch(branch))
		gittest.WriteRef(t, cfg, repoPath, git.ReferenceName(fmt.Sprintf("refs/heads/%d", i)), commit)

		filesToStay = append(filesToStay, filepath.Join(repoPath, "objects", commit.String()[0:2], commit.String()[2:]))

		if !testhelper.IsReftableEnabled() {
			filesToStay = append(filesToStay, filepath.Join(repoPath, "refs", "heads", branch))
			filesToStay = append(filesToStay, filepath.Join(repoPath, "refs", "heads", fmt.Sprintf("%d", i)))

			err := os.WriteFile(filepath.Join(repoPath, "refs", "heads", fmt.Sprintf("%d.lock", i)), []byte{}, mode.File)
			require.NoError(t, err)
		}

	}
	if testhelper.IsReftableEnabled() {
		filesToStay = append(filesToStay, filepath.Join(repoPath, "refs", "heads"))
		filesToStay = append(filesToStay, filepath.Join(repoPath, "reftable", "tables.list"))
	}

	filesToStay = append(filesToStay, filepath.Join(repoPath, "config"), filepath.Join(repoPath, "HEAD"))

	return leftoverMigrationSetup{
		repoPath:    repoPath,
		filesToStay: filesToStay,
		repo:        repo,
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
