package raft

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/raftmgr"
	partitionlog "gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/log"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/client"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testserver"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
)

const (
	storageOne = "storage-one"
	storageTwo = "storage-two"
)

var partitionKey *gitalypb.RaftPartitionKey

func createRaftReplica(t *testing.T, ctx context.Context, partitionID storage.PartitionID, opts ...raftmgr.OptionFunc) (*raftmgr.Replica, error) {
	metrics := raftmgr.NewMetrics()

	cfg := testcfg.Build(t, testcfg.WithStorages(storageOne))
	cfg.Raft = raftConfigsForTest(t)
	cfg.SocketPath = testserver.RunGitalyServer(t, cfg, func(srv *grpc.Server, deps *service.Dependencies) {
		gitalypb.RegisterRaftServiceServer(srv, NewServer(deps))
	}, testserver.WithDisablePraefect())

	logger := testhelper.NewLogger(t)
	storageName := storageOne
	stagingDir := testhelper.TempDir(t)
	stateDir := testhelper.TempDir(t)
	posTracker := partitionlog.NewPositionTracker()

	dbMgr := setupDB(t, ctx, logger, cfg)
	t.Cleanup(dbMgr.Close)

	db, err := dbMgr.GetDB(storageName)
	require.NoError(t, err)

	logStore, err := raftmgr.NewReplicaLogStore(storageName, partitionID, cfg.Raft, db, stagingDir, stateDir, &raftmgr.MockConsumer{}, posTracker, logger, metrics)
	require.NoError(t, err)

	conns := client.NewPool(client.WithDialOptions(client.UnaryInterceptor(), client.StreamInterceptor()))
	t.Cleanup(func() {
		err := conns.Close()
		require.NoError(t, err)
	})

	raftNode, err := raftmgr.NewNode(cfg, logger, dbMgr, conns)
	require.NoError(t, err)

	raftFactory := raftmgr.DefaultFactoryWithNode(cfg.Raft, raftNode, opts...)
	partitionKey = raftmgr.NewPartitionKey(storageName, partitionID)
	ctx = storage.ContextWithPartitionInfo(ctx, partitionKey, 1, "gitaly.git")
	manager, err := raftFactory(ctx, storageName, logStore, logger, metrics)

	return manager, err
}

func TestRaftReplicaCreation(t *testing.T) {
	t.Parallel()
	ctxOne := testhelper.Context(t)
	replicaOne, err := createRaftReplica(t, ctxOne, 1)
	require.NoError(t, err)
	require.NoError(t, replicaOne.Initialize(ctxOne, 0))
	t.Cleanup(func() {
		err := replicaOne.Close()
		require.NoError(t, err)
	})
	// Wait for the replica to elect itself as leader
	require.Eventually(t, func() bool {
		return replicaOne.AppendedLSN() > 1
	}, 10*time.Second, 5*time.Millisecond, "replica should become leader")

	nodeTwo, cfg, err := createRaftNodeWithStorage(t, storageTwo)
	require.NoError(t, err)

	err = replicaOne.AddNode(ctxOne, cfg.SocketPath, storageTwo)
	if err != nil {
		require.NoError(t, err)
	}

	storageHandle, err := nodeTwo.GetStorage(storageTwo)
	require.NoError(t, err)
	raftEnabledStorage := storageHandle.(*raftmgr.RaftEnabledStorage)
	require.NotNil(t, raftEnabledStorage, "storage should be a RaftEnabledStorage")

	replicaRegistry := raftEnabledStorage.GetReplicaRegistry()
	require.NotNil(t, replicaRegistry, "replica registry should not be nil")

	var replicaTwo raftmgr.RaftReplica
	require.Eventually(t, func() bool {
		replicaTwo, err = replicaRegistry.GetReplica(partitionKey)
		if err != nil {
			return false
		}
		return replicaTwo != nil
	}, 5*time.Minute, 5*time.Millisecond, "replica should be created")

	waitForReplicaLeader := func(t *testing.T, replicaOne, replicaTwo *raftmgr.Replica, timeout time.Duration) {
		require.Eventually(t, func() bool {
			leaderID, err := replicaTwo.GetLeaderID()
			if err != nil {
				return false
			}
			memberID, err := replicaOne.GetMemberID()
			if err != nil {
				return false
			}
			return leaderID == memberID
		}, timeout, 5*time.Millisecond, "replica two should have the same leader as replica one")
	}

	waitForReplicaLeader(t, replicaOne, replicaTwo.(*raftmgr.Replica), 5*time.Minute)
}
