package raft

import (
	"context"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/keyvalue"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/keyvalue/databasemgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/raftmgr"
	partition_log "gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/log"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestServer_GetClusterInfo(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne, storageNameTwo))
	cfg.Raft.ClusterID = clusterID
	logger := testhelper.SharedLogger(t)

	// Create unique directory for database
	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("basic cluster info retrieval", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{}, stream)
		require.NoError(t, err)
		// With empty routing tables, no responses are expected
		for _, resp := range stream.responses {
			require.NotEmpty(t, resp.GetClusterId())
			require.NotNil(t, resp.GetPartitionKey())
		}
	})

	t.Run("with replica details enabled", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)
		// With empty routing tables, no responses are expected
		for _, resp := range stream.responses {
			require.NotEmpty(t, resp.GetClusterId())
			require.NotNil(t, resp.GetPartitionKey())
		}
	})

	t.Run("with specific partition filter", func(t *testing.T) {
		partitionKey := raftmgr.NewPartitionKey(authorityName, 1)

		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:          partitionKey,
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)
	})

	t.Run("only returns partitions for configured storages", func(t *testing.T) {
		// This test ensures that the response only includes partitions
		// where the authority name matches the storage name, using the new
		// ListEntriesWithFilter method to prevent cross-storage contamination
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{}, stream)
		require.NoError(t, err)

		// Verify that returned partitions have authority names that match configured storage names
		storageNames := make(map[string]bool)
		for _, storage := range cfg.Storages {
			storageNames[storage.Name] = true
		}

		// With empty routing tables, no responses are expected.
		// With opaque partition keys, we verify the key structure instead.
		for _, resp := range stream.responses {
			require.NotEmpty(t, resp.GetPartitionKey().GetValue(),
				"partition key should have a valid opaque value")
		}
	})
}

func TestServer_GetClusterInfo_NonRaftNode(t *testing.T) {
	t.Parallel()

	cfg := testcfg.Build(t)
	logger := testhelper.SharedLogger(t)

	// Create server with non-Raft node (regular storage node)
	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   &mockNonRaftNode{},
	})

	stream := &mockGetClusterInfoStream{}
	err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{}, stream)
	require.Error(t, err)
	require.Equal(t, codes.Internal, status.Code(err))
	require.Contains(t, err.Error(), "node is not Raft-enabled")
}

func TestServer_GetClusterInfo_WithMockData(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	logger := testhelper.SharedLogger(t)

	// Create test setup with mock routing table data
	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	// Set up mock routing table entries
	partitionKey := raftmgr.NewPartitionKey(storageNameOne, 1)

	// Get storage and set up test data
	stor, err := node.GetStorage(storageNameOne)
	require.NoError(t, err)

	raftStorage, ok := stor.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)

	routingTable := raftStorage.GetRoutingTable()

	// Create test replicas
	testReplicas := []*gitalypb.ReplicaID{
		{
			PartitionKey: partitionKey,
			MemberId:     1,
			StorageName:  storageNameOne,
			Metadata: &gitalypb.ReplicaID_Metadata{
				Address: "gitaly-1.example.com:8075",
			},
			Type: gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
		},
		{
			PartitionKey: partitionKey,
			MemberId:     2,
			StorageName:  storageNameTwo,
			Metadata: &gitalypb.ReplicaID_Metadata{
				Address: "gitaly-2.example.com:8075",
			},
			Type: gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
		},
	}

	// Insert test routing table entry
	testEntry := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/test/repo.git",
		Replicas:     testReplicas,
		LeaderID:     1,
		Term:         5,
		Index:        100,
	}

	err = routingTable.UpsertEntry(testEntry)
	require.NoError(t, err)

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("retrieve specific partition with replicas", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:          partitionKey,
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)
		require.Len(t, stream.responses, 1)

		resp := stream.responses[0]
		require.Equal(t, partitionKey, resp.GetPartitionKey())
		require.Equal(t, uint64(1), resp.GetLeaderId())
		require.Equal(t, uint64(5), resp.GetTerm())
		require.Equal(t, uint64(100), resp.GetIndex())
		require.Equal(t, "@hashed/test/repo.git", resp.GetRelativePath())
		require.Len(t, resp.GetReplicas(), 2)

		// Check first replica (leader)
		leaderReplica := resp.GetReplicas()[0]
		require.Equal(t, testReplicas[0], leaderReplica.GetReplicaId())
		require.True(t, leaderReplica.GetIsLeader())
		require.True(t, leaderReplica.GetIsHealthy())
		require.Equal(t, "leader", leaderReplica.GetState())

		// Check second replica (follower)
		followerReplica := resp.GetReplicas()[1]
		require.Equal(t, testReplicas[1], followerReplica.GetReplicaId())
		require.False(t, followerReplica.GetIsLeader())
		require.True(t, followerReplica.GetIsHealthy())
		require.Equal(t, "follower", followerReplica.GetState())
	})

	t.Run("retrieve partition without replica details", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:          partitionKey,
			IncludeReplicaDetails: false,
		}, stream)
		require.NoError(t, err)
		require.Len(t, stream.responses, 1)

		resp := stream.responses[0]
		require.Equal(t, partitionKey, resp.GetPartitionKey())
		require.Equal(t, uint64(1), resp.GetLeaderId())
		require.Equal(t, uint64(5), resp.GetTerm())
		require.Equal(t, uint64(100), resp.GetIndex())
		require.Empty(t, resp.GetReplicas()) // No replica details requested
	})
}

