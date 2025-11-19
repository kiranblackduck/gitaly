package raft

import (
	"context"
	"errors"
	"fmt"

	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage/raftmgr"
	"gitlab.com/gitlab-org/gitaly/v18/internal/grpc/client"
	"gitlab.com/gitlab-org/gitaly/v18/internal/grpc/protoregistry"
	"gitlab.com/gitlab-org/gitaly/v18/internal/grpc/proxy"
	"gitlab.com/gitlab-org/gitaly/v18/internal/log"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

var ErrIgnore = errors.New("ignore")

type Proxy struct {
	connPool *client.Pool
	logger   log.Logger
	node     storage.Node
}

// NewRaftProxyInterceptor creates a new proxy interceptor to proxy Raft request to the
// appropriate replica. This proxy exposes a gRPC interceptor for Unary and Stream.
func NewRaftProxyInterceptor(connPool *client.Pool, node storage.Node, logger log.Logger) (*Proxy, error) {
	return &Proxy{
		connPool: connPool,
		logger:   logger,
		node:     node,
	}, nil
}

// Unary returns the grpc.UnaryServerInterceptor used for Raft proxying
func (rp *Proxy) Unary() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {
		mi, err := protoregistry.GitalyProtoPreregistered.LookupMethod(info.FullMethod)
		if err != nil {
			// Some requests, such as the gRPC HealthCheck, are not registered on
			// the Gitaly server. Just allow them to go through
			return handler(ctx, req)
		}

		if mi.Scope == protoregistry.ScopeRepository {
			// Parse the raw request received from the client
			grpcReq, err := toProtoMessage(mi, req)
			if err != nil {
				return nil, err
			}

			// We only proxy mutator request to the leader replica
			// All other requests will be handled by this replica.
			// Currently, we do not proxy Accessor request because we have
			// no way of knowing if an Accessor request is coming from a
			// client, or from the RaftProxy of another node. We want to
			// avoid the case where the RaftProxies of all Gitaly servers
			// just play ping-pong with a request.
			if mi.Operation != protoregistry.OpMutator {
				return handler(ctx, req)
			}

			// Determine if we should proxy the request
			addr, shouldProxy, err := rp.shouldProxy(mi, grpcReq)
			if !shouldProxy {
				// If we should not proxy the request, look at the error.
				// Some errors can be ignored, in that case we still let the
				// request go through on this replica.
				// Else we return an error.
				if err != nil && errors.Is(err, ErrIgnore) {
					return handler(ctx, req)
				}
				return nil, err
			}

			// Proxy the request
			// First, get a connection from the connection pool
			conn, err := rp.connPool.Dial(ctx, addr, "")
			if err != nil {
				return nil, err
			}

			return proxy.
				NewGrpcProxier(conn, mi.FullMethodName(), proxy.CommUnary).
				ProxyUnary(ctx, grpcReq)
		}
		return handler(ctx, req)
	}
}

// Stream returns the grpc.StreamServerInterceptor used for Raft proxying
func (rp *Proxy) Stream() grpc.StreamServerInterceptor {
	return func(srv interface{}, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		mi, err := protoregistry.GitalyProtoPreregistered.LookupMethod(info.FullMethod)
		if err != nil {
			// Some requests, such as the gRPC HealthCheck, are not registered on
			// the Gitaly server. Just allow them to go through
			return handler(srv, stream)
		}

		if mi.Scope == protoregistry.ScopeRepository {
			// We only proxy mutator request to the leader replica
			// All other requests will be handled by this replica.
			// Currently, we do not proxy Accessor request because we have
			// no way of knowing if an Accessor request is coming from a
			// client, or from the RaftProxy of another node. We want to
			// avoid the case where the RaftProxies of all Gitaly servers
			// just play ping-pong with a request.
			if mi.Operation != protoregistry.OpMutator {
				return handler(srv, stream)
			}

			streamBuffer := proxy.NewStreamBuffer(stream)
			firstMessage := mi.NewRequest()
			if err = streamBuffer.Head(firstMessage); err != nil {
				return err
			}

			// Determine if we should proxy the request
			addr, shouldProxy, err := rp.shouldProxy(mi, firstMessage)
			if !shouldProxy {
				// If we should not proxy the request, look at the error.
				// Some errors can be ignored, in that case we still let the
				// request go through on this replica.
				// Else we return an error.
				if err != nil && errors.Is(err, ErrIgnore) {
					return handler(srv, stream)
				}
				return err
			}

			// Proxy the request
			// First, get a connection from the connection pool
			conn, err := rp.connPool.Dial(stream.Context(), addr, "")
			if err != nil {
				return err
			}

			return proxy.
				NewGrpcProxier(conn, mi.FullMethodName(), proxy.CommStream).
				ProxyStream(streamBuffer)
		}
		return handler(srv, stream)
	}
}

func (rp *Proxy) shouldProxy(mi protoregistry.MethodInfo, req proto.Message) (addr string, proxy bool, err error) {
	addr = ""
	proxy = false

	// Extract the target repository from the request
	targetRepo, err := mi.TargetRepo(req)
	if err != nil {
		return addr, proxy, err
	}

	// Get the storage where the repository is stored
	repoStorage, err := rp.node.GetStorage(targetRepo.GetStorageName())
	if err != nil {
		return addr, proxy, err
	}

	mi.NewRequest()
	// Get partition ID of the repository
	ptnId, err := repoStorage.GetAssignedPartitionID(targetRepo.GetRelativePath())
	if err != nil {
		// If the repository does not exist, let this Gitaly server handle the request
		if errors.Is(err, storage.ErrPartitionAssignmentNotFound) {
			return addr, false, ErrIgnore
		}
		// Else return an error
		return addr, proxy, err
	}

	// Get partition key of the repository
	ptnKey := raftmgr.NewPartitionKey(targetRepo.StorageName, ptnId)

	// TODO: this is the only way I have found to access the routing table
	// but there must be another way, or else it seems we have a design issue.
	raftStorage, ok := repoStorage.(*raftmgr.RaftEnabledStorage)
	if !ok {
		err = fmt.Errorf("cannot cast storage to *raftmgr.RaftEnabledStorage")
		return addr, proxy, err
	}

	// Fetch the current replica based on the partition key
	raftReplica, err := raftStorage.GetReplicaRegistry().GetReplica(ptnKey)
	if err != nil {
		return
	}

	// Do not proxy if current replica is leader
	if raftReplica.IsLeader() {
		return "", false, nil
	}

	// Find the replica ID of the leader for this partition
	leaderEntry, err := raftStorage.GetRoutingTable().Translate(ptnKey, raftReplica.LeaderID())
	if err != nil {
		return
	}
	return leaderEntry.Metadata.GetAddress(), true, nil
}

func toProtoMessage(mi protoregistry.MethodInfo, req interface{}) (proto.Message, error) {
	pm, ok := req.(proto.Message)
	if !ok {
		return nil, fmt.Errorf("cannot cast request into proto.Message{}\n")
	}

	payload, err := proto.Marshal(pm)
	if err != nil {
		return nil, fmt.Errorf("cannot marshal proto.Message{} into byte slice: %v\n", err)
	}
	return mi.UnmarshalRequestProto(payload)
}
