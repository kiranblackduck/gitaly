package gossip

import (
	"fmt"
	"time"

	"gitlab.com/gitlab-org/gitaly/v18/proto/go/gitalypb"
	"google.golang.org/protobuf/proto"
)

// MaxMessageSize is the maximum size allowed for a GossipRoutingTableUpdate message.
// This is set to 1MB to prevent memory exhaustion and ensure gossip remains efficient.
// Typical routing table updates are much smaller (~1-10KB), but we allow headroom for
// large replica lists.
const MaxMessageSize = 1 * 1024 * 1024 // 1MB

// SerializeRoutingUpdate serializes a GossipRoutingTableUpdate message to bytes.
// Returns an error if the message is invalid or exceeds size limits.
func SerializeRoutingUpdate(update *gitalypb.GossipRoutingTableUpdate) ([]byte, error) {
	if err := ValidateRoutingUpdate(update); err != nil {
		return nil, fmt.Errorf("invalid routing update: %w", err)
	}

	data, err := proto.Marshal(update)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal routing update: %w", err)
	}

	if len(data) > MaxMessageSize {
		return nil, fmt.Errorf("routing update size %d bytes exceeds maximum %d bytes", len(data), MaxMessageSize)
	}

	return data, nil
}

// DeserializeRoutingUpdate deserializes bytes into a GossipRoutingTableUpdate message.
// Returns an error if the data is invalid, corrupted, or exceeds size limits.
func DeserializeRoutingUpdate(data []byte) (*gitalypb.GossipRoutingTableUpdate, error) {
	if len(data) > MaxMessageSize {
		return nil, fmt.Errorf("routing update size %d bytes exceeds maximum %d bytes", len(data), MaxMessageSize)
	}

	if len(data) == 0 {
		return nil, fmt.Errorf("empty routing update data")
	}

	update := &gitalypb.GossipRoutingTableUpdate{}
	if err := proto.Unmarshal(data, update); err != nil {
		return nil, fmt.Errorf("failed to unmarshal routing update: %w", err)
	}

	if err := ValidateRoutingUpdate(update); err != nil {
		return nil, fmt.Errorf("invalid routing update after deserialization: %w", err)
	}

	return update, nil
}

// ValidateRoutingUpdate validates a GossipRoutingTableUpdate message.
// It checks for required fields, valid enum values, and logical consistency.
func ValidateRoutingUpdate(update *gitalypb.GossipRoutingTableUpdate) error {
	if update == nil {
		return fmt.Errorf("routing update is nil")
	}

	// Validate partition key
	if update.GetPartitionKey() == nil {
		return fmt.Errorf("partition_key is required")
	}
	if update.GetPartitionKey().GetValue() == "" {
		return fmt.Errorf("partition_key.value is required")
	}

	// Validate update type
	if update.GetUpdateType() == gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_UNSPECIFIED {
		return fmt.Errorf("update_type must be specified")
	}

	// For non-REMOVED updates, validate replica list and relative path
	if update.GetUpdateType() != gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_REMOVED {
		if len(update.GetReplicas()) == 0 {
			return fmt.Errorf("replicas list is required for update_type %s", update.GetUpdateType())
		}

		// Validate each replica
		for i, replica := range update.GetReplicas() {
			if err := validateReplica(replica); err != nil {
				return fmt.Errorf("invalid replica at index %d: %w", i, err)
			}
		}

		if update.GetRelativePath() == "" {
			return fmt.Errorf("relative_path is required for update_type %s", update.GetUpdateType())
		}
	}

	// Validate term and index (0 is valid for initial state)
	// No validation needed as uint64 cannot be negative

	// Validate leader_id if present (0 means no leader, which is valid)
	// Only validate leader for non-REMOVED updates since REMOVED can have empty replicas
	if update.GetLeaderId() != 0 && update.GetUpdateType() != gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_REMOVED {
		// Verify leader_id exists in replicas list
		found := false
		for _, replica := range update.GetReplicas() {
			if replica.GetMemberId() == update.GetLeaderId() {
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("leader_id %d not found in replicas list", update.GetLeaderId())
		}
	}

	return nil
}

// validateReplica validates a ReplicaID message.
func validateReplica(replica *gitalypb.ReplicaID) error {
	if replica == nil {
		return fmt.Errorf("replica is nil")
	}

	if replica.GetPartitionKey() == nil {
		return fmt.Errorf("partition_key is required")
	}
	if replica.GetPartitionKey().GetValue() == "" {
		return fmt.Errorf("partition_key.value is required")
	}

	if replica.GetMemberId() == 0 {
		return fmt.Errorf("member_id is required")
	}

	if replica.GetStorageName() == "" {
		return fmt.Errorf("storage_name is required")
	}

	// Metadata is optional (may not be present for learners or pending nodes)
	// Address can be empty for nodes that haven't joined yet

	// Validate replica type
	if replica.GetType() == gitalypb.ReplicaID_REPLICA_TYPE_UNSPECIFIED {
		return fmt.Errorf("replica type must be specified")
	}

	return nil
}

// NewRoutingUpdate creates a new GossipRoutingTableUpdate with current timestamp.
// This is a helper function to ensure consistent message creation across the codebase.
func NewRoutingUpdate(
	partitionKey *gitalypb.RaftPartitionKey,
	replicas []*gitalypb.ReplicaID,
	term, index, leaderID uint64,
	relativePath string,
	updateType gitalypb.GossipRoutingTableUpdate_UpdateType,
) *gitalypb.GossipRoutingTableUpdate {
	return &gitalypb.GossipRoutingTableUpdate{
		PartitionKey:   partitionKey,
		Replicas:       replicas,
		Term:           term,
		Index:          index,
		LeaderId:       leaderID,
		RelativePath:   relativePath,
		UpdateType:     updateType,
		TimestampNanos: time.Now().UnixNano(),
	}
}

// IsNewer returns true if this update is newer than the other update based on term/index comparison.
// This implements the same conflict resolution logic as routing_table.go:90-95.
func IsNewer(update, other *gitalypb.GossipRoutingTableUpdate) bool {
	if update.GetTerm() > other.GetTerm() {
		return true
	}
	if update.GetTerm() == other.GetTerm() && update.GetIndex() > other.GetIndex() {
		return true
	}
	return false
}
