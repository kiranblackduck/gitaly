package snapshot

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"gitlab.com/gitlab-org/gitaly/v16/internal/featureflag"
)

var (
	// GitalySnapshotFileIncludePatterns defines the list of include patterns for selecting
	// files during a repository snapshot. There are four types of supported patterns:
	//
	// 1. Exact file: Matches a specific file path.
	//    Example: "objects/info/commit-graph" matches only that exact file.
	//
	// 2. Prefix pattern: Matches all files and directories under a given path prefix.
	//    The '*' wildcard is required.
	//    Example: "refs/*" matches all files and directories under the "refs/" directory.
	//
	// 3. Postfix pattern: Matches files with a specific suffix within a given directory.
	//    The '*' wildcard is required and must follow the format: <dir>/*.suffix.
	//    This pattern does not match files in nested subdirectories.
	//
	//    Example: "objects/pack/*.pack" matches all `.pack` files directly under "objects/pack/",
	//    but "objects/pack/*.pack" will not match "objects/pack/x/y/z.pack".
	//
	// 4. Special range pattern: Matches a range of directories by expanding a range notation.
	//    Example: "objects/00~ff/*" expands to include all files under "objects/00/" through "objects/ff/".
	GitalySnapshotFileIncludePatterns = []string{
		// special identifier
		"objects/00~ff/*",

		// exact files
		"config", ".gitaly-full-repack-timestamp",
		"gitaly-language.stats",
		"HEAD", "packed-refs", "objects/info/alternates",
		//"objects/info/packs",
		"objects/info/commit-graph",
		"objects/info/commit-graphs/commit-graph-chain",
		"objects/pack/multi-pack-index",

		// prefix patterns
		"reftable/*",
		"refs/*",
		"custom_hooks/*",

		// postfix patterns
		"objects/info/commit-graphs/*.graph",
		"objects/pack/*.pack",
		"objects/pack/*.idx",
		"objects/pack/*.rev",
		"objects/pack/*.bitmap",
	}

	// GitalySnapshotFileExcludePatterns is the list of exclude patterns for snapshot files in when
	// taking snapshot. Only postfix pattern is supported, e.g. "refs/heads/*.lock"
	GitalySnapshotFileExcludePatterns = []string{
		"refs/heads/*.lock",
		"refs/tags/*.lock",
	}
)

// Filter is an interface to determine whether a given path should be included in a snapshot.
type Filter interface {
	Matches(ctx context.Context, path string, isDir bool) bool
}

// gitalySnapshotFilter filters Git repository files to determine which ones
// should be included in a snapshot. It applies the include and exclude patterns
// to efficiently select files based on their paths.
type gitalySnapshotFilter struct {
	includeIndex *map[string]struct{}
	excludeIndex *map[string]struct{}
}

// NewSnapshotFilter create a filter to determine which files should be included in a repository snapshot.
func NewSnapshotFilter() Filter {
	filter := &gitalySnapshotFilter{}
	filter.includeIndex = &map[string]struct{}{}
	filter.excludeIndex = &map[string]struct{}{}
	filter.buildIndex(GitalySnapshotFileIncludePatterns, GitalySnapshotFileExcludePatterns)
	return filter
}

// buildIndex initializes the filter.index with given include and exclude lists.
func (f *gitalySnapshotFilter) buildIndex(includeList, excludeList []string) {
	for _, path := range includeList {
		addToIndex(path, f.includeIndex)
	}
	for _, path := range excludeList {
		(*f.excludeIndex)[path] = struct{}{}
	}
}

func addToIndex(filePath string, index *map[string]struct{}) {
	switch filePath {
	case "objects/00~ff/*":
		// Put objects/00/* to objects/ff/* into the index
		(*index)["objects"] = struct{}{}
		for i := 0; i < 256; i++ {
			(*index)[fmt.Sprintf("objects%c%02x%c*", os.PathSeparator, i, os.PathSeparator)] = struct{}{}
		}
	default:
		// "." is to ensure the inclusion of the top-level directory during the iteration.
		(*index)["."] = struct{}{}
		// For example, given the path "objects/pack/multi-pack-index",
		// we need to add the following entries to the index:
		// "objects", "objects/pack", and "objects/pack/multi-pack-index".
		// This ensures that directory traversal (e.g., checking the "objects" directory) succeeds.
		split := strings.Split(filePath, string(os.PathSeparator))
		var key string
		for _, e := range split {
			if e == "." || e == "" {
				continue
			}
			key = filepath.Join(key, e)
			if _, ok := (*index)[key]; !ok {
				(*index)[key] = struct{}{}
			}
		}
	}
}

// Matches checks if a given file or directory should be included in the snapshot based on the filter.
func (f *gitalySnapshotFilter) Matches(ctx context.Context, file string, isDir bool) bool {
	if !featureflag.SnapshotFilter.IsEnabled(ctx) {
		// disabled snapshot filter feature pass everything
		return true
	}

	if isDir {
		if _, exIdxHit := (*f.excludeIndex)[file]; exIdxHit {
			return false
		}
		if _, inIdxHit := (*f.includeIndex)[file]; inIdxHit {
			return inIdxHit
		}
	}

	// Exact file match
	if _, inIdxHit := (*f.includeIndex)[file]; inIdxHit {
		return true
	}
	// process file with ext, i.e. Postfix pattern, e.g. objects/pack/*.pack
	if ext := filepath.Ext(file); ext != "" {
		// For example, if we encounter the path "objects/pack/pack-abc.pack",
		// it is transformed into "objects/pack/*.pack" for matching against entries in the index.
		file = filepath.Join(filepath.Dir(file), "*"+ext)
		if _, exIdxHit := (*f.excludeIndex)[file]; exIdxHit {
			return false
		}
		if _, inIdxHit := (*f.includeIndex)[file]; inIdxHit {
			return true
		}
	}

	// Process prefix patterns. For example, given the path "refs/remotes/origin/main",
	// we split it into: refs, refs/remotes, refs/remotes/origin. Then we search for matches
	// using the patterns: "refs/*", "refs/remotes/*", and "refs/remotes/origin/*".
	// Note: we do not search "refs", "refs/remotes", or "refs/remotes/origin" directly,
	// because these entries are added to enable matching files under them:  they do not imply that
	// all files under those paths are matches.
	// The trailing '*' indicates that all entries under the given path should be considered.
	split := strings.Split(file, string(os.PathSeparator))
	var dirToSearch string
	for _, e := range split {
		dirToSearch = filepath.Join(dirToSearch, e)
		if _, inIdxHit := (*f.includeIndex)[filepath.Join(dirToSearch, "*")]; inIdxHit {
			return true
		}
	}

	return false
}
