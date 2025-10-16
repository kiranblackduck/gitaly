package gitaly

import (
	"context"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/urfave/cli/v3"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

const (
	flagPartitionKey  = "partition-key"
	flagTargetStorage = "target-storage"
	flagTargetAddress = "target-address"
	flagReplicaType   = "replica-type"
)

func newClusterAddReplicaCommand() *cli.Command {
	return &cli.Command{
		Name:  "add-replica",
		Usage: "add a new replica to an existing Raft partition",
		UsageText: `gitaly cluster add-replica --partition-key <key> --target-storage <storage> --target-address <address> [--replica-type voter|learner] --config <config>

Examples:
  # Add learner replica (default)
  gitaly cluster add-replica \
    --partition-key a1b2c3d4e5f6... \
    --target-storage storage-1 \
    --target-address unix:/var/opt/gitlab/gitaly/gitaly-1.socket \
    --config /etc/gitaly/config.toml

  # Add voter replica
  gitaly cluster add-replica \
    --partition-key a1b2c3d4e5f6... \
    --target-storage storage-2 \
    --target-address tcp://gitaly-2.internal:8075 \
    --replica-type voter \
    --config /etc/gitaly/config.toml`,
		Description: `Add a new replica to an existing Raft partition. This command must be run
on the partition leader. The target storage must be configured in the Gitaly
configuration file.

By default, replicas are added as learners. Learners receive log updates but
cannot vote in elections. Use --replica-type=voter to add a voting replica.

The operation will fail if:
  - The partition does not exist on this node
  - This node is not the partition leader
  - The target storage already has a replica for this partition
  - The target storage is not found in the configuration`,
		Action: addReplicaAction,
		Flags: []cli.Flag{
			&cli.StringFlag{
				Name:     flagPartitionKey,
				Usage:    "partition key (SHA256 hex string) identifying the partition",
				Required: true,
			},
			&cli.StringFlag{
				Name:     flagTargetStorage,
				Usage:    "name of the storage where the new replica should be created",
				Required: true,
			},
			&cli.StringFlag{
				Name:     flagTargetAddress,
				Usage:    "network address of the target storage (unix:/path/to/socket or tcp://host:port)",
				Required: true,
			},
			&cli.StringFlag{
				Name:  flagReplicaType,
				Usage: "type of replica to add: 'voter' or 'learner' (default: learner)",
				Value: "learner",
			},
			gitalyConfigFlag(),
		},
	}
}

func addReplicaAction(ctx context.Context, cmd *cli.Command) error {
	// Load config
	cfg, err := loadConfig(cmd.String(flagConfig))
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	// Parse and validate flags
	partitionKeyValue := cmd.String(flagPartitionKey)
	if partitionKeyValue == "" {
		return fmt.Errorf("--partition-key is required")
	}

	targetStorage := cmd.String(flagTargetStorage)
	if targetStorage == "" {
		return fmt.Errorf("--target-storage is required")
	}

	targetAddress := cmd.String(flagTargetAddress)
	if targetAddress == "" {
		return fmt.Errorf("--target-address is required")
	}

	// Parse replica type, default to LEARNER
	replicaTypeStr := cmd.String(flagReplicaType)
	replicaType, err := parseReplicaType(replicaTypeStr)
	if err != nil {
		return err
	}

	// Get Gitaly address from config
	address, err := getAddressWithScheme(cfg)
	if err != nil {
		return fmt.Errorf("get Gitaly address: %w", err)
	}

	// Establish gRPC connection
	conn, err := dial(ctx, address, cfg.Auth.Token, 10*time.Second)
	if err != nil {
		return fmt.Errorf("connect to Gitaly at %s: %w\n"+
			"Check that:\n"+
			"  - Gitaly is running\n"+
			"  - Config path is correct\n"+
			"  - Socket/address is accessible", address, err)
	}
	defer conn.Close()

	// Create RaftService client
	client := gitalypb.NewRaftServiceClient(conn)

	// Build AddReplicaRequest
	req := &gitalypb.AddReplicaRequest{
		PartitionKey: &gitalypb.RaftPartitionKey{
			Value: partitionKeyValue,
		},
		TargetStorage: targetStorage,
		TargetAddress: targetAddress,
		ReplicaType:   replicaType,
	}

	// Call AddReplica RPC
	resp, err := client.AddReplica(ctx, req)
	if err != nil {
		return enhanceAddReplicaError(err)
	}

	// Display success message
	fmt.Fprintf(cmd.Writer, "\n✓ Replica added successfully!\n\n")
	return displayAddReplicaResult(cmd.Writer, resp)
}

// parseReplicaType converts a string replica type to the protobuf enum.
// Returns REPLICA_TYPE_LEARNER if the string is empty or "learner".
// Returns REPLICA_TYPE_VOTER if the string is "voter".
func parseReplicaType(s string) (gitalypb.ReplicaID_ReplicaType, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "learner":
		return gitalypb.ReplicaID_REPLICA_TYPE_LEARNER, nil
	case "voter":
		return gitalypb.ReplicaID_REPLICA_TYPE_VOTER, nil
	default:
		return gitalypb.ReplicaID_REPLICA_TYPE_UNSPECIFIED,
			fmt.Errorf("invalid replica type %q: must be 'voter' or 'learner'", s)
	}
}

