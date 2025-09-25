package raft

import (
	"context"
	"fmt"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/raftmgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"go.etcd.io/raft/v3"
)

// GetClusterInfo retrieves comprehensive information about the Raft cluster topology,
// partition states, and replica health. This is useful for monitoring and debugging.
func (s *Server) GetClusterInfo(req *gitalypb.RaftClusterInfoRequest, stream gitalypb.RaftService_GetClusterInfoServer) error {
	ctx := stream.Context()

	node, ok := s.node.(*raftmgr.Node)
	if !ok {
		return structerr.NewInternal("node is not Raft-enabled")
	}

	// Handle relative path filtering by mapping to partition key
	if req.GetRelativePath() != "" {
		partitionKey, err := s.mapRepositoryToPartitionKey(ctx, node, req.GetRelativePath())
		if err != nil {
			return fmt.Errorf("map repository to partition key: %w", err)
		}
		if partitionKey != nil {
			req.PartitionKey = partitionKey
		} else {
			// Repository path not found, return empty stream
			return nil
		}
	}

	// Calculate server-side statistics
	statistics, err := s.calculateClusterStatistics(ctx, node, req)
	if err != nil {
		return fmt.Errorf("calculate cluster statistics: %w", err)
	}

	firstResponse := true
	for _, storage := range s.cfg.Storages {
		select {
		case <-ctx.Done():
			return structerr.NewCanceled("request cancelled")
		default:
		}

		if err := s.collectStorageInfo(ctx, storage.Name, node, req, stream, statistics, &firstResponse); err != nil {
			return err
		}
	}

	return nil
}

// collectStorageInfo collects Raft information from a specific storage
func (s *Server) collectStorageInfo(ctx context.Context, storageName string, node *raftmgr.Node, req *gitalypb.RaftClusterInfoRequest, stream gitalypb.RaftService_GetClusterInfoServer, statistics *gitalypb.ClusterStatistics, firstResponse *bool) error {
	storageManager, err := node.GetStorage(storageName)
	if err != nil {
		return structerr.NewInternal("failed to get storage %s: %w", storageName, err)
	}

	raftStorage, ok := storageManager.(*raftmgr.RaftEnabledStorage)
	if !ok {
		return structerr.NewInternal("storage %s is not Raft-enabled", storageName)
	}
	routingTable := raftStorage.GetRoutingTable()
	replicaRegistry := raftStorage.GetReplicaRegistry()

	// If a specific partition is requested, only get that one
	if req.GetPartitionKey() != nil {
		return s.collectPartitionInfo(ctx, req.GetPartitionKey(), routingTable, replicaRegistry, req, stream, statistics, firstResponse)
	}

	// List all partitions if no specific partition is requested
	return s.collectAllPartitions(ctx, storageName, routingTable, replicaRegistry, req, stream, statistics, firstResponse)
}

// collectAllPartitions collects information about all partitions in the routing table for a specific storage
func (s *Server) collectAllPartitions(ctx context.Context, storageName string, routingTable raftmgr.RoutingTable, replicaRegistry raftmgr.ReplicaRegistry, req *gitalypb.RaftClusterInfoRequest, stream gitalypb.RaftService_GetClusterInfoServer, statistics *gitalypb.ClusterStatistics, firstResponse *bool) error {
	// Get all entries and filter manually since partition keys are opaque
	allEntries, err := routingTable.ListEntries()
	if err != nil {
		return structerr.NewInternal("failed to list routing table entries: %w", err)
	}

	// Track processed partitions to avoid duplicates
	processedPartitions := make(map[string]bool)

	for _, entry := range allEntries {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if len(entry.Replicas) == 0 {
			continue // Skip entries without replicas
		}

		// Check for duplicate partition using partition key value
		partitionKeyValue := entry.Replicas[0].GetPartitionKey().GetValue()
		if processedPartitions[partitionKeyValue] {
			continue // Skip already processed partition
		}

		// Check if any replica in this partition belongs to the requested storage
		hasReplicaInStorage := false
		for _, replica := range entry.Replicas {
			if replica.GetStorageName() == storageName {
				hasReplicaInStorage = true
				break
			}
		}

		if !hasReplicaInStorage {
			continue // Skip partitions that don't have replicas in the requested storage
		}

		processedPartitions[partitionKeyValue] = true
		partitionKey := entry.Replicas[0].GetPartitionKey()
		if err := s.collectPartitionInfo(ctx, partitionKey, routingTable, replicaRegistry, req, stream, statistics, firstResponse); err != nil {
			return structerr.NewInternal("failed to collect partition info for %s: %w", partitionKey.GetValue(), err)
		}
	}

	return nil
}

