package snapshot

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/featureflag"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
)

var (
	exactInMatchPaths = map[string]struct{}{
		"config":                        {},
		".gitaly-full-repack-timestamp": {},
		"gitaly-language.stats":         {},
		"custom_hooks":                  {},
		"HEAD":                          {},
		"refs":                          {},
		"packed-refs":                   {},
		"reftable":                      {},
		"objects":                       {},
		"objects/info":                  {},
		"objects/info/alternates":       {},
		"objects/info/commit-graph":     {},
		"objects/info/commit-graphs":    {},
		"objects/info/packs":            {},
		"objects/info/commit-graphs/commit-graph-chain": {},
		"objects/pack":                  {},
		"objects/pack/multi-pack-index": {},
	}
	regexInMatches = []string{
		`^objects/[0-9a-f]{2}.*`,
		`^objects/pack/.*\.(pack|idx|rev|bitmap)$`,
		`^objects/info/commit-graphs/.*\.graph$`,
		`^custom_hooks/.*`,
		`^packed-refs.*`,
		`^reftable/.*`,
		`^refs/.*`,
	}
	regexExMatches = []string{
		`^refs/.*\.lock$`,
	}
)

func TestSnapshotMatcher(t *testing.T) {
	t.Parallel()

	ctx := testhelper.Context(t)
	type resultInfo struct {
		isDir      bool
		shouldPass bool
	}
	fileShouldPass := &resultInfo{false, true}
	dirShouldPass := &resultInfo{true, true}
	fileShouldNotPass := &resultInfo{false, false}
	dirShouldNotPass := &resultInfo{true, false}

	for _, tc := range []struct {
		desc           string
		expectedResult map[string]*resultInfo
	}{
		{
			desc: "metadata files that should pass",
			expectedResult: map[string]*resultInfo{
				"config":                        fileShouldPass,
				".gitaly-full-repack-timestamp": fileShouldPass,
				"gitaly-language.stats":         fileShouldPass,
			},
		},
		{
			desc: "directories that should pass",
			expectedResult: map[string]*resultInfo{
				"custom_hooks":               dirShouldPass,
				"refs":                       dirShouldPass,
				"refs/heads/":                dirShouldPass,
				"refs/tags/":                 dirShouldPass,
				"reftable":                   dirShouldPass,
				"objects":                    dirShouldPass,
				"objects/info":               dirShouldPass,
				"objects/pack":               dirShouldPass,
				"objects/info/commit-graphs": dirShouldPass,
			},
		},
		{
			desc: "object related files that should pass",
			expectedResult: map[string]*resultInfo{
				"objects/info/alternates":                                                                   fileShouldPass,
				"objects/info/commit-graph":                                                                 fileShouldPass,
				"objects/info/commit-graphs/commit-graph-chain":                                             fileShouldPass,
				"objects/pack/multi-pack-index":                                                             fileShouldPass,
				"objects/12/3f7d4e2cba986d43d9a4d5e58e1f2305f0c0b6a1":                                       fileShouldPass,
				"objects/a6/a6f4d6cb2e1b9a7930e01db68bc3c1f5943733e52ff6cb7b2dcf1a4738d29c18":               fileShouldPass,
				"objects/info/commit-graphs/graph-1.graph":                                                  fileShouldPass,
				"objects/pack/pack-1234567890abcdef1234567890abcdef12345678.pack":                           fileShouldPass,
				"objects/pack/pack-1234567890abcdef1234567890abcdef12345678.idx":                            fileShouldPass,
				"objects/pack/pack-1234567890abcdef1234567890abcdef12345678.rev":                            fileShouldPass,
				"objects/pack/pack-1234567890abcdef1234567890abcdef12345678.bitmap":                         fileShouldPass,
				"objects/pack/pack-9c07ab982ccbd33e3ea1a8b2048b1c6c3d1f6e5bcbfa3d3ce13e6ec01e5935f2.pack":   fileShouldPass,
				"objects/pack/pack-c81a913b8b08f7d69bfaab9a9db9a1d8a9ec4ef9b4e556290cb9a8cf867e3d04.idx":    fileShouldPass,
				"objects/pack/pack-1a35b2d0f2f3c0adca8b5c1d3a98b09e0a3fa5d4516c2d5e5cce9b21a7b9f3a2.rev":    fileShouldPass,
				"objects/pack/pack-5fa2f4c4e8c3a9e1dc7f5e4c8b1a0dbf0c2d3f4b1d5a6c9e3e8b7d0c4f9a2e61.bitmap": fileShouldPass,
			},
		},
		{
			desc: "ref related files that should pass",
			expectedResult: map[string]*resultInfo{
				"HEAD":                     fileShouldPass,
				"packed-refs":              fileShouldPass,
				"refs/heads/master":        fileShouldPass,
				"refs/heads/feature-x":     fileShouldPass,
				"refs/remotes/origin/main": fileShouldPass,
				"refs/tags/v1.0.0":         fileShouldPass,
				"reftable/0x000000000001-0x000000000004-b74a713a.ref": fileShouldPass,
				"reftable/tables.list":                                fileShouldPass,
			},
		},
		{
			desc: "metadata files or dirs that should be rejected",
			expectedResult: map[string]*resultInfo{
				"description":     fileShouldNotPass,
				"info":            dirShouldNotPass,
				"hooks":           dirShouldNotPass,
				"worktrees":       dirShouldNotPass,
				"gitlab-worktree": dirShouldNotPass,
			},
		},
		{
			desc: "git objects related files that should be rejected",
			expectedResult: map[string]*resultInfo{
				"objects/pack/pack-234567890abcdef1234567890abcdef12345678.keep":                           fileShouldNotPass,
				"objects/pack/pack-1234567890abcdef1234567890abcdef12345678.mtime":                         fileShouldNotPass,
				"objects/pack/pack-3ed1a7c8f0b2e4c1d9a8e3f4b0c5d6a1b9f3e7c4d2b1f0e8a3c7d5b2e0a9c6d3.keep":  fileShouldNotPass,
				"objects/pack/pack-0b2e4c1d9a3ed1a7c8f8e3f4b0c5d6a1b9f3e7c4d2b1f0e8a3c7d5b2e0a9abcd.mtime": fileShouldNotPass,
				"refs/heads/main.lock": fileShouldNotPass,
			},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			matcher := newRegexBasedFilter(featureflag.SnapshotFilter.IsDisabled(ctx))
			for snapshotPath, expectedResult := range tc.expectedResult {
				require.Equal(t, expectedResult.shouldPass, matcher.Matches(snapshotPath, expectedResult.isDir), "Mismatch for path %s", snapshotPath)
			}

			filter := NewSnapshotFilter(featureflag.SnapshotFilter.IsDisabled(ctx))
			for snapshotPath, expectedResult := range tc.expectedResult {
				require.Equal(t, expectedResult.shouldPass, filter.Matches(snapshotPath, expectedResult.isDir), "Mismatch for path %s", snapshotPath)
			}
		})
	}
}

