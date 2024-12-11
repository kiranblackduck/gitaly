package housekeeping

import (
	"context"
	"fmt"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gitcmd"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/housekeeping/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/stats"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/transaction"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// OffloadingPromisorRemote is the name of the Git remote used for offloading.
const OffloadingPromisorRemote = "offload"

// SetOffloadingGitConfig updates the Git configuration file to enable a repository for offloading by configuring
// settings specific to establishing a promisor remote.
//
// The praefectTxManager represents the voting-based Praefect transaction manager.
// When this helper function is used within the storage/partition transaction manager,
// praefectTxManager will naturally be nil. This is due to the differing underlying mechanisms
// between the storage/partition transaction manager and the praefectTxManager.
//
// As a result, the logic in repo.SetConfig will be adjusted to handle this scenario.
// This explanation will become obsolete and can be removed in the future.
func SetOffloadingGitConfig(ctx context.Context, repo *localrepo.Repo, url, filter string, praefectTxManager transaction.Manager) error {
	if url == "" {
		return fmt.Errorf("set offloading config: promisor remote url missing")
	}
	if filter == "" {
		return fmt.Errorf("set offloading config: filter missing")
	}

	configMap := map[string]string{
		fmt.Sprintf("remote.%s.url", OffloadingPromisorRemote):                url,
		fmt.Sprintf("remote.%s.promisor", OffloadingPromisorRemote):           "true",
		fmt.Sprintf("remote.%s.fetch", OffloadingPromisorRemote):              fmt.Sprintf("+refs/heads/*:refs/remotes/%s/*", OffloadingPromisorRemote),
		fmt.Sprintf("remote.%s.partialclonefilter", OffloadingPromisorRemote): filter,
	}

	for k, v := range configMap {
		if err := repo.SetConfig(ctx, k, v, praefectTxManager); err != nil {
			return fmt.Errorf("set Git config: %w", err)
		}
	}
	return nil
}

// ResetOffloadingGitConfig is the reverse operation of SetOffloadingGitConfig.
// It removes all Git configuration entries related to the offloading remote.
//
// The praefectTxManager represents the voting-based Praefect transaction manager.
// When this helper function is used within the storage/partition transaction manager,
// praefectTxManager will naturally be nil. This is due to the differing underlying mechanisms
// between the storage/partition transaction manager and the praefectTxManager.
//
// As a result, the logic in repo.SetConfig will be adjusted to handle this scenario.
// This explanation will become obsolete and can be removed in the future.
func ResetOffloadingGitConfig(ctx context.Context, repo *localrepo.Repo, praefectTxManager transaction.Manager) error {
	// Using regex here is safe as all offloading promisor remote-related configurations
	// are prefixed with "remote.<OffloadingPromisorRemote>". This follows the logic
	// in `SetOffloadingGitConfig`. If any new logic is added to `SetOffloadingGitConfig`
	// in the future, the reset logic should be updated accordingly.
	regex := fmt.Sprintf("remote.%s", OffloadingPromisorRemote)

	if err := repo.UnsetMatchingConfig(ctx, regex, praefectTxManager); err != nil {
		return fmt.Errorf("unset Git config: %w", err)
	}
	return nil
}

// PerformRepackingForOffloading performs a full repacking task using the git-repack(1) command
// for the purpose of offloading. It also adds a .promisor file to mark the pack file
// as a promisor pack file, which is used specifically for offloading.
func PerformRepackingForOffloading(ctx context.Context, repo *localrepo.Repo, filter, filterToDir string) error {
	count, err := stats.LooseObjects(ctx, repo)
	if err != nil {
		return fmt.Errorf("count loose objects: %w", err)
	}
	if count > 0 {
		return fmt.Errorf("loose objects when performing repack for offloading")
	}

	repackOpts := []gitcmd.Option{
		// Do a full repack.
		gitcmd.Flag{Name: "-a"},
		// Delete loose objects made redundant by this repack.
		gitcmd.Flag{Name: "-d"},
		// Don't include objects part of alternate.
		gitcmd.Flag{Name: "-l"},

		// Apply the specified filter to determine which objects to include in the repack.
		gitcmd.ValueFlag{Name: "--filter", Value: filter},

		// Relocate the pack files containing objects that match the specified filter to the designated directory.
		// The "pack" serves as a file prefix. The relocated pack files will reside in
		// filterToDir, and their filenames will adhere to the format:
		// pack-<hash>.[pack, idx, rev]
		gitcmd.ValueFlag{Name: "--filter-to", Value: filepath.Join(filterToDir, "pack")},
	}

	repackCfg := config.RepackObjectsConfig{
		WriteBitmap:         false,
		WriteMultiPackIndex: true,
	}

	if err := PerformRepack(ctx, repo, repackCfg, repackOpts...); err != nil {
		return fmt.Errorf("perform repack for offloading: %w", err)
	}

	// Add .promisor file. The .promisor file is used to identify pack files
	// as promisor pack files. This file has no content and serves solely as a
	// marker.
	repoPath, err := repo.Path(ctx)
	if err != nil {
		return fmt.Errorf("getting repository path: %w", err)
	}
	packfilesPath := filepath.Join(repoPath, "objects", "pack")
	entries, err := os.ReadDir(packfilesPath)
	if err != nil {
		return fmt.Errorf("reading packfiles directory: %w", err)
	}

	// The .promisor file should have the same name as the pack file.
	var packFile []string
	for _, entry := range entries {
		entryName := entry.Name()
		if strings.HasPrefix(entryName, "pack-") && strings.HasSuffix(entryName, ".pack") {
			packFile = append(packFile, strings.TrimSuffix(entryName, ".pack"))
		}

	}
	if len(packFile) != 1 {
		return fmt.Errorf("expect just one pack file")
	}
	err = os.WriteFile(filepath.Join(repoPath, "objects", "pack", packFile[0]+".promisor"), []byte{}, mode.File)
	if err != nil {
		return fmt.Errorf("create promisor file: %w", err)
	}

	return nil
}

// OffloadingFileTransferResult is the result of uploading files to offloading storage
type OffloadingFileTransferResult struct {
	Succeeded []string
	Failed    []string
	Cancelled []string
}

// UploadToOffloadingStorage uploads all files from the specified fromPath to the offloading
// bucket under the given toPrefix. If any file upload fails, the entire upload process
// is cancelled. Additionally, any successfully uploaded files will be deleted as part of
// the rollback process to ensure consistency.
func UploadToOffloadingStorage(ctx context.Context, client OffloadingStorageClient,
	fromPath, toPrefix string) (res OffloadingFileTransferResult, err error) {

	var needRollback bool
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer func() {
		if needRollback {
			// TODO we need to be strict on res.Succeeded here
			// is it with fileDirectory or just file base.
			client.TryDelete(ctx, toPrefix, res.Succeeded)
		}
	}()

	// Ensure the prefix is empty
	hasObjects, err := client.HasObjects(ctx, toPrefix)
	if err != nil {
		return res, fmt.Errorf("check if offloading storage has objects: %w", err)
	}
	if hasObjects {
		return res, fmt.Errorf("offloading storage has objects")
	}

	var filesToUpload []string
	err = filepath.Walk(fromPath, func(path string, info fs.FileInfo, err error) error {
		if err != nil {
			return err
		}
		if !info.IsDir() {
			filesToUpload = append(filesToUpload, path)
		}
		return nil
	})
	if err != nil {
		return res, fmt.Errorf("walk path %s: %w", fromPath, err)
	}

	var wg sync.WaitGroup
	var mu sync.Mutex

	// We only have three pack files: .idx, .rev, and .pack.
	// Hence, it is fine to use a separate goroutine for each file.
	for _, f := range filesToUpload {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			err := client.Upload(ctx, path, toPrefix)
			select {
			case <-ctx.Done():
				mu.Lock()
				res.Cancelled = append(res.Cancelled, f)
				mu.Unlock()
			default:
				// Process result
				mu.Lock()
				if err != nil {
					res.Failed = append(res.Failed, f)
					needRollback = true
					cancel()
				} else {
					res.Succeeded = append(res.Succeeded, f)
				}
				mu.Unlock()
			}
		}(f)
	}

	wg.Wait()
	return res, nil

}

