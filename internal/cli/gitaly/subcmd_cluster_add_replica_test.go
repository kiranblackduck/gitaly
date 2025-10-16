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
		getClusterInfoFunc: func(req *gitalypb.RaftClusterInfoRequest, stream grpc.ServerStreamingServer[gitalypb.RaftClusterInfoResponse]) error {
			// Send current partition state
			return stream.Send(&gitalypb.RaftClusterInfoResponse{
				PartitionKey: partitionKey,
				ClusterId:    "test-cluster",
				Term:         5,
				Index:        1234,
				LeaderId:     123,
				Replicas: []*gitalypb.RaftClusterInfoResponse_ReplicaStatus{
					{
						ReplicaId: &gitalypb.ReplicaID{
							StorageName: storageOne,
							MemberId:    123,
							Type:        gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
						},
						IsHealthy:  true,
						MatchIndex: 1234,
					},
				},
			})
		},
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
						{
							ReplicaId: &gitalypb.ReplicaID{
								StorageName: storageOne,
								MemberId:    123,
								Type:        gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
							},
							IsHealthy:  true,
							MatchIndex: 1234,
						},
						{
							ReplicaId: &gitalypb.ReplicaID{
								StorageName: storageTwo,
								MemberId:    456,
								Type:        req.GetReplicaType(),
							},
							IsHealthy:  true,
							MatchIndex: 1234,
						},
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
				"--force",              // Skip confirmation prompt in tests
				"--sync-timeout", "1s", // Short timeout for tests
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
				getClusterInfoFunc: func(req *gitalypb.RaftClusterInfoRequest, stream grpc.ServerStreamingServer[gitalypb.RaftClusterInfoResponse]) error {
					// Always return partition info for GetClusterInfo
					return stream.Send(&gitalypb.RaftClusterInfoResponse{
						PartitionKey: partitionKey,
						ClusterId:    "test-cluster",
						Term:         5,
						Index:        1234,
						LeaderId:     123,
						Replicas: []*gitalypb.RaftClusterInfoResponse_ReplicaStatus{
							{
								ReplicaId: &gitalypb.ReplicaID{
									StorageName: storageOne,
									MemberId:    123,
									Type:        gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
								},
								IsHealthy: true,
							},
						},
					})
				},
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
				"--force", // Skip confirmation prompt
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
	addReplicaFunc     func(context.Context, *gitalypb.AddReplicaRequest) (*gitalypb.AddReplicaResponse, error)
	getClusterInfoFunc func(*gitalypb.RaftClusterInfoRequest, grpc.ServerStreamingServer[gitalypb.RaftClusterInfoResponse]) error
}

func (m *mockRaftServiceServer) AddReplica(ctx context.Context, req *gitalypb.AddReplicaRequest) (*gitalypb.AddReplicaResponse, error) {
	if m.addReplicaFunc != nil {
		return m.addReplicaFunc(ctx, req)
	}
	return nil, status.Error(codes.Unimplemented, "not implemented")
}

func (m *mockRaftServiceServer) GetClusterInfo(req *gitalypb.RaftClusterInfoRequest, stream grpc.ServerStreamingServer[gitalypb.RaftClusterInfoResponse]) error {
	if m.getClusterInfoFunc != nil {
		return m.getClusterInfoFunc(req, stream)
	}
	return status.Error(codes.Unimplemented, "not implemented")
}

// D2 Tests: Confirmation and Synchronization Features

// TestPromptConfirmation tests the promptConfirmation function.
func TestPromptConfirmation(t *testing.T) {
	testCases := []struct {
		desc        string
		input       string
		expected    bool
		expectedErr string
	}{
		{
			desc:     "yes response",
			input:    "yes\n",
			expected: true,
		},
		{
			desc:     "y response",
			input:    "y\n",
			expected: true,
		},
		{
			desc:     "YES uppercase",
			input:    "YES\n",
			expected: true,
		},
		{
			desc:     "no response",
			input:    "no\n",
			expected: false,
		},
		{
			desc:     "n response",
			input:    "n\n",
			expected: false,
		},
		{
			desc:     "NO uppercase",
			input:    "NO\n",
			expected: false,
		},
		{
			desc:     "yes with spaces",
			input:    "  yes  \n",
			expected: true,
		},
		{
			desc:        "invalid response",
			input:       "maybe\n",
			expected:    false,
			expectedErr: "invalid response",
		},
		{
			desc:        "empty input",
			input:       "\n",
			expected:    false,
			expectedErr: "invalid response",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			reader := strings.NewReader(tc.input)
			var writer bytes.Buffer

			result, err := promptConfirmation(reader, &writer, "Test message")

			if tc.expectedErr != "" {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.expectedErr)
			} else {
				require.NoError(t, err)
			}

			require.Equal(t, tc.expected, result)
			require.Contains(t, writer.String(), "Test message")
		})
	}
}

