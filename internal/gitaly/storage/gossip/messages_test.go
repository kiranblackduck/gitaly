package gossip

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/proto/go/gitalypb"
)

func TestSerializeRoutingUpdate(t *testing.T) {
	t.Parallel()

	t.Run("valid update", func(t *testing.T) {
		update := createValidUpdate()
		data, err := SerializeRoutingUpdate(update)
		require.NoError(t, err)
		require.NotEmpty(t, data)
		require.Less(t, len(data), MaxMessageSize)
	})

	t.Run("nil update", func(t *testing.T) {
		_, err := SerializeRoutingUpdate(nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "routing update is nil")
	})

	t.Run("invalid update - missing partition key", func(t *testing.T) {
		update := createValidUpdate()
		update.PartitionKey = nil
		_, err := SerializeRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "partition_key is required")
	})

	t.Run("invalid update - unspecified type", func(t *testing.T) {
		update := createValidUpdate()
		update.UpdateType = gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_UNSPECIFIED
		_, err := SerializeRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "update_type must be specified")
	})
}

func TestDeserializeRoutingUpdate(t *testing.T) {
	t.Parallel()

	t.Run("valid serialized data", func(t *testing.T) {
		original := createValidUpdate()
		data, err := SerializeRoutingUpdate(original)
		require.NoError(t, err)

		deserialized, err := DeserializeRoutingUpdate(data)
		require.NoError(t, err)
		require.NotNil(t, deserialized)
		require.Equal(t, original.GetPartitionKey().GetValue(), deserialized.GetPartitionKey().GetValue())
		require.Equal(t, original.GetTerm(), deserialized.GetTerm())
		require.Equal(t, original.GetIndex(), deserialized.GetIndex())
		require.Equal(t, original.GetLeaderId(), deserialized.GetLeaderId())
		require.Equal(t, original.GetRelativePath(), deserialized.GetRelativePath())
		require.Equal(t, original.GetUpdateType(), deserialized.GetUpdateType())
		require.Len(t, deserialized.GetReplicas(), len(original.GetReplicas()))
	})

	t.Run("empty data", func(t *testing.T) {
		_, err := DeserializeRoutingUpdate([]byte{})
		require.Error(t, err)
		require.Contains(t, err.Error(), "empty routing update data")
	})

	t.Run("corrupted data", func(t *testing.T) {
		_, err := DeserializeRoutingUpdate([]byte{0x00, 0x01, 0x02, 0xFF, 0xFF})
		require.Error(t, err)
		require.Contains(t, err.Error(), "failed to unmarshal routing update")
	})

	t.Run("data exceeds max size", func(t *testing.T) {
		largeData := make([]byte, MaxMessageSize+1)
		_, err := DeserializeRoutingUpdate(largeData)
		require.Error(t, err)
		require.Contains(t, err.Error(), "exceeds maximum")
	})

	t.Run("deserialized invalid message", func(t *testing.T) {
		// Serialize an invalid update by bypassing validation
		update := &gitalypb.GossipRoutingTableUpdate{
			// Missing required fields
			UpdateType: gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_CREATED,
		}
		data, err := SerializeRoutingUpdate(update)
		require.Error(t, err) // Should fail validation
		require.Nil(t, data)
	})
}

func TestValidateRoutingUpdate(t *testing.T) {
	t.Parallel()

	t.Run("valid update - CREATED", func(t *testing.T) {
		update := createValidUpdate()
		update.UpdateType = gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_CREATED
		require.NoError(t, ValidateRoutingUpdate(update))
	})

	t.Run("valid update - UPDATED", func(t *testing.T) {
		update := createValidUpdate()
		update.UpdateType = gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_UPDATED
		require.NoError(t, ValidateRoutingUpdate(update))
	})

	t.Run("valid update - REMOVED", func(t *testing.T) {
		update := createValidUpdate()
		update.UpdateType = gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_REMOVED
		update.Replicas = nil    // Replicas not required for REMOVED
		update.RelativePath = "" // Path not required for REMOVED
		update.LeaderId = 0      // Leader ID should be 0 for REMOVED
		require.NoError(t, ValidateRoutingUpdate(update))
	})

	t.Run("nil update", func(t *testing.T) {
		err := ValidateRoutingUpdate(nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "routing update is nil")
	})

	t.Run("missing partition key", func(t *testing.T) {
		update := createValidUpdate()
		update.PartitionKey = nil
		err := ValidateRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "partition_key is required")
	})

	t.Run("empty partition key value", func(t *testing.T) {
		update := createValidUpdate()
		update.PartitionKey.Value = ""
		err := ValidateRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "partition_key.value is required")
	})

	t.Run("unspecified update type", func(t *testing.T) {
		update := createValidUpdate()
		update.UpdateType = gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_UNSPECIFIED
		err := ValidateRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "update_type must be specified")
	})

	t.Run("empty replicas for CREATED", func(t *testing.T) {
		update := createValidUpdate()
		update.UpdateType = gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_CREATED
		update.Replicas = nil
		err := ValidateRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "replicas list is required")
	})

	t.Run("empty relative path for CREATED", func(t *testing.T) {
		update := createValidUpdate()
		update.UpdateType = gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_CREATED
		update.RelativePath = ""
		err := ValidateRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "relative_path is required")
	})

	t.Run("leader not in replicas list", func(t *testing.T) {
		update := createValidUpdate()
		update.LeaderId = 9999 // Non-existent member ID
		err := ValidateRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "leader_id 9999 not found in replicas list")
	})

	t.Run("invalid replica", func(t *testing.T) {
		update := createValidUpdate()
		update.Replicas[0].MemberId = 0 // Invalid member ID
		err := ValidateRoutingUpdate(update)
		require.Error(t, err)
		require.Contains(t, err.Error(), "invalid replica")
		require.Contains(t, err.Error(), "member_id is required")
	})
}

