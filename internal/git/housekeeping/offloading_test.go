package housekeeping

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/packfile"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/transaction"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper/text"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
)

func TestSetOffloadingGitConfig(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)

	for _, tc := range []struct {
		desc           string
		url            string
		filter         string
		expectedErr    error
		expectedConfig []string
	}{
		{
			desc:        "can set offload remote",
			url:         "fake://offload/promisor/url",
			filter:      "blob:none",
			expectedErr: nil,
			expectedConfig: []string{
				"remote.offload.fetch +refs/heads/*:refs/remotes/offload/*",
				"remote.offload.partialclonefilter blob:none",
				"remote.offload.url fake://offload/promisor/url",
				"remote.offload.promisor true",
			},
		},
		{
			desc:           "fail when remote url is empty",
			url:            "",
			filter:         "blob:none",
			expectedErr:    fmt.Errorf("set offloading config: promisor remote url missing"),
			expectedConfig: []string{},
		},
		{
			desc:           "fail when filter is empty",
			url:            "fake://offload/promisor/url",
			filter:         "",
			expectedErr:    fmt.Errorf("set offloading config: filter missing"),
			expectedConfig: []string{},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg,
				gittest.CreateRepositoryConfig{
					SkipCreationViaService: true,
				})
			repo := localrepo.NewTestRepo(t, cfg, repoProto)

			require.Equal(t, tc.expectedErr,
				SetOffloadingGitConfig(ctx, repo, tc.url, tc.filter,
					&transaction.MockManager{}))

			if tc.expectedErr == nil {
				regex := fmt.Sprintf("remote.%s", OffloadingPromisorRemote)
				output := gittest.Exec(t, cfg, "-C", repoPath, "config", "--get-regexp", regex)
				require.ElementsMatch(t,
					tc.expectedConfig,
					strings.Split(text.ChompBytes(output), "\n"),
				)
			}
		})
	}
}

func TestResetOffloadingGitConfig(t *testing.T) {
	t.Parallel()
	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)

	t.Run("only remove offloading promisor Git configurations", func(t *testing.T) {
		repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg,
			gittest.CreateRepositoryConfig{
				SkipCreationViaService: true,
			})
		repo := localrepo.NewTestRepo(t, cfg, repoProto)

		// Get a snapshot of repository configuration before applying configuration changes.
		output := gittest.Exec(t, cfg, "-C", repoPath, "config", "--list", "--local")
		beforeConfigs := strings.Split(text.ChompBytes(output), "\n")

		// Apply an offload configuration.
		url := "fake://offload/promisor/url"
		filter := "blob:none"
		require.NoError(t, SetOffloadingGitConfig(ctx, repo, url, filter, &transaction.MockManager{}))
		require.NoError(t, SetOffloadingGitConfig(ctx, repo, url, filter, &transaction.MockManager{}))

		// Ensure that the configuration changes have been successfully applied.
		output = gittest.Exec(t, cfg, "-C", repoPath, "config", "--list", "--local")
		modifiedConfigs := strings.Split(text.ChompBytes(output), "\n")
		require.ElementsMatch(t, append([]string{
			fmt.Sprintf("remote.%s.fetch=+refs/heads/*:refs/remotes/%s/*", OffloadingPromisorRemote, OffloadingPromisorRemote),
			fmt.Sprintf("remote.%s.partialclonefilter=%s", OffloadingPromisorRemote, filter),
			fmt.Sprintf("remote.%s.url=%s", OffloadingPromisorRemote, url),
			fmt.Sprintf("remote.%s.promisor=true", OffloadingPromisorRemote),
		}, beforeConfigs...), modifiedConfigs)

		// Execute the reset operation to roll back the configuration.
		require.NoError(t, ResetOffloadingGitConfig(ctx, repo, &transaction.MockManager{}))

		// Other unrelated configurations remain unaffected.
		// The modified configurations are restored to their original state.
		output = gittest.Exec(t, cfg, "-C", repoPath, "config", "--list", "--local")
		afterConfigs := strings.Split(text.ChompBytes(output), "\n")
		require.ElementsMatch(t, beforeConfigs, afterConfigs)
	})
}

