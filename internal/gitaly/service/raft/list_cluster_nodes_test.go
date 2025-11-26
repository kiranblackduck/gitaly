package raft

import (
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/service"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/raftmgr"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v18/proto/go/gitalypb"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestServer_ListClusterNodes(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne, storageNameTwo))
	cfg.Raft.ClusterID = clusterID
	logger := testhelper.SharedLogger(t)

	node := setupRaftNode(t, []string{storageNameOne, storageNameTwo}, setupMockClusterData)

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("mock data", func(t *testing.T) {
		resp, err := server.ListClusterNodes(ctx, &gitalypb.ListClusterNodesRequest{
			ClusterId: clusterID,
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.NotEmpty(t, resp.GetNodes())

		nodes := resp.GetNodes()

		require.Len(t, nodes, 4)

		// partition 1, storage 1
		node1, exists := nodes["1"]
		require.True(t, exists)
		require.Equal(t, uint64(1), node1.GetMemberId())
		require.Equal(t, storageNameOne, node1.GetStorageName())
		require.Equal(t, "gitaly-1.example.com:8075", node1.GetAddress())
		require.True(t, node1.GetIsHealthy())
		require.True(t, node1.GetIsAvailable())
		// We don't have a way to track last_seen yet, so leave it as nil for now
		require.Nil(t, node1.GetLastSeen())

		// partition 1, storage 2
		node2, exists := nodes["2"]
		require.True(t, exists)
		require.Equal(t, uint64(2), node2.GetMemberId())
		require.Equal(t, storageNameTwo, node2.GetStorageName())
		require.Equal(t, "gitaly-2.example.com:8075", node2.GetAddress())
		require.True(t, node2.GetIsHealthy())
		require.True(t, node2.GetIsAvailable())
		require.Nil(t, node2.GetLastSeen())

		// partition 2, storage 1
		node3, exists := nodes["3"]
		require.True(t, exists)
		require.Equal(t, uint64(3), node3.GetMemberId())
		require.Equal(t, storageNameOne, node3.GetStorageName())
		require.Equal(t, "gitaly-1.example.com:8075", node3.GetAddress())
		require.True(t, node3.GetIsHealthy())
		require.True(t, node3.GetIsAvailable())
		require.Nil(t, node3.GetLastSeen())

		// partition 2, storage 2
		node4, exists := nodes["4"]
		require.True(t, exists)
		require.Equal(t, uint64(4), node4.GetMemberId())
		require.Equal(t, storageNameTwo, node4.GetStorageName())
		require.Equal(t, "gitaly-2.example.com:8075", node4.GetAddress())
		require.True(t, node4.GetIsHealthy())
		require.True(t, node4.GetIsAvailable())
		require.Nil(t, node4.GetLastSeen())
	})
}

func TestServer_ListClusterNodes_EmptyTable(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne, storageNameTwo))
	cfg.Raft.ClusterID = clusterID
	logger := testhelper.SharedLogger(t)

	node := setupRaftNode(t, []string{storageNameOne, storageNameTwo}, nil)

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("empty routing table", func(t *testing.T) {
		resp, err := server.ListClusterNodes(ctx, &gitalypb.ListClusterNodesRequest{
			ClusterId: clusterID,
		})
		require.NoError(t, err)
		require.NotNil(t, resp)
		require.Empty(t, resp.GetNodes())
	})
}

func TestServer_ListClusterNodes_NonRaftNode(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)
	logger := testhelper.SharedLogger(t)

	// Create server with regular storage node
	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   &mockNonRaftNode{},
	})

	_, err := server.ListClusterNodes(ctx, &gitalypb.ListClusterNodesRequest{
		ClusterId: clusterID,
	})
	require.Error(t, err)
	require.Equal(t, codes.Internal, status.Code(err))
	require.Contains(t, err.Error(), "node is not Raft-enabled")
}

func TestServer_ListClusterNodes_UnhealthyReplica(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t, testcfg.WithStorages(storageNameOne))
	cfg.Raft.ClusterID = clusterID
	logger := testhelper.SharedLogger(t)

	node := setupRaftNode(t, []string{storageNameOne}, nil)

	server := NewServer(&service.Dependencies{
		Logger: logger,
		Cfg:    cfg,
		Node:   node,
	})

	t.Run("missing metadata", func(t *testing.T) {
		partitionKey := raftmgr.NewPartitionKey(storageNameOne, 1)
		stor, err := node.GetStorage(storageNameOne)
		require.NoError(t, err)

		raftStorage, ok := stor.(*raftmgr.RaftEnabledStorage)
		require.True(t, ok)
		routingTable := raftStorage.GetRoutingTable()

		// Create replicas with one missing metadata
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
				StorageName:  storageNameOne,
				Metadata:     nil,
				Type:         gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
			},
		}

		testEntry := raftmgr.RoutingTableEntry{
			RelativePath: "@hashed/test/mixed-health.git",
			Replicas:     testReplicas,
			LeaderID:     1,
			Term:         1,
			Index:        10,
		}

		err = routingTable.UpsertEntry(testEntry)
		require.NoError(t, err)

		resp, err := server.ListClusterNodes(ctx, &gitalypb.ListClusterNodesRequest{
			ClusterId: clusterID,
		})
		require.NoError(t, err)
		require.NotNil(t, resp)

		nodes := resp.GetNodes()
		require.Len(t, nodes, 2)

		// Node 1 should be healthy
		node1, exists := nodes["1"]
		require.True(t, exists)
		require.True(t, node1.GetIsHealthy())
		require.Equal(t, "gitaly-1.example.com:8075", node1.GetAddress())

		// Node 2 should be unhealthy since its address is empty
		node2, exists := nodes["2"]
		require.True(t, exists)
		require.False(t, node2.GetIsHealthy())
		require.Equal(t, "", node2.GetAddress())
	})
}