func TestValidateReplica(t *testing.T) {
	t.Parallel()

	t.Run("valid replica", func(t *testing.T) {
		replica := createValidReplica(1)
		require.NoError(t, validateReplica(replica))
	})

	t.Run("nil replica", func(t *testing.T) {
		err := validateReplica(nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "replica is nil")
	})

	t.Run("missing partition key", func(t *testing.T) {
		replica := createValidReplica(1)
		replica.PartitionKey = nil
		err := validateReplica(replica)
		require.Error(t, err)
		require.Contains(t, err.Error(), "partition_key is required")
	})

	t.Run("empty partition key value", func(t *testing.T) {
		replica := createValidReplica(1)
		replica.PartitionKey.Value = ""
		err := validateReplica(replica)
		require.Error(t, err)
		require.Contains(t, err.Error(), "partition_key.value is required")
	})

	t.Run("zero member ID", func(t *testing.T) {
		replica := createValidReplica(1)
		replica.MemberId = 0
		err := validateReplica(replica)
		require.Error(t, err)
		require.Contains(t, err.Error(), "member_id is required")
	})

	t.Run("empty storage name", func(t *testing.T) {
		replica := createValidReplica(1)
		replica.StorageName = ""
		err := validateReplica(replica)
		require.Error(t, err)
		require.Contains(t, err.Error(), "storage_name is required")
	})

	t.Run("unspecified replica type", func(t *testing.T) {
		replica := createValidReplica(1)
		replica.Type = gitalypb.ReplicaID_REPLICA_TYPE_UNSPECIFIED
		err := validateReplica(replica)
		require.Error(t, err)
		require.Contains(t, err.Error(), "replica type must be specified")
	})

	t.Run("empty metadata address is allowed", func(t *testing.T) {
		replica := createValidReplica(1)
		replica.Metadata = &gitalypb.ReplicaID_Metadata{Address: ""}
		// Should not error - empty address is allowed for nodes not yet joined
		require.NoError(t, validateReplica(replica))
	})
}

func TestNewRoutingUpdate(t *testing.T) {
	t.Parallel()

	partitionKey := &gitalypb.RaftPartitionKey{Value: "partition-123"}
	replicas := []*gitalypb.ReplicaID{createValidReplica(1), createValidReplica(2)}
	term := uint64(5)
	index := uint64(100)
	leaderID := uint64(1)
	relativePath := "@hashed/ab/cd/abcd1234.git"
	updateType := gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_CREATED

	before := time.Now().UnixNano()
	update := NewRoutingUpdate(partitionKey, replicas, term, index, leaderID, relativePath, updateType)
	after := time.Now().UnixNano()

	require.NotNil(t, update)
	require.Equal(t, partitionKey, update.GetPartitionKey())
	require.Equal(t, replicas, update.GetReplicas())
	require.Equal(t, term, update.GetTerm())
	require.Equal(t, index, update.GetIndex())
	require.Equal(t, leaderID, update.GetLeaderId())
	require.Equal(t, relativePath, update.GetRelativePath())
	require.Equal(t, updateType, update.GetUpdateType())
	require.GreaterOrEqual(t, update.GetTimestampNanos(), before)
	require.LessOrEqual(t, update.GetTimestampNanos(), after)
}

func TestIsNewer(t *testing.T) {
	t.Parallel()

	base := createValidUpdate()
	base.Term = 5
	base.Index = 100

	t.Run("higher term is newer", func(t *testing.T) {
		newer := createValidUpdate()
		newer.Term = 6
		newer.Index = 50 // Even with lower index

		require.True(t, IsNewer(newer, base))
		require.False(t, IsNewer(base, newer))
	})

	t.Run("same term, higher index is newer", func(t *testing.T) {
		newer := createValidUpdate()
		newer.Term = 5
		newer.Index = 150

		require.True(t, IsNewer(newer, base))
		require.False(t, IsNewer(base, newer))
	})

	t.Run("same term, same index is not newer", func(t *testing.T) {
		same := createValidUpdate()
		same.Term = 5
		same.Index = 100

		require.False(t, IsNewer(same, base))
		require.False(t, IsNewer(base, same))
	})

	t.Run("same term, lower index is not newer", func(t *testing.T) {
		older := createValidUpdate()
		older.Term = 5
		older.Index = 50

		require.False(t, IsNewer(older, base))
		require.True(t, IsNewer(base, older))
	})

	t.Run("lower term is not newer", func(t *testing.T) {
		older := createValidUpdate()
		older.Term = 4
		older.Index = 200 // Even with higher index

		require.False(t, IsNewer(older, base))
		require.True(t, IsNewer(base, older))
	})
}