func TestPerformRepackingForOffloading(t *testing.T) {
	t.Parallel()

	t.Run("error when loose objects", func(t *testing.T) {
		ctx := testhelper.Context(t)
		cfg := testcfg.Build(t)

		repo, _, _, _ := setUpRepoForOffloading(t, ctx, cfg)

		filter := "blob:none"
		filterTo := testhelper.TempDir(t)
		err := PerformRepackingForOffloading(ctx, repo, filter, filterTo)
		require.Equal(t, err, fmt.Errorf("loose objects when performing repack for offloading"))
	})

	t.Run("repack without loose objects", func(t *testing.T) {
		ctx := testhelper.Context(t)
		cfg := testcfg.Build(t)

		repo, commits, trees, blobs := setUpRepoForOffloading(t, ctx, cfg)
		repoPath, _ := repo.Path(ctx)
		// Remove loose objects to ensure they do not interfere with the repack process.
		gittest.Exec(t, cfg, "-C", repoPath, "gc")

		filter := "blob:none"
		filterTo := testhelper.TempDir(t)
		err := PerformRepackingForOffloading(ctx, repo, filter, filterTo)
		require.NoError(t, err)
		repoPackDir := filepath.Join(repoPath, "objects", "pack")

		// Assert one and only one promisor file is created
		entries, err := os.ReadDir(repoPackDir)
		require.NoError(t, err)
		var promisorFileCount int
		var midxFileCount int
		for _, entry := range entries {
			entryName := entry.Name()
			if strings.HasPrefix(entryName, "pack-") && strings.HasSuffix(entryName, ".promisor") {
				promisorFileCount++
			}
			if strings.EqualFold(entryName, "multi-pack-index") {
				midxFileCount++
			}
		}
		require.Equal(t, promisorFileCount, 1)
		require.Equal(t, midxFileCount, 1)

		// Assert actual objects left-over packfile
		var expectedLeftOverObjects []git.ObjectID
		expectedLeftOverObjects = append(expectedLeftOverObjects, commits...)
		expectedLeftOverObjects = append(expectedLeftOverObjects, trees...)
		actualLeftOverObjects := readObjectsFromPackFile(t, ctx, cfg, repo, repoPackDir)
		require.ElementsMatch(t, expectedLeftOverObjects, actualLeftOverObjects)

		// Assert actual objects in new packfile
		expectedMovedAwayObjects := blobs
		actualMovedAwayObjects := readObjectsFromPackFile(t, ctx, cfg, repo, filterTo)
		require.ElementsMatch(t, expectedMovedAwayObjects, actualMovedAwayObjects)

		// Assert logical view point of Git. After repacking with the filter blob:none, all blob objects are
		// missing because they are moved to the "filterTo" path. As a result, their object hashes start with a
		// "?" while the commit and tree objects remain in the repository.
		output := gittest.Exec(t, cfg, "-C", repoPath, "rev-list", "--objects", "--all", "--missing=print", "--no-object-names")
		var expectObjectHashList []string
		for _, blob := range actualLeftOverObjects {
			expectObjectHashList = append(expectObjectHashList, string(blob))
		}
		for _, blob := range expectedMovedAwayObjects {
			// Blobs are filtered, hence missing. Their hash are prefixed with "?".
			expectObjectHashList = append(expectObjectHashList, "?"+string(blob))
		}

		var actualObjectHashList []string
		actualObjectHashList = append(actualObjectHashList, strings.Split(text.ChompBytes(output), "\n")...)
		require.ElementsMatch(t, expectObjectHashList, actualObjectHashList)
	})
}

func setUpRepoForOffloading(t *testing.T, ctx context.Context, cfg config.Cfg) (
	repo *localrepo.Repo,
	commits []git.ObjectID,
	trees []git.ObjectID,
	blobs []git.ObjectID,
) {
	repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg,
		gittest.CreateRepositoryConfig{
			SkipCreationViaService: true,
		})
	repo = localrepo.NewTestRepo(t, cfg, repoProto)
	require.DirExists(t, repoPath)
	// We set up the repository with the following object structure:
	// - Four blobs
	// - Three trees
	// - One commit
	blobs = gittest.WriteBlobs(t, cfg, repoPath, 4)
	subsubTree := gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
		{Path: "subsubfile", Mode: "100644", OID: blobs[0]},
	})
	trees = append(trees, subsubTree)
	subTree := gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
		{Path: "subfile", Mode: "100644", OID: blobs[1]},
		{Path: "subsubdir", Mode: "040000", OID: subsubTree},
	})
	trees = append(trees, subTree)
	commitTree := gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
		{Path: "LICENSE", Mode: "100644", OID: blobs[2]},
		{Path: "README.md", Mode: "100644", OID: blobs[3]},
		{Path: "subdir", Mode: "040000", OID: subTree},
	})
	trees = append(trees, commitTree)

	commitID := gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch("main"), gittest.WithTree(commitTree))
	commits = append(commits, commitID)

	return repo, commits, trees, blobs
}

func readObjectsFromPackFile(t *testing.T, ctx context.Context, cfg config.Cfg, repo *localrepo.Repo, packfileDir string) []git.ObjectID {
	entries, err := os.ReadDir(packfileDir)
	require.NoError(t, err)

	// Find the idx file
	var idxFile string
	for _, entry := range entries {
		if filepath.Ext(entry.Name()) == ".idx" {
			idxFile = entry.Name()
			break
		}
	}
	require.NotEmpty(t, idxFile)

	// Verify if the index file and associated packfile is valid.
	packfileIndex := filepath.Join(packfileDir, idxFile)
	repoPath, _ := repo.Path(ctx)
	gittest.Exec(t, cfg, "-C", repoPath, "verify-pack", packfileIndex)

	// Read all objects from the packfile
	cmdFactory := gittest.NewCommandFactory(t, cfg)
	index, err := packfile.ReadIndexWithGitCmdFactory(cmdFactory, repo, testhelper.SharedLogger(t), packfileIndex)
	require.NoError(t, err)

	var objectOIDs []git.ObjectID
	for _, obj := range index.Objects {
		objectOIDs = append(objectOIDs, git.ObjectID(obj.OID))
	}
	return objectOIDs
}

