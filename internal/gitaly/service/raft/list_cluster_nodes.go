package raft

import (
	"context"
	"fmt"
	"strconv"

	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/raftmgr"
	"gitlab.com/gitlab-org/gitaly/v18/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v18/proto/go/gitalypb"
)

func (s *Server) ListClusterNodes(ctx context.Context, req *gitalypb.ListClusterNodesRequest) (*gitalypb.ListClusterNodesResponse, error) {
	node, ok := s.node.(*raftmgr.Node)
	if !ok {
		return nil, structerr.NewInternal("node is not Raft-enabled")
	}
	clusterNodes, err := s.listClusterNodes(ctx, node)
	if err != nil {
		return nil, structerr.NewInternal("list cluster nodes: %w", err)
	}
	return clusterNodes, nil
}

func (s *Server) listClusterNodes(ctx context.Context, node *raftmgr.Node) (*gitalypb.ListClusterNodesResponse, error) {
	nodeStats := make(map[string]*gitalypb.NodeStatus)

	// Track which partitions we've already counted replicas for to avoid double-counting
	countedPartitionReplicas := make(map[string]struct{})
	err := s.eachRoutingTableEntry(ctx, node, func(storageName string, entry *raftmgr.RoutingTableEntry) error {
		// Skip entries without replicas
		if len(entry.Replicas) == 0 {
			return nil
		}

		// Use partition key value as unique identifier
		partitionKeyValue := entry.Replicas[0].GetPartitionKey().GetValue()

		// Count total replicas once per partition
		if _, counted := countedPartitionReplicas[partitionKeyValue]; !counted {
			countedPartitionReplicas[partitionKeyValue] = struct{}{}

			for _, replica := range entry.Replicas {
				health := s.checkReplicaHealth(replica)
				status := &gitalypb.NodeStatus{
					MemberId:    replica.GetMemberId(),
					StorageName: replica.GetStorageName(),
					Address:     replica.GetMetadata().GetAddress(),
					IsHealthy:   health,
					IsAvailable: health,
				}
				nodeStats[strconv.FormatUint(replica.GetMemberId(), 10)] = status
			}
		}

		return nil
	})

	if err != nil {
		return nil, err
	}
	fmt.Printf("Status: %v\n", nodeStats)
	resp := &gitalypb.ListClusterNodesResponse{
		Nodes: nodeStats,
	}
	return resp, nil
}