// collectPartitionInfo collects information about a specific partition
func (s *Server) collectPartitionInfo(ctx context.Context, partitionKey *gitalypb.RaftPartitionKey, routingTable raftmgr.RoutingTable, replicaRegistry raftmgr.ReplicaRegistry, req *gitalypb.RaftClusterInfoRequest, stream gitalypb.RaftService_GetClusterInfoServer, statistics *gitalypb.ClusterStatistics, firstResponse *bool) error {
	if partitionKey == nil {
		return structerr.NewInvalidArgument("partition key cannot be nil")
	}

	entry, err := routingTable.GetEntry(partitionKey)
	if err != nil {
		// If the partition doesn't exist in the routing table, don't return an error
		// Just return without sending any response (empty stream)
		return nil
	}

	response := &gitalypb.RaftClusterInfoResponse{
		ClusterId:    s.cfg.Raft.ClusterID,
		PartitionKey: partitionKey,
		LeaderId:     entry.LeaderID,
		Term:         entry.Term,
		Index:        entry.Index,
		RelativePath: entry.RelativePath,
	}

	// Include statistics in the first response only
	if *firstResponse && statistics != nil {
		response.Statistics = statistics
		*firstResponse = false
	}

	// Try to get current Raft state from the replica if available
	if replica, err := replicaRegistry.GetReplica(partitionKey); err == nil && replica != nil {
		// Get current term and index from the live Raft state machine instead of potentially outdated routing table
		state := replica.GetCurrentState()
		response.Term = state.Term
		response.Index = state.Index
	}

	// Collect relative paths if requested
	if req.GetIncludeRelativePaths() {
		node, ok := s.node.(*raftmgr.Node)
		if ok {
			relativePaths, err := s.collectRelativePathsForPartition(ctx, node, partitionKey)
			if err != nil {
				return fmt.Errorf("collect relative paths for partition: %w", err)
			}
			response.RelativePaths = relativePaths
		}
	}

	if req.GetIncludeReplicaDetails() && len(entry.Replicas) > 0 {
		response.Replicas = make([]*gitalypb.RaftClusterInfoResponse_ReplicaStatus, 0, len(entry.Replicas))

		// Try to get replica from registry for additional info
		replica, _ := replicaRegistry.GetReplica(partitionKey)

		for _, replicaID := range entry.Replicas {
			replicaStatus := s.buildReplicaStatus(replicaID, entry, replica)
			response.Replicas = append(response.Replicas, replicaStatus)
		}
	}

	return stream.Send(response)
}

// buildReplicaStatus creates a ReplicaStatus for the given replica
func (s *Server) buildReplicaStatus(replicaID *gitalypb.ReplicaID, entry *raftmgr.RoutingTableEntry, replica raftmgr.RaftReplica) *gitalypb.RaftClusterInfoResponse_ReplicaStatus {
	status := &gitalypb.RaftClusterInfoResponse_ReplicaStatus{
		ReplicaId:  replicaID,
		IsLeader:   replicaID.GetMemberId() == entry.LeaderID,
		IsHealthy:  s.checkReplicaHealth(replicaID),
		State:      s.getReplicaState(replicaID, entry.LeaderID, replica),
		LastIndex:  entry.Index,
		MatchIndex: entry.Index,
	}

	// Use more specific information from replica if available
	if replica != nil {
		state := replica.GetCurrentState()
		status.LastIndex = state.Index
		if !status.GetIsLeader() {
			status.MatchIndex = min(status.GetMatchIndex(), state.Index)
		}
	}

	return status
}

// checkReplicaHealth performs a health check on a replica
func (s *Server) checkReplicaHealth(replicaID *gitalypb.ReplicaID) bool {
	if replicaID == nil || replicaID.GetMetadata() == nil {
		return false
	}

	// Check if the replica has a valid address
	address := replicaID.GetMetadata().GetAddress()
	if address == "" {
		return false
	}

	// Additional health checks could be implemented here:
	// - Check if the address is reachable via TCP
	// - Verify the replica responds to health checks
	// - Check if the replica has been recently active (heartbeat)
	// - Validate the replica's last known state
	//
	// For now, we consider a replica healthy if it has valid metadata
	// with a non-empty address, which indicates it's properly configured
	// and should be operational.

	// TODO: Future enhancements could include:
	// - Maintaining a health status cache with periodic health checks
	// - Tracking replica response times and marking slow replicas as degraded
	// - Using Raft's internal health signals (e.g., recent heartbeats)

	return true
}

// getReplicaState determines the Raft state of a replica using live replica information when available,
// falling back to routing table information
func (s *Server) getReplicaState(replicaID *gitalypb.ReplicaID, leaderID uint64, replica raftmgr.RaftReplica) string {
	// If we have access to the live replica, get the actual Raft state
	if replica != nil {
		return raftmgr.StateString(replica.GetCurrentState().State)
	}

	// Fallback to routing table-based logic when replica is not available
	if replicaID.GetMemberId() == leaderID {
		return raftmgr.StateString(raft.StateLeader)
	}
	return raftmgr.StateString(raft.StateFollower)
}