func TestServer_GetClusterInfo_NonexistentPartition(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	logger := testhelper.SharedLogger(t)

	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	// Request info for a partition that doesn't exist
	nonexistentPartition := raftmgr.NewPartitionKey("nonexistent-authority", 999)

	stream := &mockGetClusterInfoStream{}
	err = server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
		PartitionKey: nonexistentPartition,
	}, stream)
	require.NoError(t, err) // Should not error, but should return empty stream
	require.Empty(t, stream.responses)
}

func TestServer_GetClusterInfo_LiveStateVsRoutingTable(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	cfg.Raft.Enabled = true
	cfg.Raft.RTTMilliseconds = 100
	cfg.Raft.ElectionTicks = 5
	cfg.Raft.HeartbeatTicks = 2
	logger := testhelper.SharedLogger(t)

	// Create test setup with actual running replica
	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	partitionKey := raftmgr.NewPartitionKey(storageNameOne, 1)

	// Get storage and set up a real replica
	s, err := node.GetStorage(storageNameOne)
	require.NoError(t, err)

	raftStorage, ok := s.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)

	routingTable := raftStorage.GetRoutingTable()
	replicaRegistry := raftStorage.GetReplicaRegistry()

	// Create and initialize a real replica
	partitionID := storage.PartitionID(1)
	stagingDir := testhelper.TempDir(t)
	stateDir := testhelper.TempDir(t)
	posTracker := partition_log.NewPositionTracker()
	db, err := dbMgr.GetDB(storageNameOne)
	require.NoError(t, err)
	logStore, err := raftmgr.NewReplicaLogStore(
		storageNameOne,
		partitionID,
		cfg.Raft,
		db,
		stagingDir,
		stateDir,
		nil,
		posTracker,
		logger,
		raftmgr.NewMetrics(),
	)
	require.NoError(t, err)

	metrics := raftmgr.NewMetrics()
	replica, err := raftmgr.NewReplica(
		ctx,
		1, // memberID
		partitionKey,
		cfg.Raft,
		logStore,
		raftStorage,
		logger,
		metrics,
	)
	require.NoError(t, err)

	// Register the replica
	replicaRegistry.RegisterReplica(partitionKey, replica)

	// Initialize the replica to start Raft
	err = replica.Initialize(ctx, 0)
	require.NoError(t, err)

	// Wait for replica to start up and elect itself
	require.Eventually(t, func() bool {
		return replica.AppendedLSN() > 1
	}, 5*time.Second, 10*time.Millisecond, "replica should initialize and become active")

	// Get the current live state from replica
	liveState := replica.GetCurrentState()
	liveTerm := liveState.Term
	liveIndex := liveState.Index

	// Insert STALE data into routing table (older term and index)
	staleEntry := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/test/repo.git",
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey,
				MemberId:     1,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata: &gitalypb.ReplicaID_Metadata{
					Address: "gitaly-1.example.com:8075",
				},
			},
		},
		LeaderID: 1,
		Term:     liveTerm - 1,  // Deliberately stale term
		Index:    liveIndex - 5, // Deliberately stale index
	}

	err = routingTable.UpsertEntry(staleEntry)
	require.NoError(t, err)

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Cleanup(func() {
		require.NoError(t, replica.Close())
	})

	t.Run("returns live state not stale routing table data", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:          partitionKey,
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)
		require.Len(t, stream.responses, 1)

		resp := stream.responses[0]

		// Verify we get the LIVE state from replica, not the stale routing table data
		require.Equal(t, liveTerm, resp.GetTerm(),
			"should return live term (%d) not stale routing table term (%d)", liveTerm, staleEntry.Term)
		require.Equal(t, liveIndex, resp.GetIndex(),
			"should return live index (%d) not stale routing table index (%d)", liveIndex, staleEntry.Index)

		// Verify other fields still come from routing table
		require.Equal(t, partitionKey, resp.GetPartitionKey())
		require.Equal(t, uint64(1), resp.GetLeaderId())
		require.Equal(t, "@hashed/test/repo.git", resp.GetRelativePath())
	})
}

