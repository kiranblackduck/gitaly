package driver_test

import (
	"fmt"
	"math/rand/v2"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	gitalyauth "gitlab.com/gitlab-org/gitaly/v16/auth"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service/commit"
	hookservice "gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service/hook"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service/ref"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service/repository"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/client"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testserver"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
)

func TestStackedOvlManager_UseGitalyClientCalls_Concurrent(t *testing.T) {

	// Initial a gitaly client
	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)
	cfg, repoClient := setupRepositoryService(t)

	// Test parameters
	callRounds := 100
	enableRandomWaitTime := true
	waitTimeMin := 0
	waitTimeMax := 100

	repo, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
		SkipCreationViaService: true,
	})

	defaultCommit := gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch(git.DefaultBranch))
	require.NotNil(t, defaultCommit)

	newCommits := make([]git.ObjectID, callRounds)
	requests := make([]*gitalypb.WriteRefRequest, callRounds)
	expectedRefs := make([]git.Reference, 0)
	for i := 0; i < callRounds; i++ {
		branchName := fmt.Sprintf("feature-%d", i)
		msg := fmt.Sprintf("my message %d", i)
		newCommits[i] = gittest.WriteCommit(t, cfg, repoPath, gittest.WithMessage(msg))

		refName := fmt.Sprintf("refs/heads/%s", branchName)
		requests[i] = &gitalypb.WriteRefRequest{
			Repository: repo,
			Ref:        []byte(refName),
			Revision:   []byte(newCommits[i].String()),
		}

		expectedRefs = append(expectedRefs, git.NewReference(git.ReferenceName(refName), newCommits[i]))

	}
	expectedRefs = append(
		[]git.Reference{
			// the last request, we set HEAD as refs/heads/feature-<callRounds-1>
			git.NewSymbolicReference("HEAD", "refs/heads/main"),
			git.NewReference(git.DefaultRef, defaultCommit)},
		expectedRefs...,
	)

	// Using a sliding window to control batch request on 0 to callRounds-1
	// Send last request so that we know what the HEAD would be
	left := 0
	batch := 4
	for {
		right := left + batch
		if right >= callRounds-1 {
			right = callRounds - 1
		}
		wg := sync.WaitGroup{}
		for i := left; i < right; i++ {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				waitTime := 0
				if enableRandomWaitTime {
					waitTime = rand.IntN(waitTimeMax-waitTimeMin) + waitTimeMin
				}
				time.Sleep(time.Duration(waitTime) * time.Millisecond)
				_, err := repoClient.WriteRef(ctx, requests[i])
				require.NoError(t, err)
			}(i)
		}
		wg.Wait()
		time.Sleep(200 * time.Millisecond)
		if right == callRounds-1 {
			break
		}
		left = left + batch
	}
	_, err := repoClient.WriteRef(ctx, requests[callRounds-1])
	require.NoError(t, err)

	localRepo := localrepo.NewTestRepo(t, cfg, requests[0].GetRepository())
	refs, err := localRepo.GetReferences(ctx)
	require.NoError(t, err)
	defaultBranch, err := localRepo.HeadReference(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, expectedRefs, append([]git.Reference{
		git.NewSymbolicReference("HEAD", defaultBranch),
	}, refs...))

}

func TestStackedOvlManager_UseGitalyClientCalls_Serialized(t *testing.T) {

	// Initial a gitaly client
	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)
	cfg, repoClient := setupRepositoryService(t)

	// Test parameters
	callRounds := 5

	repo, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
		SkipCreationViaService: true,
	})

	defaultCommit := gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch(git.DefaultBranch))
	require.NotNil(t, defaultCommit)

	newCommits := make([]git.ObjectID, callRounds)
	requests := make([]*gitalypb.WriteRefRequest, callRounds)
	expectedRefs := make([]git.Reference, 0)
	for i := 0; i < callRounds; i++ {
		branchName := fmt.Sprintf("feature-%d", i)
		msg := fmt.Sprintf("my message %d", i)
		newCommits[i] = gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch(branchName), gittest.WithMessage(msg))

		refName := fmt.Sprintf("refs/heads/%s", branchName)
		requests[i] = &gitalypb.WriteRefRequest{
			Repository: repo,
			Ref:        []byte("HEAD"),
			Revision:   []byte(refName),
		}

		expectedRefs = append(expectedRefs, git.NewReference(git.ReferenceName(refName), newCommits[i]))

	}
	expectedRefs = append(
		[]git.Reference{
			// the last request, we set HEAD as refs/heads/feature-<callRounds-1>
			git.NewSymbolicReference("HEAD", git.ReferenceName(fmt.Sprintf("refs/heads/feature-%d", callRounds-1))),
			git.NewReference(git.DefaultRef, defaultCommit)},
		expectedRefs...,
	)
	for i := 0; i < callRounds; i++ {
		_, err := repoClient.WriteRef(ctx, requests[i])
		require.NoError(t, err)
	}

	localRepo := localrepo.NewTestRepo(t, cfg, requests[0].GetRepository())
	refs, err := localRepo.GetReferences(ctx)
	require.NoError(t, err)
	defaultBranch, err := localRepo.HeadReference(ctx)
	require.NoError(t, err)
	require.ElementsMatch(t, expectedRefs, append([]git.Reference{
		git.NewSymbolicReference("HEAD", defaultBranch),
	}, refs...))

}

func setupRepositoryService(tb testing.TB, opts ...testserver.GitalyServerOpt) (config.Cfg, gitalypb.RepositoryServiceClient) {
	cfg := testcfg.Build(tb)

	testcfg.BuildGitalyHooks(tb, cfg)
	testcfg.BuildGitalySSH(tb, cfg)

	client, serverSocketPath := runRepositoryService(tb, cfg, opts...)
	cfg.SocketPath = serverSocketPath

	return cfg, client
}

func runRepositoryService(tb testing.TB, cfg config.Cfg, opts ...testserver.GitalyServerOpt) (gitalypb.RepositoryServiceClient, string) {
	serverSocketPath := testserver.RunGitalyServer(tb, cfg, func(srv *grpc.Server, deps *service.Dependencies) {
		gitalypb.RegisterRepositoryServiceServer(srv, repository.NewServer(deps))
		gitalypb.RegisterHookServiceServer(srv, hookservice.NewServer(deps))
		//gitalypb.RegisterRemoteServiceServer(srv, remote.NewServer(deps))
		//gitalypb.RegisterSSHServiceServer(srv, ssh.NewServer(deps))
		gitalypb.RegisterRefServiceServer(srv, ref.NewServer(deps))
		gitalypb.RegisterCommitServiceServer(srv, commit.NewServer(deps))
		//gitalypb.RegisterObjectPoolServiceServer(srv, objectpool.NewServer(deps))
	}, opts...)

	return newRepositoryClient(tb, cfg, serverSocketPath), serverSocketPath
}

func newRepositoryClient(tb testing.TB, cfg config.Cfg, serverSocketPath string) gitalypb.RepositoryServiceClient {
	connOpts := []grpc.DialOption{
		client.UnaryInterceptor(), client.StreamInterceptor(),
	}
	if cfg.Auth.Token != "" {
		connOpts = append(connOpts, grpc.WithPerRPCCredentials(gitalyauth.RPCCredentialsV2(cfg.Auth.Token)))
	}
	conn, err := client.New(testhelper.Context(tb), serverSocketPath, client.WithGrpcOptions(connOpts))
	require.NoError(tb, err)
	tb.Cleanup(func() { require.NoError(tb, conn.Close()) })

	return gitalypb.NewRepositoryServiceClient(conn)
}
