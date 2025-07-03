package raftmgr

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/keyvalue"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/keyvalue/databasemgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/log"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/wal"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper"
	logrus "gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"golang.org/x/exp/slices"
	"google.golang.org/grpc"
)

const (
	waitTimeout = 5 * time.Second
)

func raftConfigsForTest(t *testing.T) config.Raft {
	// Speed up initial election overhead in the test setup
	return config.Raft{
		Enabled:                   true,
		ClusterID:                 "test-cluster",
		ElectionTicks:             5,
		HeartbeatTicks:            2,
		RTTMilliseconds:           100,
		ProposalConfChangeTimeout: 1500,
		SnapshotDir:               testhelper.TempDir(t),
	}
}

func createTestLogEntry(t *testing.T, ctx context.Context, content string) string {
	t.Helper()

	entryDir := testhelper.TempDir(t)
	entry := wal.NewEntry(entryDir)
	entry.SetKey([]byte("test-key"), []byte(content))

	// Create a few files in the directory to simulate actual log entry data
	for i := 1; i <= 3; i++ {
		filePath := filepath.Join(entryDir, fmt.Sprintf("file-%d", i))
		require.NoError(t, os.WriteFile(filePath, []byte(content), 0o644))
	}

	// Write the manifest
	require.NoError(t, wal.WriteManifest(ctx, entryDir, &gitalypb.LogEntry{
		Operations: entry.Operations(),
	}))

	return entryDir
}

func dbSetup(t *testing.T, ctx context.Context, cfg config.Cfg, dbPath string, storageName string, logger logrus.Logger) (keyvalue.Store, *databasemgr.DBManager) {
	dbMgr, err := databasemgr.NewDBManager(
		ctx,
		cfg.Storages,
		func(log logrus.Logger, path string) (keyvalue.Store, error) {
			return keyvalue.NewBadgerStore(log, filepath.Join(dbPath, path))
		},
		helper.NewNullTickerFactory(),
		logger,
	)
	require.NoError(t, err)
	t.Cleanup(dbMgr.Close)

	db, err := dbMgr.GetDB(storageName)
	require.NoError(t, err)

	return db, dbMgr
}

func TestReplica_StorageConnection(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)
	logger := testhelper.NewLogger(t)

	cfg.Raft = config.Raft{
		Enabled:         true,
		ElectionTicks:   5,
		RTTMilliseconds: 100,
		SnapshotDir:     testhelper.TempDir(t),
	}

	dbPath := testhelper.TempDir(t)
	storageName := cfg.Storages[0].Name
	db, dbMgr := dbSetup(t, ctx, cfg, dbPath, storageName, logger)

	partitionID := storage.PartitionID(1)
	stagingDir := testhelper.TempDir(t)
	stateDir := testhelper.TempDir(t)
	posTracker := log.NewPositionTracker()

	logStore, err := NewReplicaLogStore(
		storageName,
		partitionID,
		cfg.Raft,
		db,
		stagingDir,
		stateDir,
		nil,
		posTracker,
		logger,
		NewMetrics(),
	)
	require.NoError(t, err)

	raftNode, err := NewNode(cfg, logger, dbMgr, nil)
	require.NoError(t, err)

	// Create factory that connects replicas to storage
	raftFactory := DefaultFactoryWithNode(cfg.Raft, raftNode)

	replica, err := raftFactory(1, storageName, partitionID, logStore, logger, NewMetrics())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, replica.Close()) })

	replicaStorage := replica.raftEnabledStorage
	require.NotNil(t, replicaStorage, "replica should have a raft-enabled storage")

	gitalyStorage, err := raftNode.GetStorage(storageName)
	require.NoError(t, err)
	require.NotNil(t, gitalyStorage, "raft node should have a storage")

	raftNodeStorage, ok := gitalyStorage.(*RaftEnabledStorage)
	require.True(t, ok, "storage should be a RaftEnabledStorage")

	require.Same(t, raftNodeStorage, replicaStorage, "replica should point to correct storage")

	t.Run("replica connection is bidirectional", func(t *testing.T) {
		registry := raftNodeStorage.GetReplicaRegistry()
		require.NotNil(t, registry)

		partitionKey := &gitalypb.PartitionKey{
			PartitionId:   uint64(partitionID),
			AuthorityName: storageName,
		}

		registeredReplica, err := registry.GetReplica(partitionKey)
		require.NoError(t, err)

		// Verify bidirectional connection
		require.Same(t, replica, registeredReplica,
			"replica->storage->replica should return same instance")
	})

	t.Run("multiple replicas for same partition key", func(t *testing.T) {
		duplicateReplica, err := raftFactory(1, storageName, partitionID, logStore, logger, NewMetrics())
		require.NoError(t, err)
		require.NotNil(t, duplicateReplica)
	})

	t.Run("Register different replicas for different partition keys", func(t *testing.T) {
		partitionID := storage.PartitionID(2)
		replicaTwo, err := raftFactory(1, storageName, partitionID, logStore, logger, NewMetrics())
		require.NoError(t, err)
		require.NotNil(t, replicaTwo)
	})
}