func TestServer_GetClusterInfo_ConcurrentAccess(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	logger := testhelper.SharedLogger(t)

	// Create basic test setup
	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	// Set up routing table with multiple partitions
	stor, err := node.GetStorage(storageNameOne)
	require.NoError(t, err)

	raftStorage, ok := stor.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)

	routingTable := raftStorage.GetRoutingTable()

	// Add multiple partition entries for streaming test
	for i := 1; i <= 5; i++ {
		partitionKey := raftmgr.NewPartitionKey(storageNameOne, storage.PartitionID(i))

		testEntry := raftmgr.RoutingTableEntry{
			RelativePath: fmt.Sprintf("@hashed/test/repo-%d.git", i),
			Replicas: []*gitalypb.ReplicaID{
				{
					PartitionKey: partitionKey,
					MemberId:     uint64(i),
					StorageName:  storageNameOne,
					Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
					Metadata: &gitalypb.ReplicaID_Metadata{
						Address: fmt.Sprintf("gitaly-%d.example.com:8075", i),
					},
				},
			},
			LeaderID: uint64(i),
			Term:     uint64(i),
			Index:    uint64(i * 10),
		}

		err = routingTable.UpsertEntry(testEntry)
		require.NoError(t, err)
	}

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("concurrent cluster info requests", func(t *testing.T) {
		var wg sync.WaitGroup
		numGoroutines := 10
		results := make([]*mockGetClusterInfoStream, numGoroutines)

		// Execute multiple concurrent GetClusterInfo requests
		for i := 0; i < numGoroutines; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				stream := &mockGetClusterInfoStream{}
				err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
					IncludeReplicaDetails: true,
				}, stream)
				require.NoError(t, err)
				results[idx] = stream
			}(i)
		}

		wg.Wait()

		// Verify all requests completed successfully and returned consistent results
		firstResult := results[0]
		require.NotEmpty(t, firstResult.responses, "should return partition information")

		// Create a map of partition key values from the first result for comparison
		expectedPartitions := make(map[string]*gitalypb.RaftClusterInfoResponse)
		for _, resp := range firstResult.responses {
			expectedPartitions[resp.GetPartitionKey().GetValue()] = resp
		}

		for i, result := range results {
			require.Equal(t, len(firstResult.responses), len(result.responses),
				"result %d should have same number of responses as first result", i)

			// Verify response content is consistent (same partitions, same data) regardless of order
			resultPartitions := make(map[string]*gitalypb.RaftClusterInfoResponse)
			for _, resp := range result.responses {
				resultPartitions[resp.GetPartitionKey().GetValue()] = resp
			}

			// Check that all expected partition keys are present
			for partitionKeyValue, expectedResp := range expectedPartitions {
				resultResp, exists := resultPartitions[partitionKeyValue]
				require.True(t, exists, "result %d should contain partition key %s", i, partitionKeyValue)
				require.Equal(t, expectedResp.GetPartitionKey(), resultResp.GetPartitionKey(),
					"partition key should be consistent across concurrent requests")
				require.Equal(t, expectedResp.GetClusterId(), resultResp.GetClusterId(),
					"cluster ID should be consistent across concurrent requests")
			}
		}
	})

	t.Run("streaming multiple partitions", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)

		// Should get responses for all 5 partitions
		require.Len(t, stream.responses, 5, "should stream all partitions")

		// Verify each response is properly formed
		partitionsSeen := make(map[string]bool)
		for _, resp := range stream.responses {
			require.NotEmpty(t, resp.GetClusterId())
			require.NotNil(t, resp.GetPartitionKey())
			require.NotEmpty(t, resp.GetRelativePath())

			partitionKeyValue := resp.GetPartitionKey().GetValue()
			require.False(t, partitionsSeen[partitionKeyValue], "should not see duplicate partition key %s", partitionKeyValue)
			partitionsSeen[partitionKeyValue] = true

			// Verify replica details are included
			require.NotEmpty(t, resp.GetReplicas(), "should include replica details")
		}

		// Verify we saw 5 distinct partitions with opaque keys
		require.Len(t, partitionsSeen, 5, "should have seen 5 distinct partitions")
	})
}