// TestIsReplicaSynced tests the isReplicaSynced function.
func TestIsReplicaSynced(t *testing.T) {
	testCases := []struct {
		desc         string
		matchIndex   uint64
		leaderIndex  uint64
		expectSynced bool
	}{
		{
			desc:         "exact match",
			matchIndex:   100,
			leaderIndex:  100,
			expectSynced: true,
		},
		{
			desc:         "within threshold",
			matchIndex:   95,
			leaderIndex:  100,
			expectSynced: true,
		},
		{
			desc:         "at threshold boundary",
			matchIndex:   90,
			leaderIndex:  100,
			expectSynced: true,
		},
		{
			desc:         "just outside threshold",
			matchIndex:   89,
			leaderIndex:  100,
			expectSynced: false,
		},
		{
			desc:         "far behind",
			matchIndex:   50,
			leaderIndex:  100,
			expectSynced: false,
		},
		{
			desc:         "small leader index - synced",
			matchIndex:   5,
			leaderIndex:  5,
			expectSynced: true,
		},
		{
			desc:         "small leader index - not synced",
			matchIndex:   3,
			leaderIndex:  5,
			expectSynced: false,
		},
		{
			desc:         "zero leader index",
			matchIndex:   0,
			leaderIndex:  0,
			expectSynced: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			status := &gitalypb.RaftClusterInfoResponse_ReplicaStatus{
				MatchIndex: tc.matchIndex,
			}

			result := isReplicaSynced(status, tc.leaderIndex)
			require.Equal(t, tc.expectSynced, result)
		})
	}
}

// TestFindReplicaStatus tests the findReplicaStatus function.
func TestFindReplicaStatus(t *testing.T) {
	replicas := []*gitalypb.RaftClusterInfoResponse_ReplicaStatus{
		{
			ReplicaId: &gitalypb.ReplicaID{
				StorageName: "storage-1",
				MemberId:    123,
			},
		},
		{
			ReplicaId: &gitalypb.ReplicaID{
				StorageName: "storage-2",
				MemberId:    456,
			},
		},
		{
			ReplicaId: &gitalypb.ReplicaID{
				StorageName: "storage-3",
				MemberId:    789,
			},
		},
	}

	info := &gitalypb.RaftClusterInfoResponse{
		Replicas: replicas,
	}

	t.Run("found - first replica", func(t *testing.T) {
		result := findReplicaStatus(info, "storage-1")
		require.NotNil(t, result)
		require.Equal(t, uint64(123), result.GetReplicaId().GetMemberId())
	})

	t.Run("found - middle replica", func(t *testing.T) {
		result := findReplicaStatus(info, "storage-2")
		require.NotNil(t, result)
		require.Equal(t, uint64(456), result.GetReplicaId().GetMemberId())
	})

	t.Run("found - last replica", func(t *testing.T) {
		result := findReplicaStatus(info, "storage-3")
		require.NotNil(t, result)
		require.Equal(t, uint64(789), result.GetReplicaId().GetMemberId())
	})

	t.Run("not found", func(t *testing.T) {
		result := findReplicaStatus(info, "storage-4")
		require.Nil(t, result)
	})

	t.Run("empty replicas list", func(t *testing.T) {
		emptyInfo := &gitalypb.RaftClusterInfoResponse{
			Replicas: []*gitalypb.RaftClusterInfoResponse_ReplicaStatus{},
		}
		result := findReplicaStatus(emptyInfo, "storage-1")
		require.Nil(t, result)
	})
}

// TestDisplaySyncProgress tests the displaySyncProgress function.
func TestDisplaySyncProgress(t *testing.T) {
	t.Run("normal progress", func(t *testing.T) {
		var buf bytes.Buffer
		err := displaySyncProgress(&buf, 50, 100)
		require.NoError(t, err)

		output := buf.String()
		require.Contains(t, output, "50/100")
		require.Contains(t, output, "50.0%")
	})

	t.Run("complete", func(t *testing.T) {
		var buf bytes.Buffer
		err := displaySyncProgress(&buf, 100, 100)
		require.NoError(t, err)

		output := buf.String()
		require.Contains(t, output, "100/100")
		require.Contains(t, output, "100.0%")
	})

	t.Run("zero total", func(t *testing.T) {
		var buf bytes.Buffer
		err := displaySyncProgress(&buf, 0, 0)
		require.NoError(t, err)

		output := buf.String()
		require.Contains(t, output, "0/0")
		require.Contains(t, output, "100.0%")
	})

	t.Run("partial progress", func(t *testing.T) {
		var buf bytes.Buffer
		err := displaySyncProgress(&buf, 750, 1000)
		require.NoError(t, err)

		output := buf.String()
		require.Contains(t, output, "750/1000")
		require.Contains(t, output, "75.0%")
	})
}

