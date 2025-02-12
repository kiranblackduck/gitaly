package raft

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/raftmgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

// SendMessage is a gRPC method for sending a Raft message across nodes.
func (s *Server) SendMessage(stream gitalypb.RaftService_SendMessageServer) error {
	for {
		req, err := stream.Recv()
		if err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return structerr.NewInternal("receive error: %w", err)
		}

		replicaID, partitionKey, err := extractRaftMessageReq(req, s)
		if err != nil {
			return err
		}

		storageName := replicaID.GetStorageName()
		node, ok := s.node.(*raftmgr.Node)
		if !ok {
			return structerr.NewInternal("node is not Raft-enabled")
		}

		storageManager, err := node.GetStorage(storageName)
		if err != nil {
			return structerr.NewInternal("get storage manager: %w", err)
		}

		raftStorage, ok := storageManager.(*raftmgr.RaftEnabledStorage)
		if !ok {
			return structerr.NewInternal("storage is not Raft-enabled")
		}

		transport := raftStorage.GetTransport()
		if transport == nil {
			return structerr.NewInternal("transport not available")
		}

		if err := transport.Receive(stream.Context(), partitionKey, *req.GetMessage()); err != nil {
			return structerr.NewInternal("receive error: %w", err)
		}
	}

	return stream.SendAndClose(&gitalypb.RaftMessageResponse{})
}

func extractRaftMessageReq(req *gitalypb.RaftMessageRequest, s *Server) (*gitalypb.ReplicaID, *gitalypb.PartitionKey, error) {
	replicaID := req.GetReplicaId()
	partitionKey := replicaID.GetPartitionKey()
	authorityName := partitionKey.GetAuthorityName()
	partitionID := partitionKey.GetPartitionId()

	// The cluster ID protects Gitaly from cross-cluster interactions, which could potentially corrupt the clusters.
	// This is particularly crucial after disaster recovery so that an identical cluster is restored from backup.
	if req.GetClusterId() == "" {
		return nil, nil, structerr.NewInvalidArgument("cluster_id is required")
	}

	// Let's assume we have a single cluster per node for now.
	if req.GetClusterId() != s.cfg.Raft.ClusterID {
		return nil, nil, structerr.NewPermissionDenied("message from wrong cluster: got %q, want %q",
			req.GetClusterId(), s.cfg.Raft.ClusterID)
	}

	if authorityName == "" {
		return nil, nil, structerr.NewInvalidArgument("authority_name is required")
	}
	if partitionID == 0 {
		return nil, nil, structerr.NewInvalidArgument("partition_id is required")
	}
	return replicaID, partitionKey, nil
}

func (s *Server) StreamSnapshot(stream gitalypb.RaftService_SendSnapshotServer) error {
	// get the first message which is the raftMsg
	clientMsg, err := stream.Recv()
	if err != nil {
		return structerr.NewInternal("receive error: %w", err)
	}
	raftMsg := clientMsg.GetRaftMsg()

	if raftMsg.GetClusterId() == "" {
		return structerr.NewInvalidArgument("cluster_id is required")
	}

	fmt.Printf("raft msg: %v", raftMsg)

	// Let's assume we have a single cluster per node for now.
	if raftMsg.GetClusterId() != s.cfg.Raft.ClusterID {
		return structerr.NewPermissionDenied("message from wrong cluster: got %q, want %q",
			raftMsg.GetClusterId(), s.cfg.Raft.ClusterID)
	}

	if raftMsg.GetAuthorityName() == "" {
		return structerr.NewInvalidArgument("authority_name is required")
	}
	if raftMsg.GetPartitionId() == 0 {
		return structerr.NewInvalidArgument("partition_id is required")
	}
	// start := time.Now()
	// fname := fmt.Sprintf("%016d-%016d-%d%s", raftMsg.Message.Term, raftMsg.Message.Index, start.Unix(), ".snap")
	fname := "snapshot.snap"

	err = os.MkdirAll(s.cfg.Raft.SnapshotDir, 0o755)
	if err != nil {
		return fmt.Errorf("create snapshot dir: %w", err)
	}

	snapshotFile, err := os.Create(filepath.Join(s.cfg.Raft.SnapshotDir, fname))
	if err != nil {
		return fmt.Errorf("create snapshot file: %w", err)
	}
	defer snapshotFile.Close()
	snapshotSize := 0
	for {
		// Receive a message from the client
		clientMsg, err := stream.Recv()
		if err == io.EOF {
			fmt.Print("no more data")
			break
		}
		if err != nil {
			return structerr.NewInternal("receive error: %w", err)
		}
		// Handle the client message
		// Process the snapshot chunk
		chunk := clientMsg.GetChunk()
		_, err = snapshotFile.Write(chunk)
		if err != nil {
			return structerr.NewInternal("write error: %w", err)
		}
		snapshotSize += len(chunk)

		fmt.Printf("Received chunk: %d bytes\n", len(chunk))
	}
	if err := snapshotFile.Sync(); err != nil {
		return fmt.Errorf("sync snapshot file: %w", err)
	}

	fmt.Printf("Received snapshot: %d bytes\n", snapshotSize)

	// Received all snapshot chunks, save it locally.
	if err := stream.SendAndClose(&gitalypb.RaftSnapshotMessageResponse{
		Status: "Successfully streamed snapshot.",
	}); err != nil {
		return fmt.Errorf("failed to send server message: %w", err)
	}
	return nil
}
