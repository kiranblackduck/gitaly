package raft

import (
	"context"
	"fmt"

	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/raftmgr"
	"gitlab.com/gitlab-org/gitaly/v18/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v18/proto/go/gitalypb"
)

// AddReplica adds a new replica to an existing Raft partition. This is an operator-facing
// RPC that safely coordinates membership changes, handling config changes, remote replica
// initialization, and cleanup on failure. The operation can only be performed by the partition leader.
func (s *Server) AddReplica(ctx context.Context, req *gitalypb.AddReplicaRequest) (*gitalypb.AddReplicaResponse, error) {
	if err := validateAddReplicaRequest(req); err != nil {
		return nil, structerr.NewInvalidArgument("invalid request: %w", err)
	}

	storage, replica, err := s.findPartitionLeader(req.GetPartitionKey())
	if err != nil {
		return nil, err
	}

	if err := s.validateLeaderStatus(replica); err != nil {
		return nil, err
	}

	if _, err := s.validateTargetStorage(req.GetTargetStorage()); err != nil {
		return nil, err
	}

	routingTable := storage.GetRoutingTable()
	if err := checkMembershipConflict(req.GetPartitionKey(), req.GetTargetStorage(), routingTable); err != nil {
		return nil, err
	}

	if err := s.executeMembershipChange(ctx, replica, req); err != nil {
		return nil, structerr.NewInternal("membership change failed: %w", err).
			WithMetadata("partition_key", req.GetPartitionKey().GetValue()).
			WithMetadata("target_storage", req.GetTargetStorage())
	}

	return s.buildAddReplicaResponse(
		req.GetPartitionKey(),
		req.GetTargetStorage(),
		req.GetReplicaType(),
		routingTable,
		storage.GetReplicaRegistry(),
	)
}

// validateAddReplicaRequest validates that all required fields are present and valid.
func validateAddReplicaRequest(req *gitalypb.AddReplicaRequest) error {
	if req == nil {
		return fmt.Errorf("request is nil")
	}

	if req.GetPartitionKey() == nil {
		return fmt.Errorf("partition_key is required")
	}

	if req.GetPartitionKey().GetValue() == "" {
		return fmt.Errorf("partition_key value is empty")
	}

	if req.GetTargetStorage() == "" {
		return fmt.Errorf("target_storage is required")
	}

	if req.GetTargetAddress() == "" {
		return fmt.Errorf("target_address is required")
	}

	switch req.GetReplicaType() {
	case gitalypb.ReplicaID_REPLICA_TYPE_VOTER, gitalypb.ReplicaID_REPLICA_TYPE_LEARNER:
		return nil
	case gitalypb.ReplicaID_REPLICA_TYPE_UNSPECIFIED:
		return fmt.Errorf("replica_type must be specified (VOTER or LEARNER)")
	default:
		return fmt.Errorf("invalid replica_type: %v", req.GetReplicaType())
	}
}

// findPartitionLeader finds the storage and replica for a partition by scanning all configured storages.
func (s *Server) findPartitionLeader(partitionKey *gitalypb.RaftPartitionKey) (*raftmgr.RaftEnabledStorage, raftmgr.RaftReplica, error) {
	node, ok := s.node.(*raftmgr.Node)
	if !ok {
		return nil, nil, structerr.NewInternal("node is not Raft-enabled")
	}

	for _, storageCfg := range s.cfg.Storages {
		storageInterface, err := node.GetStorage(storageCfg.Name)
		if err != nil {
			continue
		}

		raftStorage, ok := storageInterface.(*raftmgr.RaftEnabledStorage)
		if !ok {
			continue
		}

		replicaRegistry := raftStorage.GetReplicaRegistry()
		replica, err := replicaRegistry.GetReplica(partitionKey)
		if err != nil || replica == nil {
			continue
		}

		return raftStorage, replica, nil
	}

	return nil, nil, structerr.NewNotFound("partition %s not found on any storage", partitionKey.GetValue()).
		WithMetadata("partition_key", partitionKey.GetValue())
}

// validateLeaderStatus checks if the replica is the current partition leader.
func (s *Server) validateLeaderStatus(replica raftmgr.RaftReplica) error {
	if replica == nil {
		return structerr.NewInternal("replica is nil")
	}

	concreteReplica, ok := replica.(*raftmgr.Replica)
	if !ok {
		return structerr.NewInternal("replica is not a concrete Replica type")
	}

	leaderID, err := concreteReplica.GetLeaderID()
	if err != nil {
		return structerr.NewInternal("failed to get leader ID: %w", err)
	}

	memberID, err := concreteReplica.GetMemberID()
	if err != nil {
		return structerr.NewInternal("failed to get member ID: %w", err)
	}

	if leaderID != memberID {
		return structerr.NewFailedPrecondition(
			"not the partition leader (leader is member %d, this is member %d)",
			leaderID,
			memberID,
		).WithMetadata("leader_id", fmt.Sprintf("%d", leaderID)).
			WithMetadata("member_id", fmt.Sprintf("%d", memberID))
	}

	return nil
}

