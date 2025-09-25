package housekeeping

import (
	"context"
	"fmt"

	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/housekeeping/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v16/internal/tracing"
)

// TransactionContext provides the necessary context for transaction-aware housekeeping operations.
type TransactionContext interface {
	// SnapshotRepository returns the repository to operate on (snapshot in transaction context)
	SnapshotRepository() *localrepo.Repo
	// RecordFileChange records a file change in the transaction's WAL
	RecordFileChange(absolutePath, relativePath string) error
	// RecordFileRemoval records a file removal in the transaction's WAL
	RecordFileRemoval(relativePath string) error
	// RecordDirectoryChange records a directory change in the transaction's WAL
	RecordDirectoryChange(relativePath string) error
	// RecordDirectoryRemoval records a directory removal in the transaction's WAL
	RecordDirectoryRemoval(relativePath string) error
	// GetRelativePath returns the repository's relative path
	GetRelativePath() string
	// GetSnapshotRoot returns the snapshot root directory
	GetSnapshotRoot() string
}

// TransactionHousekeepingResult contains the results of transaction-aware housekeeping operations.
type TransactionHousekeepingResult struct {
	PackRefsResult    *PackRefsResult
	RepackResult      *RepackResult
	CommitGraphResult *CommitGraphResult
	OffloadingResult  *OffloadingResult
	RehydratingResult *RehydratingResult
}

// PackRefsResult contains the results of pack-refs operation.
type PackRefsResult struct {
	PrunedRefs       map[git.ReferenceName]struct{}
	EmptyDirectories map[string]struct{}
	ReftablesBefore  []string
	ReftablesAfter   []string
}

// RepackResult contains the results of repack operation.
type RepackResult struct {
	// Implementation details for repack results
}

// CommitGraphResult contains the results of commit-graph operation.
type CommitGraphResult struct {
	// Implementation details for commit-graph results
}

// OffloadingResult contains the results of offloading operation.
type OffloadingResult struct {
	UploadedFiles []string
	Prefix        string
}

// RehydratingResult contains the results of rehydrating operation.
type RehydratingResult struct {
	DownloadedFiles []string
}

// PrepareTransactionHousekeeping performs all housekeeping operations for a transaction.
// This is the main entry point that replaces the transaction manager's prepareHousekeeping.
func PrepareTransactionHousekeeping(
	ctx context.Context,
	txnCtx TransactionContext,
	tasks *config.RunHousekeeping,
	metrics *Metrics,
) (*TransactionHousekeepingResult, error) {
	if tasks == nil {
		return nil, nil
	}

	span, ctx := tracing.StartSpanIfHasParent(ctx, "housekeeping.PrepareTransactionHousekeeping", nil)
	defer span.Finish()

	finishTimer := metrics.ReportTaskLatency("total", "prepare")
	defer finishTimer()

	result := &TransactionHousekeepingResult{}

	// Prepare pack-refs
	if tasks.PackRefs != nil {
		packRefsResult, err := prepareTransactionPackRefs(ctx, txnCtx, tasks.PackRefs, metrics)
		if err != nil {
			return nil, fmt.Errorf("preparing pack-refs: %w", err)
		}
		result.PackRefsResult = packRefsResult
	}

	// Prepare repacking
	if tasks.Repack != nil {
		repackResult, err := prepareTransactionRepack(ctx, txnCtx, tasks.Repack, metrics)
		if err != nil {
			return nil, fmt.Errorf("preparing repack: %w", err)
		}
		result.RepackResult = repackResult
	}

	// Prepare commit graphs
	if tasks.WriteCommitGraphs != nil {
		commitGraphResult, err := prepareTransactionCommitGraphs(ctx, txnCtx, tasks.WriteCommitGraphs, metrics)
		if err != nil {
			return nil, fmt.Errorf("preparing commit graphs: %w", err)
		}
		result.CommitGraphResult = commitGraphResult
	}

	// Prepare offloading
	if tasks.Offloading != nil {
		offloadingResult, err := prepareTransactionOffloading(ctx, txnCtx, tasks.Offloading, metrics)
		if err != nil {
			return nil, fmt.Errorf("preparing offloading: %w", err)
		}
		result.OffloadingResult = offloadingResult
	}

	// Prepare rehydrating
	if tasks.Rehydrating != nil {
		rehydratingResult, err := prepareTransactionRehydrating(ctx, txnCtx, tasks.Rehydrating, metrics)
		if err != nil {
			return nil, fmt.Errorf("preparing rehydrating: %w", err)
		}
		result.RehydratingResult = rehydratingResult
	}

	return result, nil
}