func BenchmarkFilterPerformance(b *testing.B) {
	ctx := testhelper.Context(b)
	regexMatcher := newRegexBasedFilter(featureflag.SnapshotFilter.IsDisabled(ctx))
	customMatcher := NewSnapshotFilter(featureflag.SnapshotFilter.IsDisabled(ctx))

	// A local existing repo can also be used to speed up the benchmark
	// e.g. repoPath=/xxx/yyy/zzz/gitlab/.git
	repoPath := setupBenchmarkRepo(b, ctx)

	b.Run("regex based filter", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			err := walkRepo(repoPath, regexMatcher)
			if err != nil {
				b.Fatalf("regex filter failed: %v", err)
			}
		}
	})

	b.Run("customized gitaly snapshot filter", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			err := walkRepo(repoPath, customMatcher)
			if err != nil {
				b.Fatalf("custom filter failed: %v", err)
			}
		}
	})
}

// regexBasedFilter is a filter implementation that uses regular expressions.
// The benefit of this approach is that the pattern syntax is based on regex,
// which is widely understood and expressive. However, performance may be limited
// by the efficiency of the regex engine.
//
// This implementation serves two main purposes:
//  1. To compare its results with those of gitalySnapshotFilter to ensure correctness.
//     Since regex patterns are easy to understand, any mismatches can help identify
//     misconfigurations in gitalySnapshotFilter.
//  2. To compare its performance with gitalySnapshotFilter.
type regexBasedFilter struct {
	disabled            bool
	exactIncludeMatcher *map[string]struct{}
	regexIncludeMatcher *regexp.Regexp
	regexExcludeMatcher *regexp.Regexp
}