func TestReplica_AddNode(t *testing.T) {
	t.Parallel()

	createTestNode := func(t *testing.T, ctx context.Context, memberID uint64, partitionID storage.PartitionID, raftCfg config.Raft, metrics *Metrics, index int, opts ...OptionFunc) (*Replica, string, *grpc.Server) {
		cfg := testcfg.Build(t, testcfg.WithStorages("storage-1", "storage-2"))
		logger := testhelper.NewLogger(t)
		registry := NewReplicaRegistry()
		db, _ := dbSetup(t, ctx, cfg, testhelper.TempDir(t), cfg.Storages[index].Name, logger)
		routingTable := NewKVRoutingTable(db)

		transport := NewGrpcTransport(logger, cfg, routingTable, registry, nil)
		socketPath, srv := createTempServer(t, transport)

		replica, err := createRaftReplica(t, ctx, memberID, socketPath, raftCfg, partitionID, metrics, index, cfg, opts...)
		require.NoError(t, err)

		err = replica.Initialize(ctx, 0)
		require.NoError(t, err)

		return replica, socketPath, srv
	}

	// waitForLeadership waits for the replica to become leader
	waitForLeadership := func(t *testing.T, replica *Replica, timeout time.Duration) {
		require.Eventually(t, func() bool {
			return replica.AppendedLSN() > 1 && replica.leadership.IsLeader()
		}, timeout, 5*time.Millisecond, "replica should become leader")
	}

	// waitForVoters waits for both replicas to have the expected number of voters
	waitForVoters := func(t *testing.T, replicaOne, replicaTwo *Replica, expectedVoters int, timeout time.Duration) {
		require.Eventually(t, func() bool {
			return len(replicaOne.node.Status().Config.Voters) == expectedVoters &&
				len(replicaTwo.node.Status().Config.Voters) == expectedVoters
		}, timeout, 5*time.Millisecond, "configuration should stabilize with %d voters", expectedVoters)
	}

	drainNotificationQueues := func(t *testing.T, replicas ...*Replica) {
		for _, replica := range replicas {
			require.Eventually(t, func() bool {
				select {
				case err := <-replica.GetNotificationQueue():
					if err != nil {
						require.NoError(t, err)
						return false
					}
					return true
				default:
					return false
				}
			}, waitTimeout, 10*time.Millisecond)
		}
	}

	t.Run("successful when node is leader", func(t *testing.T) {
		t.Parallel()

		ctx := testhelper.Context(t)
		raftCfg := raftConfigsForTest(t)
		metrics := NewMetrics()
		partitionID := storage.PartitionID(1)

		replica, socketPath, srv := createTestNode(t, ctx, 1, partitionID, raftCfg, metrics, 0)
		replicaAddress := "unix://" + socketPath
		fmt.Println(replicaAddress)
		defer func() {
			srv.Stop()
			require.NoError(t, replica.Close())
		}()

		// Wait for the replica to elect itself as leader
		waitForLeadership(t, replica, 10*time.Minute)

		raftEnabledStorage := replica.raftEnabledStorage
		require.NotNil(t, raftEnabledStorage, "storage should be a RaftEnabledStorage")

		routingTable := raftEnabledStorage.GetRoutingTable()
		partitionKey := &gitalypb.PartitionKey{
			AuthorityName: replica.authorityName,
			PartitionId:   uint64(partitionID),
		}

		addPeer = true

		// Create second node
		replicaTwo, socketPathTwo, srvTwo := createTestNode(t, ctx, 3, partitionID, raftCfg, metrics, 1)
		replicaTwoAddress := "unix://" + socketPathTwo
		defer func() {
			srvTwo.Stop()
			require.NoError(t, replicaTwo.Close())
		}()

		registryTwo := replicaTwo.raftEnabledStorage.GetReplicaRegistry()
		registryTwo.RegisterReplica(partitionKey, replicaTwo)

		err := replica.AddNode(ctx, replicaTwoAddress)
		require.NoError(t, err, "adding node should succeed when leader")

		require.Eventually(t, func() bool {
			entry, err := routingTable.GetEntry(partitionKey)
			if err != nil {
				return false
			}
			return slices.ContainsFunc(entry.Replicas, func(r *gitalypb.ReplicaID) bool {
				return r.GetMetadata().GetAddress() == replicaTwoAddress && r.GetType() == gitalypb.ReplicaID_REPLICA_TYPE_VOTER
			})
		}, waitTimeout, 5*time.Millisecond, "routing table should be updated")

		drainNotificationQueues(t, replica, replicaTwo)

		waitForVoters(t, replica, replicaTwo, 2, waitTimeout)

		time.Sleep(5 * time.Second)

		require.Equal(t, replica.leadership.GetLeaderID(), replicaTwo.leadership.GetLeaderID())

		testhelper.RequirePromMetrics(t, metrics, `
			# HELP gitaly_raft_log_entries_processed Rate of log entries processed.
			# TYPE gitaly_raft_log_entries_processed counter
			gitaly_raft_log_entries_processed{entry_type="config_change",operation="append",storage="default"} 3
			gitaly_raft_log_entries_processed{entry_type="config_change",operation="commit",storage="default"} 3
			gitaly_raft_log_entries_processed{entry_type="verify",operation="append",storage="default"} 1
			gitaly_raft_log_entries_processed{entry_type="verify",operation="commit",storage="default"} 1
			# HELP gitaly_raft_proposal_queue_depth Depth of proposal queue.
			# TYPE gitaly_raft_proposal_queue_depth gauge
			gitaly_raft_proposal_queue_depth{storage="default"} 0
			# HELP gitaly_raft_membership_changes_total Counter of Raft membership changes by type
			# TYPE gitaly_raft_membership_changes_total counter
			gitaly_raft_membership_changes_total{change_type="add_voter"} 1
		`)
	})
}
