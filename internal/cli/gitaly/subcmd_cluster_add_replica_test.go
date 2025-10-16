package gitaly

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/service"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testserver"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

const (
	storageOne = "storage-1"
	storageTwo = "storage-2"
)

// TestClusterCommand_Registration verifies that the cluster command is registered in the app.
func TestClusterCommand_Registration(t *testing.T) {
	app := NewApp()

	var found bool
	for _, cmd := range app.Commands {
		if cmd.Name == "cluster" {
			found = true
			require.Equal(t, "manage Raft cluster operations", cmd.Usage)
			require.NotEmpty(t, cmd.Commands, "cluster command should have subcommands")

			// Verify add-replica subcommand exists
			var addReplicaFound bool
			for _, subcmd := range cmd.Commands {
				if subcmd.Name == "add-replica" {
					addReplicaFound = true
					require.Equal(t, "add a new replica to an existing Raft partition", subcmd.Usage)
					break
				}
			}
			require.True(t, addReplicaFound, "add-replica subcommand should be registered")
			break
		}
	}

	require.True(t, found, "cluster command should be registered in app")
}

// TestParseReplicaType tests the parseReplicaType function.
func TestParseReplicaType(t *testing.T) {
	testCases := []struct {
		desc        string
		input       string
		expected    gitalypb.ReplicaID_ReplicaType
		expectedErr string
	}{
		{
			desc:     "empty string defaults to learner",
			input:    "",
			expected: gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
		},
		{
			desc:     "learner lowercase",
			input:    "learner",
			expected: gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
		},
		{
			desc:     "learner uppercase",
			input:    "LEARNER",
			expected: gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
		},
		{
			desc:     "learner mixed case",
			input:    "Learner",
			expected: gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
		},
		{
			desc:     "voter lowercase",
			input:    "voter",
			expected: gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
		},
		{
			desc:     "voter uppercase",
			input:    "VOTER",
			expected: gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
		},
		{
			desc:     "voter with spaces",
			input:    "  voter  ",
			expected: gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
		},
		{
			desc:        "invalid type",
			input:       "invalid",
			expected:    gitalypb.ReplicaID_REPLICA_TYPE_UNSPECIFIED,
			expectedErr: "invalid replica type",
		},
		{
			desc:        "unknown type",
			input:       "follower",
			expected:    gitalypb.ReplicaID_REPLICA_TYPE_UNSPECIFIED,
			expectedErr: "invalid replica type",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			result, err := parseReplicaType(tc.input)

			if tc.expectedErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectedErr)
			} else {
				require.NoError(t, err)
			}

			require.Equal(t, tc.expected, result)
		})
	}
}

// TestFormatReplicaType tests the formatReplicaType function.
func TestFormatReplicaType(t *testing.T) {
	testCases := []struct {
		input    gitalypb.ReplicaID_ReplicaType
		expected string
	}{
		{
			input:    gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
			expected: "REPLICA_TYPE_VOTER",
		},
		{
			input:    gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
			expected: "REPLICA_TYPE_LEARNER",
		},
		{
			input:    gitalypb.ReplicaID_REPLICA_TYPE_UNSPECIFIED,
			expected: "REPLICA_TYPE_UNSPECIFIED",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.expected, func(t *testing.T) {
			result := formatReplicaType(tc.input)
			require.Equal(t, tc.expected, result)
		})
	}
}

// TestDisplayAddReplicaResult tests the displayAddReplicaResult function.
func TestDisplayAddReplicaResult(t *testing.T) {
	t.Run("successful display", func(t *testing.T) {
		var buf bytes.Buffer

		resp := &gitalypb.AddReplicaResponse{
			NewReplicaId: &gitalypb.ReplicaID{
				StorageName: "storage-2",
				MemberId:    456,
				Type:        gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
			},
			PartitionInfo: &gitalypb.RaftClusterInfoResponse{
				Replicas: []*gitalypb.RaftClusterInfoResponse_ReplicaStatus{
					{},
					{},
					{},
				},
				LeaderId: 123,
				Term:     5,
				Index:    1234,
			},
		}

		err := displayAddReplicaResult(&buf, resp)
		require.NoError(t, err)

		output := buf.String()
		require.Contains(t, output, "New Replica:")
		require.Contains(t, output, "Storage: storage-2")
		require.Contains(t, output, "Member ID: 456")
		require.Contains(t, output, "Type: REPLICA_TYPE_LEARNER")
		require.Contains(t, output, "Updated Partition:")
		require.Contains(t, output, "Total Replicas: 3")
		require.Contains(t, output, "Leader: member-123")
	})

	t.Run("nil response", func(t *testing.T) {
		var buf bytes.Buffer
		err := displayAddReplicaResult(&buf, nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "nil response")
	})

	t.Run("missing new replica id", func(t *testing.T) {
		var buf bytes.Buffer
		resp := &gitalypb.AddReplicaResponse{}
		err := displayAddReplicaResult(&buf, resp)
		require.Error(t, err)
		require.Contains(t, err.Error(), "missing new_replica_id")
	})
}

