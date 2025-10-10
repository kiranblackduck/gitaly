package raft

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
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
	"google.golang.org/grpc/codes"
)

func TestAddReplica_Success(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		desc        string
		replicaType gitalypb.ReplicaID_ReplicaType
	}{
		{
			desc:        "add voter replica",
			replicaType: gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
		},
		{
			desc:        "add learner replica",
			replicaType: gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			ctx := testhelper.Context(t)

			replicaOne, partitionKey, cfgOne, err := createAndInitializeReplica(t, ctx, storageOne, 1)
			require.NoError(t, err)
			t.Cleanup(func() {
				err := replicaOne.Close()
				require.NoError(t, err)
			})

			require.Eventually(t, func() bool {
				return replicaOne.AppendedLSN() > 1
			}, 10*time.Second, 5*time.Millisecond)

			nodeTwo, cfgTwo, err := createRaftNodeWithStorage(t, storageTwo)
			require.NoError(t, err)

			conn := gittest.DialService(t, ctx, cfgOne)
			client := gitalypb.NewRaftServiceClient(conn)

			resp, err := client.AddReplica(ctx, &gitalypb.AddReplicaRequest{
				PartitionKey:  partitionKey,
				TargetStorage: storageTwo,
				TargetAddress: cfgTwo.SocketPath,
				ReplicaType:   tc.replicaType,
			})

			require.NoError(t, err)
			require.NotNil(t, resp)

			require.NotNil(t, resp.GetNewReplicaId())
			require.Equal(t, storageTwo, resp.GetNewReplicaId().GetStorageName())
			require.Equal(t, tc.replicaType, resp.GetNewReplicaId().GetType())
			require.Equal(t, partitionKey.GetValue(), resp.GetNewReplicaId().GetPartitionKey().GetValue())

			require.Equal(t, tc.replicaType, resp.GetReplicaType())

			require.NotNil(t, resp.GetPartitionInfo())
			require.Len(t, resp.GetPartitionInfo().GetReplicas(), 2)

			storage2, err := nodeTwo.GetStorage(storageTwo)
			require.NoError(t, err)

			raftStorage2 := storage2.(*raftmgr.RaftEnabledStorage)
			routingTable2 := raftStorage2.GetRoutingTable()

			// Wait for routing table to be updated on the target node
			require.Eventually(t, func() bool {
				entry, err := routingTable2.GetEntry(partitionKey)
				if err != nil {
					return false
				}
				if len(entry.Replicas) != 2 {
					return false
				}
				found := slices.ContainsFunc(entry.Replicas, func(replica *gitalypb.ReplicaID) bool {
					return replica.GetStorageName() == storageTwo &&
						replica.GetType() == tc.replicaType
				})
				return found
			}, 10*time.Second, 100*time.Millisecond, "replica should be added to routing table on target node")
		})
	}
}

func TestAddReplica_ValidationErrors(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	partitionKey := raftmgr.NewPartitionKey(storageOne, 1)

	_, cfg, err := createRaftNodeWithStorage(t, storageOne)
	require.NoError(t, err)

	conn := gittest.DialService(t, ctx, cfg)
	client := gitalypb.NewRaftServiceClient(conn)

	testCases := []struct {
		desc          string
		req           *gitalypb.AddReplicaRequest
		expectedCode  codes.Code
		expectedError string
	}{
		{
			desc: "missing partition key",
			req: &gitalypb.AddReplicaRequest{
				TargetStorage: storageTwo,
				TargetAddress: "address",
				ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
			},
			expectedCode:  codes.InvalidArgument,
			expectedError: "partition_key is required",
		},
		{
			desc: "empty partition key value",
			req: &gitalypb.AddReplicaRequest{
				PartitionKey:  &gitalypb.RaftPartitionKey{Value: ""},
				TargetStorage: storageTwo,
				TargetAddress: "address",
				ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
			},
			expectedCode:  codes.InvalidArgument,
			expectedError: "partition_key value is empty",
		},
		{
			desc: "missing target storage",
			req: &gitalypb.AddReplicaRequest{
				PartitionKey:  partitionKey,
				TargetAddress: "address",
				ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
			},
			expectedCode:  codes.InvalidArgument,
			expectedError: "target_storage is required",
		},
		{
			desc: "missing target address",
			req: &gitalypb.AddReplicaRequest{
				PartitionKey:  partitionKey,
				TargetStorage: storageTwo,
				ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
			},
			expectedCode:  codes.InvalidArgument,
			expectedError: "target_address is required",
		},
		{
			desc: "unspecified replica type",
			req: &gitalypb.AddReplicaRequest{
				PartitionKey:  partitionKey,
				TargetStorage: storageTwo,
				TargetAddress: "address",
				ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_UNSPECIFIED,
			},
			expectedCode:  codes.InvalidArgument,
			expectedError: "replica_type must be specified",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			resp, err := client.AddReplica(ctx, tc.req)

			require.Nil(t, resp)
			testhelper.RequireGrpcCode(t, err, tc.expectedCode)
			require.Contains(t, err.Error(), tc.expectedError)
		})
	}
}

