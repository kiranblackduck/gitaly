package gitaly

import (
	"bufio"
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
	flagDryRun        = "dry-run"
	flagForce         = "force"
	flagSyncTimeout   = "sync-timeout"

	syncThreshold  = 10              // Consider synced when within 10 log entries
	pollInterval   = 2 * time.Second // Poll every 2 seconds
	defaultTimeout = 5 * time.Minute // Default sync timeout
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
			&cli.BoolFlag{
				Name:  flagDryRun,
				Usage: "show what would happen without executing the operation",
			},
			&cli.BoolFlag{
				Name:  flagForce,
				Usage: "skip confirmation prompt",
			},
			&cli.DurationFlag{
				Name:  flagSyncTimeout,
				Usage: "maximum time to wait for replica synchronization (default: 5m)",
				Value: defaultTimeout,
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

	// Build partition key
	partitionKey := &gitalypb.RaftPartitionKey{
		Value: partitionKeyValue,
	}

	// Get current partition state
	currentState, err := getPartitionInfo(ctx, client, partitionKey)
	if err != nil {
		return fmt.Errorf("get partition info: %w", err)
	}

	// Display current partition state
	fmt.Fprintf(cmd.Writer, "\nCurrent Partition State:\n")
	if err := displayCurrentPartitionState(cmd.Writer, currentState); err != nil {
		return fmt.Errorf("display partition state: %w", err)
	}

	// Build confirmation message
	confirmMsg := buildConfirmationMessage(
		partitionKeyValue,
		targetStorage,
		targetAddress,
		replicaType,
	)

	// Handle dry-run mode
	if cmd.Bool(flagDryRun) {
		fmt.Fprintf(cmd.Writer, "\n[DRY RUN] Would execute:\n%s\n", confirmMsg)
		fmt.Fprintln(cmd.Writer, "No changes made (dry-run mode).")
		return nil
	}

	// Prompt for confirmation unless --force is set
	if !cmd.Bool(flagForce) {
		fmt.Fprintf(cmd.Writer, "%s", confirmMsg)
		confirmed, err := promptConfirmation(cmd.Reader, cmd.Writer, "Do you want to proceed?")
		if err != nil {
			return fmt.Errorf("confirmation: %w", err)
		}
		if !confirmed {
			fmt.Fprintln(cmd.Writer, "\nOperation cancelled.")
			return nil
		}
	}

	// Build AddReplicaRequest
	req := &gitalypb.AddReplicaRequest{
		PartitionKey:  partitionKey,
		TargetStorage: targetStorage,
		TargetAddress: targetAddress,
		ReplicaType:   replicaType,
	}

	// Call AddReplica RPC
	fmt.Fprintln(cmd.Writer, "\nAdding replica to partition...")
	resp, err := client.AddReplica(ctx, req)
	if err != nil {
		return enhanceAddReplicaError(err)
	}

	// Display success message
	fmt.Fprintf(cmd.Writer, "\n✓ Replica added successfully!\n\n")
	if err := displayAddReplicaResult(cmd.Writer, resp); err != nil {
		return fmt.Errorf("display result: %w", err)
	}

	// Wait for replica to synchronize
	fmt.Fprintf(cmd.Writer, "\nWaiting for replica to synchronize...\n")
	syncTimeout := cmd.Duration(flagSyncTimeout)
	if err := waitForReplicaSync(ctx, client, partitionKey, targetStorage, syncTimeout, cmd.Writer); err != nil {
		fmt.Fprintf(cmd.Writer, "\n\nWarning: %v\n", err)
		fmt.Fprintln(cmd.Writer, "Replica was added but may not be fully synchronized.")
		fmt.Fprintln(cmd.Writer, "You can check the sync status using 'gitaly cluster info'.")
	} else {
		fmt.Fprintf(cmd.Writer, "\n\n✓ Replica fully synchronized!\n")
	}

	return nil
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

// getPartitionInfo retrieves the current partition information using GetClusterInfo RPC.
func getPartitionInfo(ctx context.Context, client gitalypb.RaftServiceClient, partitionKey *gitalypb.RaftPartitionKey) (*gitalypb.RaftClusterInfoResponse, error) {
	req := &gitalypb.RaftClusterInfoRequest{
		PartitionKey: partitionKey,
	}

	stream, err := client.GetClusterInfo(ctx, req)
	if err != nil {
		return nil, fmt.Errorf("get cluster info: %w", err)
	}

	// Read the first (and only) partition info from the stream
	resp, err := stream.Recv()
	if err != nil {
		return nil, fmt.Errorf("receive cluster info: %w", err)
	}

	return resp, nil
}

// displayCurrentPartitionState formats and displays the current partition state.
func displayCurrentPartitionState(w io.Writer, info *gitalypb.RaftClusterInfoResponse) error {
	if info == nil {
		return fmt.Errorf("nil cluster info")
	}

	fmt.Fprintf(w, "  Partition Key: %s\n", info.GetPartitionKey().GetValue())
	fmt.Fprintf(w, "  Cluster ID: %s\n", info.GetClusterId())
	fmt.Fprintf(w, "  Term: %d\n", info.GetTerm())
	fmt.Fprintf(w, "  Index: %d\n", info.GetIndex())
	fmt.Fprintf(w, "  Leader Member ID: %d\n", info.GetLeaderId())
	fmt.Fprintf(w, "  Total Replicas: %d\n\n", len(info.GetReplicas()))

	if len(info.GetReplicas()) > 0 {
		fmt.Fprintf(w, "  Replicas:\n")
		for _, replica := range info.GetReplicas() {
			replicaID := replica.GetReplicaId()
			if replicaID == nil {
				continue
			}

			role := "Follower"
			if replica.GetIsLeader() {
				role = "Leader"
			}

			health := "Healthy"
			if !replica.GetIsHealthy() {
				health = "Unhealthy"
			}

			fmt.Fprintf(w, "    - %s (member-%d) [%s] - %s, %s\n",
				replicaID.GetStorageName(),
				replicaID.GetMemberId(),
				formatReplicaType(replicaID.GetType()),
				role,
				health)
		}
	}

	return nil
}

// buildConfirmationMessage creates a summary message for user confirmation.
func buildConfirmationMessage(partitionKey, targetStorage, targetAddress string, replicaType gitalypb.ReplicaID_ReplicaType) string {
	var msg strings.Builder

	msg.WriteString("\nOperation Summary:\n")
	msg.WriteString(fmt.Sprintf("  Partition: %s\n", partitionKey))
	msg.WriteString(fmt.Sprintf("  Target Storage: %s\n", targetStorage))
	msg.WriteString(fmt.Sprintf("  Target Address: %s\n", targetAddress))
	msg.WriteString(fmt.Sprintf("  Replica Type: %s\n", formatReplicaType(replicaType)))

	return msg.String()
}

// promptConfirmation prompts the user for yes/no confirmation.
// Returns true if the user confirms (yes/y), false otherwise.
func promptConfirmation(r io.Reader, w io.Writer, message string) (bool, error) {
	fmt.Fprintf(w, "\n%s (yes/no): ", message)

	scanner := bufio.NewScanner(r)
	if !scanner.Scan() {
		if err := scanner.Err(); err != nil {
			return false, fmt.Errorf("read input: %w", err)
		}
		return false, fmt.Errorf("no input received")
	}

	response := strings.ToLower(strings.TrimSpace(scanner.Text()))
	switch response {
	case "yes", "y":
		return true, nil
	case "no", "n":
		return false, nil
	default:
		return false, fmt.Errorf("invalid response %q: please answer 'yes' or 'no'", response)
	}
}

// waitForReplicaSync waits for the newly added replica to synchronize with the leader.
// It polls GetClusterInfo until the replica's match_index is within syncThreshold of the leader's index.
func waitForReplicaSync(ctx context.Context, client gitalypb.RaftServiceClient,
	partitionKey *gitalypb.RaftPartitionKey, targetStorage string,
	timeout time.Duration, w io.Writer,
) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	ticker := time.NewTicker(pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return fmt.Errorf("sync timeout after %v", timeout)

		case <-ticker.C:
			info, err := getPartitionInfo(ctx, client, partitionKey)
			if err != nil {
				return fmt.Errorf("get partition info: %w", err)
			}

			status := findReplicaStatus(info, targetStorage)
			if status == nil {
				return fmt.Errorf("replica not found in partition")
			}

			if isReplicaSynced(status, info.GetIndex()) {
				return nil
			}

			// Display sync progress (ignore error since it's non-critical)
			_ = displaySyncProgress(w, status.GetMatchIndex(), info.GetIndex())
		}
	}
}