// validateTargetStorage ensures the target storage exists and is Raft-enabled.
func (s *Server) validateTargetStorage(storageName string) (*raftmgr.RaftEnabledStorage, error) {
	node, ok := s.node.(*raftmgr.Node)
	if !ok {
		return nil, structerr.NewInternal("node is not Raft-enabled")
	}

	storageInterface, err := node.GetStorage(storageName)
	if err != nil {
		return nil, structerr.NewNotFound("target storage %s not found", storageName).
			WithMetadata("storage_name", storageName)
	}

	raftStorage, ok := storageInterface.(*raftmgr.RaftEnabledStorage)
	if !ok {
		return nil, structerr.NewFailedPrecondition("target storage %s is not Raft-enabled", storageName)
	}

	return raftStorage, nil
}

// checkMembershipConflict verifies that the target storage is not already a member of the partition.
func checkMembershipConflict(partitionKey *gitalypb.RaftPartitionKey, targetStorage string, routingTable raftmgr.RoutingTable) error {
	entry, err := routingTable.GetEntry(partitionKey)
	if err != nil {
		// Partition not in routing table yet - this shouldn't happen since we found the replica,
		// but we'll allow it to proceed
		return nil
	}

	for _, replica := range entry.Replicas {
		if replica.GetStorageName() == targetStorage {
			return structerr.NewAlreadyExists(
				"storage %s already has a replica (member ID %d) in partition %s",
				targetStorage,
				replica.GetMemberId(),
				partitionKey.GetValue(),
			)
		}
	}

	return nil
}

// executeMembershipChange performs the actual membership change by calling the appropriate
// low-level method (AddNode or AddLearner) based on the requested replica type.
func (s *Server) executeMembershipChange(ctx context.Context, replica raftmgr.RaftReplica, req *gitalypb.AddReplicaRequest) error {
	switch req.GetReplicaType() {
	case gitalypb.ReplicaID_REPLICA_TYPE_VOTER:
		return replica.AddNode(ctx, req.GetTargetAddress(), req.GetTargetStorage())
	case gitalypb.ReplicaID_REPLICA_TYPE_LEARNER:
		return replica.AddLearner(ctx, req.GetTargetAddress(), req.GetTargetStorage())
	default:
		return structerr.NewInvalidArgument("invalid replica_type: %v", req.GetReplicaType())
	}
}

// buildAddReplicaResponse constructs the response from the current cluster state.
func (s *Server) buildAddReplicaResponse(
	partitionKey *gitalypb.RaftPartitionKey,
	targetStorage string,
	replicaType gitalypb.ReplicaID_ReplicaType,
	routingTable raftmgr.RoutingTable,
	replicaRegistry raftmgr.ReplicaRegistry,
) (*gitalypb.AddReplicaResponse, error) {
	entry, err := routingTable.GetEntry(partitionKey)
	if err != nil {
		return nil, structerr.NewInternal("failed to get routing table entry after adding replica: %w", err)
	}

	newReplica := findReplicaByStorage(entry.Replicas, targetStorage)
	if newReplica == nil {
		return nil, structerr.NewInternal(
			"newly added replica for storage %s not found in routing table",
			targetStorage,
		)
	}

	partitionInfo := &gitalypb.RaftClusterInfoResponse{
		ClusterId:    s.cfg.Raft.ClusterID,
		PartitionKey: partitionKey,
		LeaderId:     entry.LeaderID,
		Term:         entry.Term,
		Index:        entry.Index,
		RelativePath: entry.RelativePath,
	}

	if replica, err := replicaRegistry.GetReplica(partitionKey); err == nil && replica != nil {
		state := replica.GetCurrentState()
		partitionInfo.Term = state.Term
		partitionInfo.Index = state.Index
	}

	partitionInfo.Replicas = make([]*gitalypb.RaftClusterInfoResponse_ReplicaStatus, 0, len(entry.Replicas))
	for _, replicaID := range entry.Replicas {
		status := &gitalypb.RaftClusterInfoResponse_ReplicaStatus{
			ReplicaId:  replicaID,
			IsLeader:   replicaID.GetMemberId() == entry.LeaderID,
			IsHealthy:  replicaID.GetMetadata() != nil && replicaID.GetMetadata().GetAddress() != "",
			State:      determineReplicaState(replicaID, entry.LeaderID),
			LastIndex:  entry.Index,
			MatchIndex: entry.Index,
		}
		partitionInfo.Replicas = append(partitionInfo.Replicas, status)
	}

	return &gitalypb.AddReplicaResponse{
		NewReplicaId:  newReplica,
		PartitionInfo: partitionInfo,
		ReplicaType:   replicaType,
	}, nil
}

// findReplicaByStorage locates a replica in the routing table by storage name.
func findReplicaByStorage(replicas []*gitalypb.ReplicaID, storageName string) *gitalypb.ReplicaID {
	for _, replica := range replicas {
		if replica.GetStorageName() == storageName {
			return replica
		}
	}
	return nil
}

// determineReplicaState determines the Raft state string for a replica based on routing table info.
func determineReplicaState(replicaID *gitalypb.ReplicaID, leaderID uint64) string {
	if replicaID.GetMemberId() == leaderID {
		return "leader"
	}
	return "follower"
}