// mapRepositoryToPartitionKey maps a repository path to its corresponding partition key
// by searching through all routing table entries
func (s *Server) mapRepositoryToPartitionKey(ctx context.Context, node *raftmgr.Node, repositoryPath string) (*gitalypb.RaftPartitionKey, error) {
	for _, storage := range s.cfg.Storages {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		storageManager, err := node.GetStorage(storage.Name)
		if err != nil {
			continue // Skip storages that can't be accessed
		}

		raftStorage, ok := storageManager.(*raftmgr.RaftEnabledStorage)
		if !ok {
			continue // Skip non-Raft storages
		}

		routingTable := raftStorage.GetRoutingTable()
		allEntries, err := routingTable.ListEntries()
		if err != nil {
			continue // Skip if we can't list entries
		}

		// Search for matching repository path
		for _, entry := range allEntries {
			if entry.RelativePath == repositoryPath && len(entry.Replicas) > 0 {
				return entry.Replicas[0].GetPartitionKey(), nil
			}
		}
	}

	return nil, nil // Repository path not found, but this is not an error
}

// calculateClusterStatistics calculates server-side statistics for the entire cluster
func (s *Server) calculateClusterStatistics(ctx context.Context, node *raftmgr.Node, req *gitalypb.RaftClusterInfoRequest) (*gitalypb.ClusterStatistics, error) {
	statistics := &gitalypb.ClusterStatistics{
		StorageStats: make(map[string]*gitalypb.ClusterStatistics_StorageStats),
	}

	// Initialize storage stats for all configured storages
	for _, storage := range s.cfg.Storages {
		statistics.StorageStats[storage.Name] = &gitalypb.ClusterStatistics_StorageStats{}
	}

	totalPartitions := uint32(0)
	healthyPartitions := uint32(0)
	totalReplicas := uint32(0)
	healthyReplicas := uint32(0)

	// Collect all unique partitions across all storages to avoid double counting
	allPartitions := make(map[string]raftmgr.RoutingTableEntry)

	for _, storage := range s.cfg.Storages {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		storageManager, err := node.GetStorage(storage.Name)
		if err != nil {
			continue // Skip inaccessible storages
		}

		raftStorage, ok := storageManager.(*raftmgr.RaftEnabledStorage)
		if !ok {
			continue // Skip non-Raft storages
		}

		routingTable := raftStorage.GetRoutingTable()
		allEntries, err := routingTable.ListEntries()
		if err != nil {
			continue // Skip if we can't list entries
		}

		// Collect unique partitions and per-storage statistics
		for _, entry := range allEntries {
			// Skip entries without replicas
			if len(entry.Replicas) == 0 {
				continue
			}

			// Use partition key value as unique identifier
			partitionKeyValue := entry.Replicas[0].GetPartitionKey().GetValue()
			allPartitions[partitionKeyValue] = *entry

			// Count replicas and leaders for this storage
			for _, replica := range entry.Replicas {
				if replica.GetStorageName() == storage.Name {
					statistics.StorageStats[storage.Name].ReplicaCount++
					totalReplicas++

					if s.checkReplicaHealth(replica) {
						healthyReplicas++
					}

					// Check if this replica is the leader
					if replica.GetMemberId() == entry.LeaderID {
						statistics.StorageStats[storage.Name].LeaderCount++
					}
				}
			}
		}
	}

	// Count unique partitions and healthy partitions
	for _, entry := range allPartitions {
		totalPartitions++

		// A partition is healthy if it has a leader and the leader is healthy
		if entry.LeaderID != 0 {
			// Find the leader replica and check its health
			for _, replica := range entry.Replicas {
				if replica.GetMemberId() == entry.LeaderID {
					if s.checkReplicaHealth(replica) {
						healthyPartitions++
					}
					break
				}
			}
		}
	}

	statistics.TotalPartitions = totalPartitions
	statistics.HealthyPartitions = healthyPartitions
	statistics.TotalReplicas = totalReplicas
	statistics.HealthyReplicas = healthyReplicas

	return statistics, nil
}

func (s *Server) collectRelativePathsForPartition(ctx context.Context, node *raftmgr.Node, partitionKey *gitalypb.RaftPartitionKey) ([]string, error) {
	var relativePaths []string
	partitionKeyValue := partitionKey.GetValue()

	for _, storage := range s.cfg.Storages {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		default:
		}

		storageManager, err := node.GetStorage(storage.Name)
		if err != nil {
			continue // Skip storages that can't be accessed
		}

		raftStorage, ok := storageManager.(*raftmgr.RaftEnabledStorage)
		if !ok {
			continue // Skip non-Raft storages
		}

		routingTable := raftStorage.GetRoutingTable()
		allEntries, err := routingTable.ListEntries()
		if err != nil {
			continue // Skip if we can't list entries
		}

		// Find all entries that belong to this partition
		for _, entry := range allEntries {
			if len(entry.Replicas) == 0 {
				continue
			}

			// Check if this entry belongs to the requested partition
			if entry.Replicas[0].GetPartitionKey().GetValue() == partitionKeyValue {
				// Add the relative path if it's not already in the list
				found := false
				for _, existingPath := range relativePaths {
					if existingPath == entry.RelativePath {
						found = true
						break
					}
				}
				if !found && entry.RelativePath != "" {
					relativePaths = append(relativePaths, entry.RelativePath)
				}
			}
		}
	}

	return relativePaths, nil
}