func TestAddReplica_PartitionNotFound(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)

	_, cfg, err := createRaftNodeWithStorage(t, storageOne)
	require.NoError(t, err)

	conn := gittest.DialService(t, ctx, cfg)
	client := gitalypb.NewRaftServiceClient(conn)

	nonExistentKey := &gitalypb.RaftPartitionKey{Value: "nonexistent"}

	resp, err := client.AddReplica(ctx, &gitalypb.AddReplicaRequest{
		PartitionKey:  nonExistentKey,
		TargetStorage: storageTwo,
		TargetAddress: "address",
		ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
	})

	require.Nil(t, resp)
	testhelper.RequireGrpcCode(t, err, codes.NotFound)
}

func TestAddReplica_TargetStorageNotFound(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)

	replicaOne, partitionKey, cfgOne, err := createAndInitializeReplica(t, ctx, storageOne, 1)
	require.NoError(t, err)
	t.Cleanup(func() {
		err := replicaOne.Close()
		require.NoError(t, err)
	})

	require.Eventually(t, func() bool {
		return replicaOne.AppendedLSN() > 1
	}, 10*time.Second, 5*time.Millisecond)

	conn := gittest.DialService(t, ctx, cfgOne)
	client := gitalypb.NewRaftServiceClient(conn)

	resp, err := client.AddReplica(ctx, &gitalypb.AddReplicaRequest{
		PartitionKey:  partitionKey,
		TargetStorage: "nonexistent-storage",
		TargetAddress: "address",
		ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
	})

	require.Nil(t, resp)
	testhelper.RequireGrpcCode(t, err, codes.NotFound)
}

func TestAddReplica_MemberAlreadyExists(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)

	replicaOne, partitionKey, cfgOne, err := createAndInitializeReplica(t, ctx, storageOne, 1)
	require.NoError(t, err)
	t.Cleanup(func() {
		err := replicaOne.Close()
		require.NoError(t, err)
	})

	require.Eventually(t, func() bool {
		return replicaOne.AppendedLSN() > 1
	}, 10*time.Second, 5*time.Millisecond)

	_, cfgTwo, err := createRaftNodeWithStorage(t, storageTwo)
	require.NoError(t, err)

	conn := gittest.DialService(t, ctx, cfgOne)
	client := gitalypb.NewRaftServiceClient(conn)

	resp, err := client.AddReplica(ctx, &gitalypb.AddReplicaRequest{
		PartitionKey:  partitionKey,
		TargetStorage: storageTwo,
		TargetAddress: cfgTwo.SocketPath,
		ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
	})
	require.NoError(t, err)
	require.NotNil(t, resp)

	resp2, err := client.AddReplica(ctx, &gitalypb.AddReplicaRequest{
		PartitionKey:  partitionKey,
		TargetStorage: storageTwo,
		TargetAddress: cfgTwo.SocketPath,
		ReplicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
	})

	require.Nil(t, resp2)
	testhelper.RequireGrpcCode(t, err, codes.AlreadyExists)
}

func createAndInitializeReplica(
	t *testing.T,
	ctx context.Context,
	storageName string,
	partitionID storage.PartitionID,
) (*raftmgr.Replica, *gitalypb.RaftPartitionKey, config.Cfg, error) {
	metrics := raftmgr.NewMetrics()

	// Configure node with both storages so AddReplica can validate target storage
	cfg := testcfg.Build(t, testcfg.WithStorages(storageOne, storageTwo))
	cfg.Raft = raftConfigsForTest(t)

	logger := testhelper.SharedLogger(t)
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

	raftFactory := raftmgr.DefaultFactoryWithNode(cfg.Raft, raftNode)
	partitionKey := raftmgr.NewPartitionKey(storageName, partitionID)
	ctx = storage.ContextWithPartitionInfo(ctx, partitionKey, 1, fmt.Sprintf("@hashed/%s.git", partitionKey.GetValue()))
	replica, err := raftFactory(ctx, storageName, logStore, logger, metrics)
	require.NoError(t, err)

	err = replica.Initialize(ctx, 0)
	require.NoError(t, err)

	cfg.SocketPath = testserver.RunGitalyServer(t, cfg, func(srv *grpc.Server, deps *service.Dependencies) {
		deps.Node = raftNode
		gitalypb.RegisterRaftServiceServer(srv, NewServer(deps))
	}, testserver.WithDisablePraefect())

	return replica, partitionKey, cfg, nil
}