// isReplicaSynced checks if a replica is considered synchronized.
// A replica is synced when its match_index is within syncThreshold of the leader's last index.
func isReplicaSynced(status *gitalypb.RaftClusterInfoResponse_ReplicaStatus, leaderIndex uint64) bool {
	matchIndex := status.GetMatchIndex()

	if leaderIndex <= syncThreshold {
		return matchIndex >= leaderIndex
	}

	return matchIndex >= leaderIndex-syncThreshold
}

// findReplicaStatus finds a replica's status by storage name in the cluster info response.
func findReplicaStatus(info *gitalypb.RaftClusterInfoResponse, storageName string) *gitalypb.RaftClusterInfoResponse_ReplicaStatus {
	for _, replica := range info.GetReplicas() {
		replicaID := replica.GetReplicaId()
		if replicaID != nil && replicaID.GetStorageName() == storageName {
			return replica
		}
	}
	return nil
}

// displaySyncProgress displays the synchronization progress.
func displaySyncProgress(w io.Writer, current, total uint64) error {
	if total == 0 {
		fmt.Fprintf(w, "  Syncing... 0/0 (100.0%%)\r")
		return nil
	}

	percentage := float64(current) / float64(total) * 100.0
	fmt.Fprintf(w, "  Syncing... %d/%d (%.1f%%)\r", current, total, percentage)
	return nil
}