func newRegexBasedFilter(disabled bool) Filter {
	pattern := strings.Join(regexInMatches, "|")
	regexIncludeMatcher := regexp.MustCompile(pattern)

	var regexExcludeMatcher *regexp.Regexp
	if len(regexExMatches) != 0 {
		pattern = strings.Join(regexExMatches, "|")
		regexExcludeMatcher = regexp.MustCompile(pattern)
	}

	return &regexBasedFilter{
		disabled:            disabled,
		exactIncludeMatcher: &exactInMatchPaths,
		regexIncludeMatcher: regexIncludeMatcher,
		regexExcludeMatcher: regexExcludeMatcher,
	}
}

func (sm *regexBasedFilter) Matches(snapshotPath string, isDir bool) bool {
	// try exactMatcher first
	if sm.disabled {
		return true
	}

	if _, found := (*sm.exactIncludeMatcher)[snapshotPath]; found {
		return true
	}

	// otherwise try regexMatcher
	if sm.regexExcludeMatcher != nil {
		if sm.regexIncludeMatcher.MatchString(snapshotPath) && !sm.regexExcludeMatcher.MatchString(snapshotPath) {
			return true
		}
	} else {
		if sm.regexIncludeMatcher.MatchString(snapshotPath) {
			return true
		}
	}

	return false
}

func walkRepo(repoPath string, matcher Filter) error {
	if err := filepath.WalkDir(repoPath, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}

		if d.IsDir() {
			return nil
		}

		relPath, err := filepath.Rel(repoPath, path)
		if err != nil {
			return fmt.Errorf("calculating path relative to repo root: %w", err)
		}
		if relPath != "." {
			if ok := matcher.Matches(relPath, d.IsDir()); !ok {
				return nil
			}
		}

		return nil
	}); err != nil {
		return fmt.Errorf("walking directory: %w", err)
	}

	return nil
}

// setupBenchmarkRepos create a repo with a lot of loose objects file, refs and a bunch of
// garbage file such as .keep in packs and .lock in refs
func setupBenchmarkRepo(tb testing.TB, ctx context.Context) string {
	tb.Helper()
	cfg := testcfg.Build(tb)
	_, repoPath := gittest.CreateRepository(tb, ctx, cfg, gittest.CreateRepositoryConfig{
		SkipCreationViaService: true,
	})

	blobNum := 10000
	for i := 0; i < blobNum; i++ {
		gittest.WriteBlob(tb, cfg, repoPath, []byte(strconv.Itoa(i)))
		err := os.WriteFile(filepath.Join(repoPath, "objects", "pack", fmt.Sprintf("pack-%d.keep", i)), []byte{}, mode.File)
		require.NoError(tb, err)
	}
	refNum := 10000
	for i := 0; i < refNum; i++ {
		branch := fmt.Sprintf("test%d", i)
		commit := gittest.WriteCommit(tb, cfg, repoPath, gittest.WithBranch(branch))
		gittest.WriteCommit(tb, cfg, repoPath, gittest.WithBranch(branch))
		gittest.WriteRef(tb, cfg, repoPath, git.ReferenceName(fmt.Sprintf("refs/heads/%d", i)), commit)
		err := os.WriteFile(filepath.Join(repoPath, "refs", "heads", fmt.Sprintf("%d.lock", i)), []byte{}, mode.File)
		require.NoError(tb, err)
	}

	return repoPath
}
