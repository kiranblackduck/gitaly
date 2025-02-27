package remote

import (
	"context"
	"testing"

	"gitlab.com/gitlab-org/gitaly/v17/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v17/internal/gitaly/service"
	"gitlab.com/gitlab-org/gitaly/v17/internal/gitaly/service/repository"
	"gitlab.com/gitlab-org/gitaly/v17/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v17/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v17/internal/testhelper/testserver"
	"gitlab.com/gitlab-org/gitaly/v17/proto/go/gitalypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func TestMain(m *testing.M) {
	testhelper.Run(m)
}

func setupRemoteService(t *testing.T, ctx context.Context, opts ...testserver.GitalyServerOpt) (config.Cfg, gitalypb.RemoteServiceClient) {
	t.Helper()

	cfg := testcfg.Build(t)

	addr := testserver.RunGitalyServer(t, cfg, func(srv *grpc.Server, deps *service.Dependencies) {
		gitalypb.RegisterRemoteServiceServer(srv, NewServer(deps))
		gitalypb.RegisterRepositoryServiceServer(srv, repository.NewServer(deps))
	}, opts...)
	cfg.SocketPath = addr

	client, conn := newRemoteClient(t, addr)
	t.Cleanup(func() { conn.Close() })

	return cfg, client
}

func newRemoteClient(t *testing.T, serverSocketPath string) (gitalypb.RemoteServiceClient, *grpc.ClientConn) {
	t.Helper()

	connOpts := []grpc.DialOption{
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}
	conn, err := grpc.Dial(serverSocketPath, connOpts...)
	if err != nil {
		t.Fatal(err)
	}

	return gitalypb.NewRemoteServiceClient(conn), conn
}
