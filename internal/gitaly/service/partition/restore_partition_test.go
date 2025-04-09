package partition_test

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/backup"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testserver"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

func TestRestorePartition(t *testing.T) {
	if testhelper.IsPraefectEnabled() {
		t.Skip(`Praefect currently doesn't support routing the PARTITION scoped RPC messages.`)
	}

	type setupData struct {
		cfg         config.Cfg
		ptnClient   gitalypb.PartitionServiceClient
		repoClient  gitalypb.RepositoryServiceClient
		storageName string
		partitionID string
		backupRoot  string
		backupSink  *backup.Sink
	}

	for _, tc := range []struct {
		desc        string
		setup       func(t *testing.T, ctx context.Context) setupData
		prepareRepo func(t *testing.T, ctx context.Context, data setupData) *gitalypb.Repository
		expectedErr error
	}{
		{
			desc: "success",
			setup: func(t *testing.T, ctx context.Context) setupData {
				backupRoot := testhelper.TempDir(t)
				backupSink, err := backup.ResolveSink(ctx, backupRoot)
				require.NoError(t, err)

				cfg, ptnClient, repoClient := setupServices(t,
					testserver.WithBackupSink(backupSink),
				)

				return setupData{
					cfg:         cfg,
					ptnClient:   ptnClient,
					repoClient:  repoClient,
					storageName: "default",
					partitionID: "2",
					backupRoot:  backupRoot,
					backupSink:  backupSink,
				}
			},
			prepareRepo: func(t *testing.T, ctx context.Context, data setupData) *gitalypb.Repository {
				// Create a repository and back it up
				repo, repoPath := gittest.CreateRepository(t, ctx, data.cfg, gittest.CreateRepositoryConfig{})
				gittest.WriteCommit(t, data.cfg, repoPath, gittest.WithBranch("main"), gittest.WithMessage("initial commit"))

				_, err := data.ptnClient.BackupPartition(ctx, &gitalypb.BackupPartitionRequest{
					StorageName: data.storageName,
					PartitionId: data.partitionID,
				})

				if !testhelper.IsWALEnabled() {
					testhelper.RequireGrpcError(t, structerr.NewInternal("backup partition: transaction not initialized"), err)
					return nil
				} else {
					require.NoError(t, err)
				}

				// Delete the repository to simulate a restore scenario
				require.NoError(t, os.RemoveAll(repoPath))

				return repo
			},
		},
		{
			desc: "invalid storage",
			setup: func(t *testing.T, ctx context.Context) setupData {
				backupRoot := testhelper.TempDir(t)
				backupSink, err := backup.ResolveSink(ctx, backupRoot)
				require.NoError(t, err)

				cfg, ptnClient, repoClient := setupServices(t,
					testserver.WithBackupSink(backupSink),
				)

				return setupData{
					cfg:         cfg,
					ptnClient:   ptnClient,
					repoClient:  repoClient,
					storageName: "non-existent",
					partitionID: "2",
					backupRoot:  backupRoot,
					backupSink:  backupSink,
				}
			},
			prepareRepo: func(t *testing.T, ctx context.Context, data setupData) *gitalypb.Repository {
				return &gitalypb.Repository{
					StorageName:  "non-existent",
					RelativePath: "some/path",
				}
			},
			expectedErr: testhelper.WithInterceptedMetadata(
				structerr.NewInvalidArgument("get storage: storage name not found"), "storage_name", "non-existent",
			),
		},
		{
			desc: "no backup sink",
			setup: func(t *testing.T, ctx context.Context) setupData {
				cfg, ptnClient, repoClient := setupServices(t)

				return setupData{
					cfg:         cfg,
					ptnClient:   ptnClient,
					repoClient:  repoClient,
					storageName: "default",
					partitionID: "2",
				}
			},
			prepareRepo: func(t *testing.T, ctx context.Context, data setupData) *gitalypb.Repository {
				return &gitalypb.Repository{
					StorageName:  "default",
					RelativePath: "some/path",
				}
			},
			expectedErr: structerr.NewFailedPrecondition("restore partition: server-side backups are not configured"),
		},
		{
			desc: "backup does not exist",
			setup: func(t *testing.T, ctx context.Context) setupData {
				backupRoot := testhelper.TempDir(t)
				backupSink, err := backup.ResolveSink(ctx, backupRoot)
				require.NoError(t, err)

				cfg, ptnClient, repoClient := setupServices(t,
					testserver.WithBackupSink(backupSink),
				)

				return setupData{
					cfg:         cfg,
					ptnClient:   ptnClient,
					repoClient:  repoClient,
					storageName: "default",
					partitionID: "2",
					backupRoot:  backupRoot,
					backupSink:  backupSink,
				}
			},
			prepareRepo: func(t *testing.T, ctx context.Context, data setupData) *gitalypb.Repository {
				return &gitalypb.Repository{
					StorageName:  "default",
					RelativePath: "some/path",
				}
			},
			expectedErr: structerr.NewInternal(`get backup entry: get backup manifest reader: sink: new reader for "partition-manifests/default/2.json": doesn't exist`),
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			ctx := testhelper.Context(t)
			data := tc.setup(t, ctx)
			repo := tc.prepareRepo(t, ctx, data)
			repoPath := filepath.Join(data.cfg.Storages[0].Path, repo.GetRelativePath())

			// Verify the repository does not exists before restore
			if testhelper.IsWALEnabled() {
				require.NoDirExists(t, repoPath)
			}

			resp, err := data.ptnClient.RestorePartition(ctx, &gitalypb.RestorePartitionRequest{
				StorageName: data.storageName,
				PartitionId: data.partitionID,
				Repository:  repo,
			})

			// The test relies on the interceptor being configured in the test server. If WAL is not enabled, the interceptor won't be configured,
			// and as a result the transaction won't be initialized.
			if !testhelper.IsWALEnabled() &&
				(tc.expectedErr == nil || tc.expectedErr.Error() != structerr.NewFailedPrecondition("restore partition: server-side backups are not configured").Error()) {
				tc.expectedErr = structerr.NewInternal("restore partition: transaction not initialized")
			}
			if tc.expectedErr != nil {
				testhelper.RequireGrpcError(t, tc.expectedErr, err)
				return
			}

			require.NoError(t, err)
			testhelper.ProtoEqual(t, &gitalypb.RestorePartitionResponse{}, resp)

			// Verify the repository exists after restore
			require.DirExists(t, repoPath)

			// Verify the repository is functional by checking for the main branch
			mainExists := gittest.ResolveRevision(t, data.cfg, repoPath, "refs/heads/main") != ""
			require.True(t, mainExists, "main branch should exist after restore")
		})
	}
}