// prepareTransactionPackRefs handles pack-refs preparation for transactions.
func prepareTransactionPackRefs(
	ctx context.Context,
	txnCtx TransactionContext,
	packRefsConfig *config.RunPackRefs,
	metrics *Metrics,
) (*PackRefsResult, error) {
	span, ctx := tracing.StartSpanIfHasParent(ctx, "housekeeping.prepareTransactionPackRefs", nil)
	defer span.Finish()

	finishTimer := metrics.ReportTaskLatency("pack-refs", "prepare")
	defer finishTimer()

	repo := txnCtx.SnapshotRepository()
	refBackend, err := repo.ReferenceBackend(ctx)
	if err != nil {
		return nil, fmt.Errorf("reference backend: %w", err)
	}

	if refBackend == git.ReferenceBackendReftables {
		return prepareTransactionPackRefsReftable(ctx, txnCtx, packRefsConfig, metrics)
	}

	return prepareTransactionPackRefsFiles(ctx, txnCtx, packRefsConfig, metrics)
}

// prepareTransactionPackRefsReftable handles reftable-specific pack-refs preparation.
func prepareTransactionPackRefsReftable(
	ctx context.Context,
	txnCtx TransactionContext,
	packRefsConfig *config.RunPackRefs,
	metrics *Metrics,
) (*PackRefsResult, error) {
	// Move the reftable-specific logic from transaction manager here
	// This would include the reftable compaction logic
	return &PackRefsResult{}, nil
}

// prepareTransactionPackRefsFiles handles files-backend-specific pack-refs preparation.
func prepareTransactionPackRefsFiles(
	ctx context.Context,
	txnCtx TransactionContext,
	packRefsConfig *config.RunPackRefs,
	metrics *Metrics,
) (*PackRefsResult, error) {
	// Move the files-backend-specific logic from transaction manager here
	// This would include the git pack-refs command execution and result processing
	return &PackRefsResult{}, nil
}

// prepareTransactionRepack handles repack preparation for transactions.
func prepareTransactionRepack(
	ctx context.Context,
txnCtx TransactionContext,
	repackConfig *config.RunRepack,
	metrics *Metrics,
) (*RepackResult, error) {
	span, ctx := tracing.StartSpanIfHasParent(ctx, "housekeeping.prepareTransactionRepack", nil)
	defer span.Finish()

	finishTimer := metrics.ReportTaskLatency("repack", "prepare")
	defer finishTimer()

	// Move the repacking logic from transaction manager here
	// This includes strategy-specific repacking, packfile collection, and WAL recording
	return &RepackResult{}, nil
}

// prepareTransactionCommitGraphs handles commit-graph preparation for transactions.
func prepareTransactionCommitGraphs(
	ctx context.Context,
	txnCtx TransactionContext,
	commitGraphConfig *config.WriteCommitGraphs,
	metrics *Metrics,
) (*CommitGraphResult, error) {
	span, ctx := tracing.StartSpanIfHasParent(ctx, "housekeeping.prepareTransactionCommitGraphs", nil)
	defer span.Finish()

	finishTimer := metrics.ReportTaskLatency("commit-graph", "prepare")
	defer finishTimer()

	// Move the commit-graph logic from transaction manager here
	// This includes commit-graph writing and WAL recording
	return &CommitGraphResult{}, nil
}

// prepareTransactionOffloading handles offloading preparation for transactions.
func prepareTransactionOffloading(
	ctx context.Context,
	txnCtx TransactionContext,
	offloadingConfig *config.Offloading,
	metrics *Metrics,
) (*OffloadingResult, error) {
	// Move the offloading logic from transaction manager here
	// This includes repacking for offloading, uploading, and config updates
	return &OffloadingResult{}, nil
}

// prepareTransactionRehydrating handles rehydrating preparation for transactions.
func prepareTransactionRehydrating(
	ctx context.Context,
	txnCtx TransactionContext,
	rehydratingConfig *config.Rehydrating,
	metrics *Metrics,
) (*RehydratingResult, error) {
	// Move the rehydrating logic from transaction manager here
	// This includes downloading packfiles and config updates
	return &RehydratingResult{}, nil
}