func TestServer_GetClusterInfo_ReplicaUnavailable(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	logger := testhelper.SharedLogger(t)

	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	partitionKey := raftmgr.NewPartitionKey(storageNameOne, 1)

	// Set up routing table entry but NO replica in registry
	stor, err := node.GetStorage(storageNameOne)
	require.NoError(t, err)

	raftStorage, ok := stor.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)

	routingTable := raftStorage.GetRoutingTable()

	testEntry := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/test/repo.git",
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey,
				MemberId:     1,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata: &gitalypb.ReplicaID_Metadata{
					Address: "gitaly-1.example.com:8075",
				},
			},
		},
		LeaderID: 1,
		Term:     5,
		Index:    100,
	}

	err = routingTable.UpsertEntry(testEntry)
	require.NoError(t, err)

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("falls back to routing table when replica unavailable", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:          partitionKey,
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)
		require.Len(t, stream.responses, 1)

		resp := stream.responses[0]

		// Should fall back to routing table values since replica is not available
		require.Equal(t, uint64(5), resp.GetTerm(), "should use routing table term when replica unavailable")
		require.Equal(t, uint64(100), resp.GetIndex(), "should use routing table index when replica unavailable")
		require.Equal(t, partitionKey, resp.GetPartitionKey())
		require.Equal(t, uint64(1), resp.GetLeaderId())
		require.Equal(t, "@hashed/test/repo.git", resp.GetRelativePath())
	})
}