// TODO downloading
// Downloading will not remove from bucket, becuase this process is run in staging fomr commit
// it is possible that commit is not commited or apply failure. It is when the commit is successful
// we can remove the files from bucket.
func DownloadFromOffloadStorage(ctx context.Context, client OffloadingStorageClient,
	fromPrefix string, toPath string) (res OffloadingFileTransferResult, err error) {
	objectsToDownload, err := client.List(ctx, fromPrefix)
	if err != nil {
		return res, fmt.Errorf("list objects: %w", err)
	}
	if len(objectsToDownload) == 0 {
		return res, fmt.Errorf("no objects to download")
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var wg sync.WaitGroup
	var mu sync.Mutex

	for _, f := range objectsToDownload {
		wg.Add(1)
		go func(path string) {
			defer wg.Done()
			destFile := filepath.Join(toPath, filepath.Base(f))
			err := client.Download(ctx, filepath.Join(fromPrefix, f), destFile)
			select {
			case <-ctx.Done():
				mu.Lock()
				res.Cancelled = append(res.Cancelled, f)
				mu.Unlock()
			default:
				// Process result
				mu.Lock()
				if err != nil {
					cancel()
					res.Failed = append(res.Failed, f)
				} else {
					res.Succeeded = append(res.Succeeded, f)
				}
				mu.Unlock()
			}
		}(f)
	}

	wg.Wait()
	if len(res.Succeeded) != len(objectsToDownload) {
		return res, fmt.Errorf("downloading from offloading storage failed")
	}
	return res, nil
}
