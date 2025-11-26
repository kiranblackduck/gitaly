package raft

//import (
//	"context"
//	"fmt"
//	"os"
//	"testing"
//
//	"github.com/google/uuid"
//	"github.com/stretchr/testify/require"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/config"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/service"
//	hookservice "gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/service/hook"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/service/repository"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/service/smarthttp"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/grpc/client"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/grpc/protoregistry"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/log"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper/testcfg"
//	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper/testserver"
//	"gitlab.com/gitlab-org/gitaly/v18/proto/go/gitalypb"
//	"google.golang.org/grpc"
//)
//
//const TestOliStorageName = "oli-one"
//const TestOliRelativePath = "raft-rel-path"
//
//func init() {
//	_ = os.Setenv("GITALY_TEST_WAL", "True")
//	_ = os.Setenv("GITALY_TEST_RAFT", "True")
//}
//func startRaftGitalyServer(t *testing.T, logger log.Logger, raftServerOpt testserver.GitalyServerOpt) config.Cfg {
//	cfgOpts := []testcfg.Option{
//		testcfg.WithStorages(TestOliStorageName),
//		testcfg.WithBase(config.Cfg{
//			Raft: config.Raft{
//				Enabled:   true,
//				ClusterID: uuid.New().String(),
//			},
//			Transactions: config.Transactions{
//				Enabled:               true,
//				MaxInactivePartitions: 10,
//			},
//		}),
//	}
//	cfg := testcfg.Build(t, cfgOpts...)
//
//	// Create server
//	serverOpts := []testserver.GitalyServerOpt{
//		testserver.WithLogger(logger),
//	}
//
//	// Add Raft middleware if specified
//	if raftServerOpt != nil {
//		serverOpts = append(serverOpts, raftServerOpt)
//	}
//
//	gitalyServer := testserver.StartGitalyServer(t, cfg, func(srv *grpc.Server, deps *service.Dependencies) {
//		gitalypb.RegisterRepositoryServiceServer(srv, repository.NewServer(deps))
//		gitalypb.RegisterHookServiceServer(srv, hookservice.NewServer(deps))
//		gitalypb.RegisterSmartHTTPServiceServer(srv, smarthttp.NewServer(deps))
//	}, serverOpts...)
//	t.Cleanup(gitalyServer.Shutdown)
//	cfg.SocketPath = gitalyServer.Address()
//	return cfg
//}
//
//func Test_proxyUnaryRequest(t *testing.T) {
//	ctx := testhelper.Context(t)
//	logger := testhelper.NewLogger(t)
//
//	// Create main Gitaly server
//	mainServer := startRaftGitalyServer(t, logger, nil)
//	conn, err := client.New(testhelper.Context(t), mainServer.SocketPath)
//	require.NoError(t, err)
//
//	t.Cleanup(func() { require.NoError(t, conn.Close()) })
//
//	repositoryClient := gitalypb.NewRepositoryServiceClient(conn)
//
//	// First create a repository
//	_, err = repositoryClient.CreateRepository(ctx, &gitalypb.CreateRepositoryRequest{
//		Repository: &gitalypb.Repository{
//			StorageName:  TestOliStorageName,
//			RelativePath: TestOliRelativePath,
//		},
//	})
//	require.NoError(t, err)
//
//	// Create a second Gitaly server with a middleware that will use `raftProxy.proxyUnaryRequest(...)`
//	// to proxy the request to the first server above, and then assert that the request was successfully
//	// proxied by inspecting the response.
//	secondServerRaftOpt := testserver.WithRaftProxy(func(node storage.Node) (unary grpc.UnaryServerInterceptor, stream grpc.StreamServerInterceptor) {
//		var raftProxy *RaftProxy
//		raftProxy, _ = NewRaftProxyInterceptor(client.NewPool(), node, logger)
//
//		unary = func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
//			mi, err := protoregistry.GitalyProtoPreregistered.LookupMethod(info.FullMethod)
//			return raftProxy.proxyUnaryRequest(ctx, mi, mainServer.SocketPath, req)
//		}
//		return unary, nil
//	})
//
//	secondServer := startRaftGitalyServer(t, logger, secondServerRaftOpt)
//	secondConn, err := client.New(testhelper.Context(t), secondServer.SocketPath)
//	require.NoError(t, err)
//	t.Cleanup(func() { require.NoError(t, secondConn.Close()) })
//	secondClient := gitalypb.NewRepositoryServiceClient(secondConn)
//
//	infoResponse, err := secondClient.RepositoryInfo(ctx, &gitalypb.RepositoryInfoRequest{
//		Repository: &gitalypb.Repository{
//			StorageName:  TestOliStorageName,
//			RelativePath: TestOliRelativePath,
//		},
//	})
//	require.NoError(t, err)
//	fmt.Printf("Repository %s info retrieved: %s\n", infoResponse.References.String(), infoResponse.String())
//}