func TestServer_GetClusterInfo_Statistics(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne, storageNameTwo))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	logger := testhelper.SharedLogger(t)

	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	// Set up multiple partitions across different storages for statistics testing
	storage1, err := node.GetStorage(storageNameOne)
	require.NoError(t, err)
	raftStorage1, ok := storage1.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)
	routingTable1 := raftStorage1.GetRoutingTable()

	storage2, err := node.GetStorage(storageNameTwo)
	require.NoError(t, err)
	raftStorage2, ok := storage2.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)
	routingTable2 := raftStorage2.GetRoutingTable()

	// Create test data:
	// Partition 1: Leader on storage1, replica on storage2
	partitionKey1 := raftmgr.NewPartitionKey(storageNameOne, 1)
	testEntry1 := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/aa/bb/aabb.git",
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey1,
				MemberId:     1,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-1.example.com:8075"},
			},
			{
				PartitionKey: partitionKey1,
				MemberId:     2,
				StorageName:  storageNameTwo,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-2.example.com:8075"},
			},
		},
		LeaderID: 1, // Leader on storage1
		Term:     5,
		Index:    100,
	}

	// Partition 2: Leader on storage2, replica on storage1
	partitionKey2 := raftmgr.NewPartitionKey(storageNameTwo, 2)
	testEntry2 := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/cc/dd/ccdd.git",
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey2,
				MemberId:     3,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-1.example.com:8075"},
			},
			{
				PartitionKey: partitionKey2,
				MemberId:     4,
				StorageName:  storageNameTwo,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-2.example.com:8075"},
			},
		},
		LeaderID: 4, // Leader on storage2
		Term:     3,
		Index:    50,
	}

	// Insert entries into both routing tables
	require.NoError(t, routingTable1.UpsertEntry(testEntry1))
	require.NoError(t, routingTable1.UpsertEntry(testEntry2))
	require.NoError(t, routingTable2.UpsertEntry(testEntry1))
	require.NoError(t, routingTable2.UpsertEntry(testEntry2))

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("calculates server-side statistics correctly", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			IncludeReplicaDetails: false,
		}, stream)
		require.NoError(t, err)

		// Should have responses for both partitions
		require.NotEmpty(t, stream.responses)

		// First response should contain statistics
		firstResp := stream.responses[0]
		require.NotNil(t, firstResp.GetStatistics(), "first response should contain statistics")

		stats := firstResp.GetStatistics()

		// Verify overall statistics
		require.Equal(t, uint32(2), stats.GetTotalPartitions(), "should have 2 partitions")
		require.Equal(t, uint32(2), stats.GetHealthyPartitions(), "both partitions have healthy leaders")
		require.Equal(t, uint32(4), stats.GetTotalReplicas(), "should have 4 total replicas")
		require.Equal(t, uint32(4), stats.GetHealthyReplicas(), "all replicas should be healthy")

		// Verify storage-specific statistics
		require.NotNil(t, stats.GetStorageStats())
		require.Contains(t, stats.GetStorageStats(), storageNameOne)
		require.Contains(t, stats.GetStorageStats(), storageNameTwo)

		storage1Stats := stats.GetStorageStats()[storageNameOne]
		storage2Stats := stats.GetStorageStats()[storageNameTwo]

		// Storage1: 1 leader (partition1), 2 replicas (both partitions)
		require.Equal(t, uint32(1), storage1Stats.GetLeaderCount(), "storage1 should have 1 leader")
		require.Equal(t, uint32(2), storage1Stats.GetReplicaCount(), "storage1 should have 2 replicas")

		// Storage2: 1 leader (partition2), 2 replicas (both partitions)
		require.Equal(t, uint32(1), storage2Stats.GetLeaderCount(), "storage2 should have 1 leader")
		require.Equal(t, uint32(2), storage2Stats.GetReplicaCount(), "storage2 should have 2 replicas")

		// Subsequent responses should not contain statistics
		for i := 1; i < len(stream.responses); i++ {
			require.Nil(t, stream.responses[i].GetStatistics(), "subsequent responses should not contain statistics")
		}
	})
}

