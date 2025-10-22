package reftable

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/catfile"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/keyvalue"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/keyvalue/databasemgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/node"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/protoregistry"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

type mockServerStream struct {
	grpc.ServerStream
	context func() context.Context
	recvMsg func(any) error
}

func (ss mockServerStream) Context() context.Context {
	return ss.context()
}

func (ss mockServerStream) RecvMsg(m any) error {
	return ss.recvMsg(m)
}

func TestReftableRecoveryMiddleware(t *testing.T) {
	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)
	logger := testhelper.SharedLogger(t)

	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		keyvalue.NewBadgerStore,
		helper.NewTimerTickerFactory(time.Minute),
		logger,
	)
	require.NoError(t, err)
	defer dbMgr.Close()

	catfileCache := catfile.NewCache(cfg)
	t.Cleanup(catfileCache.Stop)

	cmdFactory := gittest.NewCommandFactory(t, cfg)
	localRepoFactory := localrepo.NewFactory(logger, config.NewLocator(cfg), cmdFactory, catfileCache)

	partitionFactoryOptions := []partition.FactoryOption{
		partition.WithCmdFactory(cmdFactory),
		partition.WithRepoFactory(localRepoFactory),
		partition.WithMetrics(partition.NewMetrics(nil)),
		partition.WithRaftConfig(cfg.Raft),
	}

	partitionFactory := partition.NewFactory(partitionFactoryOptions...)

	ptnMgr, err := node.NewManager(cfg.Storages, storagemgr.NewFactory(
		logger, dbMgr, partitionFactory, config.DefaultMaxInactivePartitions, storagemgr.NewMetrics(cfg.Prometheus),
	))
	require.NoError(t, err)
	defer ptnMgr.Close()

	mw := NewRecoveryMiddleware(protoregistry.GitalyProtoPreregistered, ptnMgr, config.NewLocator(cfg), localRepoFactory)

	t.Run("unary interceptor", func(t *testing.T) {
		repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
			SkipCreationViaService: true,
		})
		gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch("master"))

		tReq := &gitalypb.CreateRepositoryRequest{
			Repository: &gitalypb.Repository{
				StorageName:  repoProto.GetStorageName(),
				RelativePath: repoProto.GetRelativePath(),
			},
		}
		tResp := &gitalypb.CreateRepositoryResponse{}

		resp, err := mw.UnaryServerInterceptor()(
			ctx,
			tReq,
			&grpc.UnaryServerInfo{FullMethod: gitalypb.RepositoryService_CreateRepository_FullMethodName},
			func(ctx context.Context, req any) (any, error) {
				require.Equal(t, tReq, req)
				return tResp, nil
			},
		)
		require.NoError(t, err)
		require.Equal(t, tResp, resp)

		repo := localrepo.NewTestRepo(t, cfg, repoProto)
		backend, err := repo.ReferenceBackend(ctx)
		require.NoError(t, err)
		require.Equal(t, git.ReferenceBackendFiles.Name, backend.Name)
	})

	t.Run("stream interceptor", func(t *testing.T) {
		repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
			SkipCreationViaService: true,
		})
		gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch("master"))

		tReq := &gitalypb.CreateRepositoryFromBundleRequest{
			Repository: &gitalypb.Repository{
				StorageName:  repoProto.GetStorageName(),
				RelativePath: repoProto.GetRelativePath(),
			},
		}

		err := mw.StreamServerInterceptor()(
			nil,
			mockServerStream{
				context: func() context.Context { return ctx },
				recvMsg: func(m any) error {
					marshaled, err := proto.Marshal(tReq)
					require.NoError(t, err)

					return proto.Unmarshal(marshaled, m.(proto.Message))
				},
			},
			&grpc.StreamServerInfo{FullMethod: gitalypb.RepositoryService_CreateRepositoryFromBundle_FullMethodName},
			func(srv any, stream grpc.ServerStream) error {
				req := proto.Clone(tReq)
				proto.Reset(req)

				require.Equal(t, stream.RecvMsg(req), nil)
				testhelper.ProtoEqual(t, tReq, req)
				return nil
			},
		)
		require.NoError(t, err)

		repo := localrepo.NewTestRepo(t, cfg, repoProto)
		backend, err := repo.ReferenceBackend(ctx)
		require.NoError(t, err)
		require.Equal(t, git.ReferenceBackendFiles.Name, backend.Name)
	})
}