// displayAddReplicaResult formats and displays the result of a successful AddReplica operation.
func displayAddReplicaResult(w io.Writer, resp *gitalypb.AddReplicaResponse) error {
	if resp == nil {
		return fmt.Errorf("nil response")
	}

	newReplica := resp.GetNewReplicaId()
	if newReplica == nil {
		return fmt.Errorf("response missing new_replica_id")
	}

	partitionInfo := resp.GetPartitionInfo()

	// Display new replica information
	fmt.Fprintf(w, "New Replica:\n")
	fmt.Fprintf(w, "  Storage: %s\n", newReplica.GetStorageName())
	fmt.Fprintf(w, "  Member ID: %d\n", newReplica.GetMemberId())
	fmt.Fprintf(w, "  Type: %s\n", formatReplicaType(newReplica.GetType()))

	// Display updated partition information if available
	if partitionInfo != nil {
		fmt.Fprintf(w, "\nUpdated Partition:\n")
		fmt.Fprintf(w, "  Total Replicas: %d\n", len(partitionInfo.GetReplicas()))
		if partitionInfo.GetLeaderId() > 0 {
			fmt.Fprintf(w, "  Leader: member-%d (term: %d, index: %d)\n",
				partitionInfo.GetLeaderId(),
				partitionInfo.GetTerm(),
				partitionInfo.GetIndex())
		}
	}

	return nil
}

// formatReplicaType converts a ReplicaType enum to a human-readable string.
func formatReplicaType(t gitalypb.ReplicaID_ReplicaType) string {
	switch t {
	case gitalypb.ReplicaID_REPLICA_TYPE_VOTER:
		return "REPLICA_TYPE_VOTER"
	case gitalypb.ReplicaID_REPLICA_TYPE_LEARNER:
		return "REPLICA_TYPE_LEARNER"
	default:
		return "REPLICA_TYPE_UNSPECIFIED"
	}
}

// enhanceAddReplicaError adds user-friendly context to AddReplica RPC errors.
func enhanceAddReplicaError(err error) error {
	if err == nil {
		return nil
	}

	errStr := err.Error()

	switch {
	case strings.Contains(errStr, "partition") && strings.Contains(errStr, "not found"):
		return fmt.Errorf("%w\n\n"+
			"The partition does not exist on this node.\n"+
			"Troubleshooting:\n"+
			"  - Verify partition key is correct\n"+
			"  - Check that you're connecting to the correct Gitaly node\n"+
			"  - Use 'gitaly cluster info' to list available partitions", err)

	case strings.Contains(errStr, "already has a replica") || strings.Contains(errStr, "already exists"):
		return fmt.Errorf("%w\n\n"+
			"Target storage already has a replica in this partition.\n"+
			"Troubleshooting:\n"+
			"  - Remove existing replica first before adding new one\n"+
			"  - Choose a different target storage", err)

	case strings.Contains(errStr, "not the partition leader") || strings.Contains(errStr, "not leader"):
		return fmt.Errorf("%w\n\n"+
			"This operation must be performed on the partition leader.\n"+
			"Troubleshooting:\n"+
			"  - Connect to the leader node to perform this operation\n"+
			"  - Use 'gitaly cluster info --partition-key <key>' to find the leader", err)

	case strings.Contains(errStr, "target_storage") && strings.Contains(errStr, "not found"):
		return fmt.Errorf("%w\n\n"+
			"Target storage not found in configuration.\n"+
			"Troubleshooting:\n"+
			"  - Check that target storage is configured in gitaly config file\n"+
			"  - Verify storage name spelling", err)

	default:
		return err
	}
}