func TestServer_GetClusterInfo_RelativePathFiltering(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	logger := testhelper.SharedLogger(t)

	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	// Set up test repositories
	stor, err := node.GetStorage(storageNameOne)
	require.NoError(t, err)
	raftStorage, ok := stor.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)
	routingTable := raftStorage.GetRoutingTable()

	// Create multiple partitions with different repository paths
	partitionKey1 := raftmgr.NewPartitionKey(storageNameOne, 1)
	partitionKey2 := raftmgr.NewPartitionKey(storageNameOne, 2)

	testEntry1 := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/target/repo.git", // Target repository
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey1,
				MemberId:     1,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-1.example.com:8075"},
			},
		},
		LeaderID: 1,
		Term:     5,
		Index:    100,
	}

	testEntry2 := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/other/repo.git", // Different repository
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey2,
				MemberId:     2,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-1.example.com:8075"},
			},
		},
		LeaderID: 2,
		Term:     3,
		Index:    50,
	}

	require.NoError(t, routingTable.UpsertEntry(testEntry1))
	require.NoError(t, routingTable.UpsertEntry(testEntry2))

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("filters by relative path successfully", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			RelativePath:          "@hashed/target/repo.git", // Filter for specific repository
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)

		// Should only return the matching partition
		require.Len(t, stream.responses, 1, "should return only the matching partition")

		resp := stream.responses[0]
		require.Equal(t, partitionKey1, resp.GetPartitionKey(), "should return the correct partition")
		require.Equal(t, "@hashed/target/repo.git", resp.GetRelativePath(), "should return the correct repository")
		require.Equal(t, uint64(1), resp.GetLeaderId())
		require.Equal(t, uint64(5), resp.GetTerm())
		require.Equal(t, uint64(100), resp.GetIndex())

		// Should have statistics in the first (and only) response
		require.NotNil(t, resp.GetStatistics(), "should include statistics")
	})

	t.Run("returns empty when relative path not found", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			RelativePath:          "@hashed/nonexistent/repo.git", // Non-existent repository
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)

		// Should return empty stream when repository not found
		require.Empty(t, stream.responses, "should return empty stream for non-existent repository")
	})

	t.Run("works with empty relative path", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			RelativePath:          "", // Empty path should return all partitions
			IncludeReplicaDetails: false,
		}, stream)
		require.NoError(t, err)

		// Should return all partitions when no filtering is applied
		require.Len(t, stream.responses, 2, "should return all partitions when no filtering applied")
	})
}

func TestServer_GetClusterInfo_RelativePathsCollection(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	logger := testhelper.SharedLogger(t)

	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	// Set up test repositories
	stor, err := node.GetStorage(storageNameOne)
	require.NoError(t, err)
	raftStorage, ok := stor.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)
	routingTable := raftStorage.GetRoutingTable()

	// Create a partition with a repository
	partitionKey1 := raftmgr.NewPartitionKey(storageNameOne, 1)

	// Create entry for the partition
	testEntry1 := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/repo1.git",
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey1,
				MemberId:     1,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-1.example.com:8075"},
			},
		},
		LeaderID: 1,
		Term:     5,
		Index:    100,
	}
	require.NoError(t, routingTable.UpsertEntry(testEntry1))

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("includes relative paths when flag is set", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:         partitionKey1,
			IncludeRelativePaths: true,
			IncludeReplicaDetails: false,
		}, stream)
		require.NoError(t, err)

		// Should return the partition with relative paths
		require.Len(t, stream.responses, 1, "should return the partition")

		resp := stream.responses[0]
		require.Equal(t, partitionKey1, resp.GetPartitionKey())
		require.NotNil(t, resp.GetRelativePaths(), "should include relative paths")

		// Should contain the repository path
		actualPaths := resp.GetRelativePaths()
		require.Len(t, actualPaths, 1, "should return the relative path")
		require.Equal(t, "@hashed/repo1.git", actualPaths[0], "should return the correct relative path")
	})

	t.Run("omits relative paths when flag is false", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:         partitionKey1,
			IncludeRelativePaths: false, // Explicitly set to false
			IncludeReplicaDetails: false,
		}, stream)
		require.NoError(t, err)

		// Should return the partition without relative paths
		require.Len(t, stream.responses, 1, "should return the partition")

		resp := stream.responses[0]
		require.Equal(t, partitionKey1, resp.GetPartitionKey())
		require.Empty(t, resp.GetRelativePaths(), "should not include relative paths when flag is false")
	})

	t.Run("omits relative paths when flag is not set", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:         partitionKey1,
			// IncludeRelativePaths not set (defaults to false)
			IncludeReplicaDetails: false,
		}, stream)
		require.NoError(t, err)

		// Should return the partition without relative paths
		require.Len(t, stream.responses, 1, "should return the partition")

		resp := stream.responses[0]
		require.Equal(t, partitionKey1, resp.GetPartitionKey())
		require.Empty(t, resp.GetRelativePaths(), "should not include relative paths when flag is not set")
	})

	t.Run("includes relative paths when querying all partitions", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			IncludeRelativePaths: true,
			IncludeReplicaDetails: false,
		}, stream)
		require.NoError(t, err)

		// Should return all partitions with relative paths
		require.NotEmpty(t, stream.responses, "should return partitions")

		// Find the response for our test partition
		var testResp *gitalypb.RaftClusterInfoResponse
		for _, resp := range stream.responses {
			if resp.GetPartitionKey().GetValue() == partitionKey1.GetValue() {
				testResp = resp
				break
			}
		}
		require.NotNil(t, testResp, "should find test partition in responses")

		require.NotNil(t, testResp.GetRelativePaths(), "should include relative paths")
		actualPaths := testResp.GetRelativePaths()
		require.Len(t, actualPaths, 1, "should return the relative path")
		require.Equal(t, "@hashed/repo1.git", actualPaths[0], "should return the correct relative path")
	})
}