func TestMaxMessageSize(t *testing.T) {
	t.Parallel()

	t.Run("serialize large update with many replicas", func(t *testing.T) {
		update := createValidUpdate()

		// Add many replicas to approach size limit
		// Each replica is roughly 100-200 bytes
		for i := 0; i < 1000; i++ {
			replica := createValidReplica(uint64(i + 10))
			// Make storage names longer to increase size
			replica.StorageName = strings.Repeat("storage-", 10) + string(rune(i))
			update.Replicas = append(update.Replicas, replica)
		}

		data, err := SerializeRoutingUpdate(update)
		require.NoError(t, err)
		require.Less(t, len(data), MaxMessageSize)
	})

	t.Run("reject oversized message", func(t *testing.T) {
		// Create a message that would exceed the limit
		// This is a theoretical test - in practice, we'd need to construct
		// a message that's actually larger than 1MB
		data := make([]byte, MaxMessageSize+1)
		_, err := DeserializeRoutingUpdate(data)
		require.Error(t, err)
		require.Contains(t, err.Error(), "exceeds maximum")
	})
}

func TestSerializationRoundTrip(t *testing.T) {
	t.Parallel()

	testCases := []struct {
		name   string
		update *gitalypb.GossipRoutingTableUpdate
	}{
		{
			name:   "single replica",
			update: createValidUpdate(),
		},
		{
			name: "multiple replicas",
			update: func() *gitalypb.GossipRoutingTableUpdate {
				u := createValidUpdate()
				u.Replicas = append(u.Replicas, createValidReplica(2), createValidReplica(3))
				return u
			}(),
		},
		{
			name: "no leader",
			update: func() *gitalypb.GossipRoutingTableUpdate {
				u := createValidUpdate()
				u.LeaderId = 0
				return u
			}(),
		},
		{
			name: "REMOVED type",
			update: func() *gitalypb.GossipRoutingTableUpdate {
				u := createValidUpdate()
				u.UpdateType = gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_REMOVED
				u.Replicas = nil
				u.RelativePath = ""
				return u
			}(),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			// Serialize
			data, err := SerializeRoutingUpdate(tc.update)
			require.NoError(t, err)

			// Deserialize
			deserialized, err := DeserializeRoutingUpdate(data)
			require.NoError(t, err)

			// Compare
			require.Equal(t, tc.update.GetPartitionKey().GetValue(), deserialized.GetPartitionKey().GetValue())
			require.Equal(t, tc.update.GetTerm(), deserialized.GetTerm())
			require.Equal(t, tc.update.GetIndex(), deserialized.GetIndex())
			require.Equal(t, tc.update.GetLeaderId(), deserialized.GetLeaderId())
			require.Equal(t, tc.update.GetRelativePath(), deserialized.GetRelativePath())
			require.Equal(t, tc.update.GetUpdateType(), deserialized.GetUpdateType())
			require.Len(t, deserialized.GetReplicas(), len(tc.update.GetReplicas()))
		})
	}
}

func TestSerializationStability(t *testing.T) {
	t.Parallel()

	update := createValidUpdate()

	// Serialize the same update multiple times
	data1, err := SerializeRoutingUpdate(update)
	require.NoError(t, err)

	data2, err := SerializeRoutingUpdate(update)
	require.NoError(t, err)

	// Should produce identical bytes (protobuf is deterministic for same input)
	require.True(t, bytes.Equal(data1, data2))
}

// Helper functions

func createValidUpdate() *gitalypb.GossipRoutingTableUpdate {
	return &gitalypb.GossipRoutingTableUpdate{
		PartitionKey:   &gitalypb.RaftPartitionKey{Value: "partition-abc123"},
		Replicas:       []*gitalypb.ReplicaID{createValidReplica(1)},
		Term:           10,
		Index:          1000,
		LeaderId:       1,
		RelativePath:   "@hashed/ab/cd/abcd1234.git",
		UpdateType:     gitalypb.GossipRoutingTableUpdate_UPDATE_TYPE_CREATED,
		TimestampNanos: time.Now().UnixNano(),
	}
}

func createValidReplica(memberID uint64) *gitalypb.ReplicaID {
	return &gitalypb.ReplicaID{
		PartitionKey: &gitalypb.RaftPartitionKey{Value: "partition-abc123"},
		MemberId:     memberID,
		StorageName:  "default",
		Metadata: &gitalypb.ReplicaID_Metadata{
			Address: "gitaly-1.example.com:8075",
		},
		Type: gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
	}
}