// TestEnhanceAddReplicaError tests the enhanceAddReplicaError function.
func TestEnhanceAddReplicaError(t *testing.T) {
	testCases := []struct {
		desc            string
		inputErr        error
		expectedStrings []string
	}{
		{
			desc:     "partition not found",
			inputErr: fmt.Errorf("partition not found"),
			expectedStrings: []string{
				"partition not found",
				"does not exist on this node",
				"Verify partition key is correct",
			},
		},
		{
			desc:     "already has replica",
			inputErr: fmt.Errorf("storage already has a replica"),
			expectedStrings: []string{
				"already has a replica",
				"already has a replica in this partition",
				"Remove existing replica first",
			},
		},
		{
			desc:     "already exists",
			inputErr: fmt.Errorf("member already exists"),
			expectedStrings: []string{
				"already exists",
				"already has a replica in this partition",
			},
		},
		{
			desc:     "not the leader",
			inputErr: fmt.Errorf("not the partition leader"),
			expectedStrings: []string{
				"not the partition leader",
				"must be performed on the partition leader",
				"Connect to the leader node",
			},
		},
		{
			desc:     "not leader variant",
			inputErr: fmt.Errorf("not leader"),
			expectedStrings: []string{
				"not leader",
				"must be performed on the partition leader",
			},
		},
		{
			desc:     "target storage not found",
			inputErr: fmt.Errorf("target_storage not found"),
			expectedStrings: []string{
				"target_storage not found",
				"not found in configuration",
				"Check that target storage is configured",
			},
		},
		{
			desc:            "other error unchanged",
			inputErr:        fmt.Errorf("some other error"),
			expectedStrings: []string{"some other error"},
		},
		{
			desc:     "nil error",
			inputErr: nil,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			result := enhanceAddReplicaError(tc.inputErr)

			if tc.inputErr == nil {
				require.Nil(t, result)
				return
			}

			require.Error(t, result)
			for _, expectedStr := range tc.expectedStrings {
				require.Contains(t, result.Error(), expectedStr)
			}
		})
	}
}

// TestClusterAddReplica_FlagValidation tests flag validation without running the full command.
func TestClusterAddReplica_FlagValidation(t *testing.T) {
	t.Parallel()

	cfg := testcfg.Build(t, testcfg.WithStorages(storageOne, storageTwo))
	testcfg.BuildGitaly(t, cfg)

	configPath := testcfg.WriteTemporaryGitalyConfigFile(t, cfg)

	testCases := []struct {
		desc        string
		args        []string
		expectedErr string
	}{
		{
			desc: "missing partition-key",
			args: []string{
				"cluster", "add-replica",
				"--target-storage", storageTwo,
				"--target-address", "unix:/tmp/test.socket",
				"--config", configPath,
			},
			expectedErr: "Required flag \"partition-key\" not set",
		},
		{
			desc: "missing target-storage",
			args: []string{
				"cluster", "add-replica",
				"--partition-key", "abc123",
				"--target-address", "unix:/tmp/test.socket",
				"--config", configPath,
			},
			expectedErr: "Required flag \"target-storage\" not set",
		},
		{
			desc: "missing target-address",
			args: []string{
				"cluster", "add-replica",
				"--partition-key", "abc123",
				"--target-storage", storageTwo,
				"--config", configPath,
			},
			expectedErr: "Required flag \"target-address\" not set",
		},
		{
			desc: "missing config",
			args: []string{
				"cluster", "add-replica",
				"--partition-key", "abc123",
				"--target-storage", storageTwo,
				"--target-address", "unix:/tmp/test.socket",
			},
			expectedErr: "Required flag \"config\" not set",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			cmd := exec.Command(cfg.BinaryPath("gitaly"), tc.args...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr

			err := cmd.Run()
			require.Error(t, err)
			require.Contains(t, stderr.String(), tc.expectedErr)
		})
	}
}