type mockOffloadingStorageClient struct {
	t      *testing.T
	bucket string
	once   sync.Once
}

func newMockOffloadingStorageClient(t *testing.T, bucket string) *mockOffloadingStorageClient {
	tmp := testhelper.TempDir(t)
	err := os.MkdirAll(filepath.Join(tmp, bucket), 0750)
	require.NoError(t, err)
	return &mockOffloadingStorageClient{
		bucket: bucket,
		t:      t,
		once:   sync.Once{},
	}
}

// Upload of the mock client simulates an upload scenario where
// the first two file uploads are successful,
// but the third file upload results in an error, triggering the cancellation
// of all subsequent uploads.
func (r *mockOffloadingStorageClient) Upload(ctx context.Context, path string, bucketPrefix string) error {
	r.once.Do(func() {
		err := os.MkdirAll(filepath.Join(r.bucket, bucketPrefix), 0750)
		require.NoError(r.t, err)
	})
	base := filepath.Base(path)
	fileNameSplit := strings.Split(path, ".")
	fileSeqStr := fileNameSplit[1]
	fileSeq, _ := strconv.Atoi(fileSeqStr)
	signalCh := make(chan error)
	go func() {
		defer close(signalCh)

		var delay time.Duration
		if fileSeq <= 1 {
			//err := os.WriteFile(filepath.Join(r.bucket, bucketPrefix, base), []byte("mockOffloadingStorageClient"), 0o666)
			input, err := os.ReadFile(path)
			require.NoError(r.t, err)

			err = os.WriteFile(filepath.Join(r.bucket, bucketPrefix, base), input, 0644)
			require.NoError(r.t, err)
			signalCh <- nil
			return
		} else if fileSeq == 2 {
			delay = 200 * time.Millisecond
		} else {
			delay = 500 * time.Millisecond
		}
		// Use a ticker for the delay
		ticker := time.NewTicker(delay)
		defer ticker.Stop()

		select {
		case <-ticker.C:
			signalCh <- fmt.Errorf("an error happened")
		case <-ctx.Done():
			//r.t.Log("Context canceled during delay")
			return
		}
	}()

	for {
		select {
		case <-ctx.Done():
			return nil
		case s := <-signalCh:
			return s
		}
	}
}
func (r *mockOffloadingStorageClient) TryDelete(ctx context.Context, bucketPrefix string, objects []string) map[string]error {
	res := make(map[string]error)
	for _, object := range objects {
		err := os.Remove(filepath.Join(r.bucket, bucketPrefix, filepath.Base(object)))
		if err != nil {
			res[object] = err
		} else {
			res[object] = nil
		}
	}
	return res
}
func (r *mockOffloadingStorageClient) HasObjects(ctx context.Context, bucketPrefix string) (bool, error) {
	count := 0
	if _, err := os.Stat(filepath.Join(r.bucket, bucketPrefix)); os.IsNotExist(err) {
		// not exist
		return false, nil
	} else if err != nil {
		return false, err
	}
	err := filepath.WalkDir(filepath.Join(r.bucket, bucketPrefix), func(path string, file fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !file.IsDir() {
			count++
		}

		return nil
	})
	if err != nil {
		return false, err
	}
	if count > 0 {
		return true, nil
	}
	return false, nil
}
func (r *mockOffloadingStorageClient) List(ctx context.Context, bucketPrefix string) ([]string, error) {
	var res []string
	err := filepath.WalkDir(filepath.Join(r.bucket, bucketPrefix), func(path string, file fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !file.IsDir() {
			res = append(res, path)
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return res, nil
}

// TODO add doc
func (r *mockOffloadingStorageClient) Download(ctx context.Context, bucketPath string, localPath string) error {
	fileNameSplit := strings.Split(bucketPath, ".")
	fileSeqStr := fileNameSplit[1]
	fileSeq, _ := strconv.Atoi(fileSeqStr)
	signalCh := make(chan error)
	go func() {
		defer close(signalCh)
		var delay time.Duration
		if fileSeq <= 1 {
			signalCh <- nil
			return
		} else if fileSeq == 2 {
			delay = 200 * time.Millisecond
		} else {
			delay = 500 * time.Millisecond
		}
		// Use a ticker for the delay
		ticker := time.NewTicker(delay)
		defer ticker.Stop()

		select {
		case <-ticker.C:
			signalCh <- fmt.Errorf("an error happened")
		case <-ctx.Done():
			fmt.Println("Context canceled during delay")
			return
		}
	}()

	for {
		select {
		case <-ctx.Done():
			fmt.Println("Context canceled, exiting...")
			return nil
		case s := <-signalCh:
			return s
		}
	}
}