// TestDisplayCurrentPartitionState tests the displayCurrentPartitionState function.
func TestDisplayCurrentPartitionState(t *testing.T) {
	t.Run("complete partition info", func(t *testing.T) {
		var buf bytes.Buffer

		info := &gitalypb.RaftClusterInfoResponse{
			PartitionKey: &gitalypb.RaftPartitionKey{Value: "test-partition-abc123"},
			ClusterId:    "gitaly-production",
			Term:         5,
			Index:        1234,
			LeaderId:     123,
			Replicas: []*gitalypb.RaftClusterInfoResponse_ReplicaStatus{
				{
					ReplicaId: &gitalypb.ReplicaID{
						StorageName: "storage-1",
						MemberId:    123,
						Type:        gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
					},
					IsLeader:  true,
					IsHealthy: true,
				},
				{
					ReplicaId: &gitalypb.ReplicaID{
						StorageName: "storage-2",
						MemberId:    456,
						Type:        gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
					},
					IsLeader:  false,
					IsHealthy: false,
				},
			},
		}

		err := displayCurrentPartitionState(&buf, info)
		require.NoError(t, err)

		output := buf.String()
		require.Contains(t, output, "Partition Key: test-partition-abc123")
		require.Contains(t, output, "Cluster ID: gitaly-production")
		require.Contains(t, output, "Term: 5")
		require.Contains(t, output, "Index: 1234")
		require.Contains(t, output, "Leader Member ID: 123")
		require.Contains(t, output, "Total Replicas: 2")
		require.Contains(t, output, "storage-1 (member-123)")
		require.Contains(t, output, "Leader")
		require.Contains(t, output, "Healthy")
		require.Contains(t, output, "storage-2 (member-456)")
		require.Contains(t, output, "Follower")
		require.Contains(t, output, "Unhealthy")
	})

	t.Run("nil cluster info", func(t *testing.T) {
		var buf bytes.Buffer
		err := displayCurrentPartitionState(&buf, nil)
		require.Error(t, err)
		require.Contains(t, err.Error(), "nil cluster info")
	})

	t.Run("no replicas", func(t *testing.T) {
		var buf bytes.Buffer

		info := &gitalypb.RaftClusterInfoResponse{
			PartitionKey: &gitalypb.RaftPartitionKey{Value: "test-key"},
			ClusterId:    "test-cluster",
			Term:         1,
			Index:        10,
			LeaderId:     0,
			Replicas:     []*gitalypb.RaftClusterInfoResponse_ReplicaStatus{},
		}

		err := displayCurrentPartitionState(&buf, info)
		require.NoError(t, err)

		output := buf.String()
		require.Contains(t, output, "Total Replicas: 0")
		require.NotContains(t, output, "  Replicas:\n")
	})
}

// TestBuildConfirmationMessage tests the buildConfirmationMessage function.
func TestBuildConfirmationMessage(t *testing.T) {
	testCases := []struct {
		desc          string
		partitionKey  string
		targetStorage string
		targetAddress string
		replicaType   gitalypb.ReplicaID_ReplicaType
		expectedStrs  []string
	}{
		{
			desc:          "learner replica",
			partitionKey:  "abc123",
			targetStorage: "storage-2",
			targetAddress: "unix:/tmp/test.socket",
			replicaType:   gitalypb.ReplicaID_REPLICA_TYPE_LEARNER,
			expectedStrs: []string{
				"Operation Summary:",
				"Partition: abc123",
				"Target Storage: storage-2",
				"Target Address: unix:/tmp/test.socket",
				"Replica Type: REPLICA_TYPE_LEARNER",
			},
		},
		{
			desc:          "voter replica",
			partitionKey:  "def456",
			targetStorage: "storage-3",
			targetAddress: "tcp://gitaly-3.example.com:8075",
			replicaType:   gitalypb.ReplicaID_REPLICA_TYPE_VOTER,
			expectedStrs: []string{
				"Operation Summary:",
				"Partition: def456",
				"Target Storage: storage-3",
				"Target Address: tcp://gitaly-3.example.com:8075",
				"Replica Type: REPLICA_TYPE_VOTER",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.desc, func(t *testing.T) {
			result := buildConfirmationMessage(
				tc.partitionKey,
				tc.targetStorage,
				tc.targetAddress,
				tc.replicaType,
			)

			for _, expectedStr := range tc.expectedStrs {
				require.Contains(t, result, expectedStr)
			}
		})
	}
}