// TestClusterAddReplica_Success tests successful replica addition with a real gRPC server.
func TestClusterAddReplica_Success(t *testing.T) {
	t.Parallel()

	// Create Raft-enabled test server with mock AddReplica handler
	cfg := testcfg.Build(t, testcfg.WithStorages(storageOne, storageTwo))
	testcfg.BuildGitaly(t, cfg)

	partitionKey := &gitalypb.RaftPartitionKey{Value: "test-partition-key-abc123"}

	// Mock RaftService implementation for testing
	mockRaftService := &mockRaftServiceServer{
		addReplicaFunc: func(ctx context.Context, req *gitalypb.AddReplicaRequest) (*gitalypb.AddReplicaResponse, error) {
			// Validate request
			require.Equal(t, partitionKey.GetValue(), req.GetPartitionKey().GetValue())
			require.Equal(t, storageTwo, req.GetTargetStorage())

			return &gitalypb.AddReplicaResponse{
				NewReplicaId: &gitalypb.ReplicaID{
					PartitionKey: partitionKey,
					MemberId:     456,
					StorageName:  storageTwo,
					Type:         req.GetReplicaType(),
				},
				PartitionInfo: &gitalypb.RaftClusterInfoResponse{
					PartitionKey: partitionKey,
					Replicas: []*gitalypb.RaftClusterInfoResponse_ReplicaStatus{
						{},
						{},
					},
					LeaderId: 123,
					Term:     5,
					Index:    1234,
				},
				ReplicaType: req.GetReplicaType(),
			}, nil
		},
	}

	serverSocketPath := testserver.RunGitalyServer(t, cfg, func(srv *grpc.Server, deps *service.Dependencies) {
		gitalypb.RegisterRaftServiceServer(srv, mockRaftService)
	}, testserver.WithDisablePraefect())

	cfg.SocketPath = strings.TrimPrefix(serverSocketPath, "unix://")
	configPath := testcfg.WriteTemporaryGitalyConfigFile(t, cfg)

	testCases := []struct {
		desc         string
		replicaType  string
		expectedType gitalypb.ReplicaID_ReplicaType
	}{
		{
			desc:         "add learner replica (default)",
			replicaType:  "",
			expectedType: gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
		},
		{
			desc:         "add learner replica (explicit)",
			replicaType:  "learner",
			expectedType: gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
		},
		{
			desc:         "add voter replica",
			replicaType:  "voter",
			expectedType: gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			args := []string{
				"cluster", "add-replica",
				"--partition-key", partitionKey.GetValue(),
				"--target-storage", storageTwo,
				"--target-address", serverSocketPath,
				"--config", configPath,
			}
			if tc.replicaType != "" {
				args = append(args, "--replica-type", tc.replicaType)
			}

			cmd := exec.Command(cfg.BinaryPath("gitaly"), args...)
			var stdout, stderr bytes.Buffer
			cmd.Stdout = &stdout
			cmd.Stderr = &stderr

			err := cmd.Run()
			require.NoError(t, err, "stderr: %s", stderr.String())

			output := stdout.String()
			require.Contains(t, output, "✓ Replica added successfully!")
			require.Contains(t, output, "Storage: "+storageTwo)
			require.Contains(t, output, "Member ID: 456")
			require.Contains(t, output, "Total Replicas: 2")
		})
	}
}

// TestClusterAddReplica_Errors tests error scenarios.
func TestClusterAddReplica_Errors(t *testing.T) {
	t.Parallel()

	cfg := testcfg.Build(t, testcfg.WithStorages(storageOne, storageTwo))
	testcfg.BuildGitaly(t, cfg)

	partitionKey := &gitalypb.RaftPartitionKey{Value: "test-partition-key"}

	testCases := []struct {
		desc            string
		mockError       error
		expectedStrings []string
	}{
		{
			desc:      "partition not found",
			mockError: status.Error(codes.NotFound, "partition not found"),
			expectedStrings: []string{
				"partition not found",
				"does not exist on this node",
			},
		},
		{
			desc:      "already has replica",
			mockError: status.Error(codes.AlreadyExists, "storage already has a replica"),
			expectedStrings: []string{
				"already has a replica",
				"already has a replica in this partition",
			},
		},
		{
			desc:      "not leader",
			mockError: status.Error(codes.FailedPrecondition, "not the partition leader"),
			expectedStrings: []string{
				"not the partition leader",
				"must be performed on the partition leader",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			mockRaftService := &mockRaftServiceServer{
				addReplicaFunc: func(ctx context.Context, req *gitalypb.AddReplicaRequest) (*gitalypb.AddReplicaResponse, error) {
					return nil, tc.mockError
				},
			}

			serverSocketPath := testserver.RunGitalyServer(t, cfg, func(srv *grpc.Server, deps *service.Dependencies) {
				gitalypb.RegisterRaftServiceServer(srv, mockRaftService)
			}, testserver.WithDisablePraefect())

			cfg.SocketPath = strings.TrimPrefix(serverSocketPath, "unix://")
			configPath := testcfg.WriteTemporaryGitalyConfigFile(t, cfg)

			args := []string{
				"cluster", "add-replica",
				"--partition-key", partitionKey.GetValue(),
				"--target-storage", storageTwo,
				"--target-address", serverSocketPath,
				"--config", configPath,
			}

			cmd := exec.Command(cfg.BinaryPath("gitaly"), args...)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr

			err := cmd.Run()
			require.Error(t, err)

			output := stderr.String()
			for _, expectedStr := range tc.expectedStrings {
				require.Contains(t, output, expectedStr)
			}
		})
	}
}

// mockRaftServiceServer is a mock implementation of RaftServiceServer for testing.
type mockRaftServiceServer struct {
	gitalypb.UnimplementedRaftServiceServer
	addReplicaFunc func(context.Context, *gitalypb.AddReplicaRequest) (*gitalypb.AddReplicaResponse, error)
}

func (m *mockRaftServiceServer) AddReplica(ctx context.Context, req *gitalypb.AddReplicaRequest) (*gitalypb.AddReplicaResponse, error) {
	if m.addReplicaFunc != nil {
		return m.addReplicaFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}