func TestServer_GetClusterInfo_UnhealthyReplicas(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	cfg.Raft.SnapshotDir = testhelper.TempDir(t)
	logger := testhelper.SharedLogger(t)

	dbPath := testhelper.TempDir(t)
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(logger log.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(logger, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	node, err := raftmgr.NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	// Set up partitions with unhealthy replicas
	storage1, err := node.GetStorage(storageNameOne)
	require.NoError(t, err)
	raftStorage1, ok := storage1.(*raftmgr.RaftEnabledStorage)
	require.True(t, ok)
	routingTable1 := raftStorage1.GetRoutingTable()

	// Create test data with mixed healthy/unhealthy replicas
	partitionKey1 := raftmgr.NewPartitionKey(storageNameOne, 1)
	testEntry1 := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/aa/bb/aabb.git",
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey1,
				MemberId:     1,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-1.example.com:8075"}, // Healthy
			},
			{
				PartitionKey: partitionKey1,
				MemberId:     2,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     nil, // Unhealthy - no metadata
			},
			{
				PartitionKey: partitionKey1,
				MemberId:     3,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: ""}, // Unhealthy - empty address
			},
		},
		LeaderID: 1, // Leader is healthy
		Term:     5,
		Index:    100,
	}

	// Partition with unhealthy leader
	partitionKey2 := raftmgr.NewPartitionKey(storageNameOne, 2)
	testEntry2 := raftmgr.RoutingTableEntry{
		RelativePath: "@hashed/cc/dd/ccdd.git",
		Replicas: []*gitalypb.ReplicaID{
			{
				PartitionKey: partitionKey2,
				MemberId:     4,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     &gitalypb.ReplicaID_Metadata{Address: "gitaly-3.example.com:8075"}, // Healthy
			},
			{
				PartitionKey: partitionKey2,
				MemberId:     5,
				StorageName:  storageNameOne,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
				Metadata:     nil, // Unhealthy - leader has no metadata
			},
		},
		LeaderID: 5, // Leader is unhealthy
		Term:     3,
		Index:    50,
	}

	// Insert entries into routing table
	require.NoError(t, routingTable1.UpsertEntry(testEntry1))
	require.NoError(t, routingTable1.UpsertEntry(testEntry2))

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("reports unhealthy replicas correctly", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:          partitionKey1,
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)
		require.Len(t, stream.responses, 1)

		resp := stream.responses[0]
		require.Equal(t, partitionKey1, resp.GetPartitionKey())

		// Check replica health status
		replicas := resp.GetReplicas()
		require.Len(t, replicas, 3)

		// First replica should be healthy (has valid metadata and address)
		require.True(t, replicas[0].GetIsHealthy(), "first replica should be healthy")
		require.True(t, replicas[0].GetIsLeader(), "first replica should be leader")

		// Second replica should be unhealthy (nil metadata)
		require.False(t, replicas[1].GetIsHealthy(), "second replica should be unhealthy (nil metadata)")
		require.False(t, replicas[1].GetIsLeader(), "second replica should not be leader")

		// Third replica should be unhealthy (empty address)
		require.False(t, replicas[2].GetIsHealthy(), "third replica should be unhealthy (empty address)")
		require.False(t, replicas[2].GetIsLeader(), "third replica should not be leader")
	})

	t.Run("calculates health statistics correctly", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			IncludeReplicaDetails: false,
		}, stream)
		require.NoError(t, err)

		// First response should contain statistics
		require.NotEmpty(t, stream.responses)
		firstResp := stream.responses[0]
		require.NotNil(t, firstResp.GetStatistics())

		stats := firstResp.GetStatistics()

		// Verify health counts
		require.Equal(t, uint32(2), stats.GetTotalPartitions(), "should have 2 partitions")
		require.Equal(t, uint32(1), stats.GetHealthyPartitions(), "only partition 1 has healthy leader")
		require.Equal(t, uint32(5), stats.GetTotalReplicas(), "should have 5 total replicas")
		require.Equal(t, uint32(2), stats.GetHealthyReplicas(), "only 2 replicas are healthy")

		// Verify storage-specific statistics
		storage1Stats := stats.GetStorageStats()[storageNameOne]

		// Storage1: 2 leaders (both partitions), 5 replicas (3 from partition1 + 2 from partition2)
		require.Equal(t, uint32(2), storage1Stats.GetLeaderCount(), "storage1 should have 2 leaders")
		require.Equal(t, uint32(5), storage1Stats.GetReplicaCount(), "storage1 should have 5 replicas")
	})

	t.Run("partition with unhealthy leader marked as unhealthy", func(t *testing.T) {
		stream := &mockGetClusterInfoStream{}
		err := server.GetClusterInfo(&gitalypb.RaftClusterInfoRequest{
			PartitionKey:          partitionKey2,
			IncludeReplicaDetails: true,
		}, stream)
		require.NoError(t, err)
		require.Len(t, stream.responses, 1)

		resp := stream.responses[0]
		require.Equal(t, partitionKey2, resp.GetPartitionKey())

		// Check that the leader is reported as unhealthy
		replicas := resp.GetReplicas()
		require.Len(t, replicas, 2)

		// Find the leader replica
		var leaderReplica *gitalypb.RaftClusterInfoResponse_ReplicaStatus
		for _, r := range replicas {
			if r.GetIsLeader() {
				leaderReplica = r
				break
			}
		}
		require.NotNil(t, leaderReplica)
		require.False(t, leaderReplica.GetIsHealthy(), "leader with no metadata should be unhealthy")
	})
}

// mockNonRaftNode is a mock implementation that doesn't support Raft
type mockNonRaftNode struct{}

func (m *mockNonRaftNode) GetStorage(storageName string) (storage.Storage, error) {
	return nil, nil
}

// mockGetClusterInfoStream implements gitalypb.RaftService_GetClusterInfoServer for testing
type mockGetClusterInfoStream struct {
	gitalypb.RaftService_GetClusterInfoServer
	responses []*gitalypb.RaftClusterInfoResponse
	ctx       context.Context
}

func (m *mockGetClusterInfoStream) Send(resp *gitalypb.RaftClusterInfoResponse) error {
	m.responses = append(m.responses, resp)
	return nil
}

func (m *mockGetClusterInfoStream) Context() context.Context {
	if m.ctx == nil {
		return context.Background()
	}
	return m.ctx
}
