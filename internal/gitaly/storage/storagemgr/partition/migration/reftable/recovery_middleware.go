package reftable

import (
	"context"
	"errors"
	"fmt"

	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gitcmd"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/migration"
	migrationid "gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/storagemgr/partition/migration/id"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/protoregistry"
	"gitlab.com/gitlab-org/gitaly/v16/middleware"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// RecoveryMiddleware ...
type RecoveryMiddleware struct {
	registry         *protoregistry.Registry
	node             storage.Node
	locator          storage.Locator
	migrationHandler migrationHandler
}

// NewRecoveryMiddleware returns a new RecoveryMiddleware.
func NewRecoveryMiddleware(
	registry *protoregistry.Registry,
	node storage.Node,
	locator storage.Locator,
	localRepoFactory localrepo.Factory,
) *RecoveryMiddleware {
	return &RecoveryMiddleware{
		registry: registry,
		node:     node,
		locator:  locator,
		migrationHandler: &refBackendMigrator{
			migration.NewReferenceBackendMigration(migrationid.Reftable, git.ReferenceBackendFiles, localRepoFactory, nil),
		},
	}
}

// UnaryServerInterceptor returns a unary interceptor for the middleware.
func (mw *RecoveryMiddleware) UnaryServerInterceptor() grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (any, error) {
		if _, ok := storagemgr.NonTransactionalRPCs[info.FullMethod]; ok {
			// Non-transactional RPCs do not target repositories, and don't have a target repository
			// that could have pending WAL entries.
			return handler(ctx, req)
		}

		methodInfo, err := mw.registry.LookupMethod(info.FullMethod)
		if err != nil {
			return nil, fmt.Errorf("lookup method: %w", err)
		}

		if err := mw.revertReftable(ctx, methodInfo, req.(proto.Message)); err != nil {
			return nil, fmt.Errorf("apply pending WAL: %w", err)
		}

		return handler(ctx, req)
	}
}

// StreamServerInterceptor returns a stream interceptor for the middleware.
func (mw *RecoveryMiddleware) StreamServerInterceptor() grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
		ctx := ss.Context()

		if _, ok := storagemgr.NonTransactionalRPCs[info.FullMethod]; ok {
			// Non-transactional RPCs do not target repositories, and don't have a target repository
			// that could have pending WAL entries.
			return handler(ctx, ss)
		}

		methodInfo, err := mw.registry.LookupMethod(info.FullMethod)
		if err != nil {
			return fmt.Errorf("lookup method: %w", err)
		}

		req := methodInfo.NewRequest()
		if err := ss.RecvMsg(req); err != nil {
			// All of the repository scoped streaming RPCs send the repository in the first message.
			// If we fail to read the first message, we'll just let the handler handle it.
			return handler(srv, middleware.NewPeekedStream(ss.Context(), nil, err, ss))
		}

		if err := mw.revertReftable(ctx, methodInfo, req); err != nil {
			return fmt.Errorf("apply pending WAL: %w", err)
		}

		return handler(srv, middleware.NewPeekedStream(ctx, req, nil, ss))
	}
}

// revertReftable starts a transaction against the target repository's partition and aborts it. If the transaction begins
// successfully, it's guaranteed that all pending WAL entries in the partition have been applied.
func (mw *RecoveryMiddleware) revertReftable(ctx context.Context, methodInfo protoregistry.MethodInfo, req proto.Message) error {
	if methodInfo.Scope != protoregistry.ScopeRepository {
		// Only repository scoped RPCs may target repositories with pending WAL entries.
		return nil
	}

	targetRepoProto, err := methodInfo.TargetRepo(req)
	if err != nil {
		if errors.Is(err, protoregistry.ErrRepositoryFieldNotFound) {
			// If the repository field was not set, it can't target a repository that has pending WAL entries
			// Let the handler handle the situation.
			return nil
		}

		return fmt.Errorf("target repo: %w", err)
	}

	storageName := targetRepoProto.GetStorageName()
	relativePath := targetRepoProto.GetRelativePath()

	storageHandle, err := mw.node.GetStorage(storageName)
	if err != nil {
		if errors.Is(err, storage.ErrStorageNotFound) {
			// This request was for a storage that isn't configured, and wouldn't thus target a repository
			// with a pending WAL entry.
			return nil
		}

		return fmt.Errorf("get storage: %w", err)
	}

	path, err := mw.locator.GetRepoPath(ctx, targetRepoProto)
	if err != nil {
		return fmt.Errorf("get repo path: %w", err)
	}

	refBackend, err := gitcmd.DetectReferenceBackend(ctx, path)
	if err != nil {
		return fmt.Errorf("get reference backend: %w", err)
	}

	// It's on the files backend, so we don't have to migrate anything
	if refBackend.Name == git.ReferenceBackendFiles.Name {
		return nil
	}

	tx, err := storageHandle.Begin(ctx, storage.TransactionOptions{
		ReadOnly:     false,
		RelativePath: relativePath,
	})
	if err != nil {
		return fmt.Errorf("begin: %w", err)
	}

	if err = mw.migrationHandler.Migrate(ctx, tx, storageName, relativePath); err != nil {
		return errors.Join(fmt.Errorf("failed to migrate: %w", err), tx.Rollback(ctx))
	}

	if _, err = tx.Commit(ctx); err != nil {
		return fmt.Errorf("commit: %w", err)
	}

	return nil
}
