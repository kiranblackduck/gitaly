package blob

import (
	"context"
	"io"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service/setup"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/client"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testserver"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestGetBlob_EOFErrorHandling(t *testing.T) {
	t.Parallel()

	cfg := testcfg.Build(t)
	cfg.SocketPath = testserver.RunGitalyServer(t, cfg, setup.RegisterAll)

	ctx := testhelper.Context(t)
	conn, err := client.New(ctx, cfg.SocketPath)
	require.NoError(t, err)
	defer testhelper.MustClose(t, conn)

	client := gitalypb.NewBlobServiceClient(conn)

	// Test with invalid repository to trigger server-side error
	stream, err := client.GetBlob(ctx, &gitalypb.GetBlobRequest{
		Repository: &gitalypb.Repository{
			StorageName:  cfg.Storages[0].Name,
			RelativePath: "non-existent-repo",
		},
		Oid: "abc123",
	})
	require.NoError(t, err)

	_, err = stream.Recv()
	require.Error(t, err)
	
	// The error should be a proper gRPC error, not io.EOF
	st, ok := status.FromError(err)
	require.True(t, ok, "error should be a gRPC status error")
	require.NotEqual(t, codes.Unknown, st.Code(), "should not be an unknown error code")
	require.NotContains(t, err.Error(), "EOF", "error should not contain EOF")
}

func TestGetBlob_ValidRequest(t *testing.T) {
	t.Parallel()

	cfg := testcfg.Build(t)
	cfg.SocketPath = testserver.RunGitalyServer(t, cfg, setup.RegisterAll)

	ctx := testhelper.Context(t)
	conn, err := client.New(ctx, cfg.SocketPath)
	require.NoError(t, err)
	defer testhelper.MustClose(t, conn)

	client := gitalypb.NewBlobServiceClient(conn)

	repo, repoPath := gittest.CreateRepository(t, ctx, cfg)
	blobID := gittest.WriteBlob(t, cfg, repoPath, []byte("test content"))

	stream, err := client.GetBlob(ctx, &gitalypb.GetBlobRequest{
		Repository: repo,
		Oid:        blobID.String(),
	})
	require.NoError(t, err)

	response, err := stream.Recv()
	require.NoError(t, err)
	require.Equal(t, blobID.String(), response.GetOid())
	require.Equal(t, int64(12), response.GetSize()) // "test content" is 12 bytes
	require.Equal(t, []byte("test content"), response.GetData())

	// Should reach EOF normally
	_, err = stream.Recv()
	require.Equal(t, io.EOF, err)
}