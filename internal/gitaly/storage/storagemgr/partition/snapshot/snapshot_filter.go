package snapshot

import (
	"regexp"
	"strings"

	"gitlab.com/gitlab-org/gitaly/v16/internal/git/housekeeping"
)

var (
	exactInMatchPaths = map[string]struct{}{
		".":                             {},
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

	// regexInMatches contains the include path patterns.
	// When adding a new pattern to this list, ensure that all its prefix directories
	// are also added to the exactInMatchPaths map.
	// For example, if you add a pattern like "^xx/yy/.*", you must also add "xx" and "xx/yy"
	// to exactInMatchPaths to maintain proper directory structure in the filter index.
	regexInMatches = []string{
		`^objects/[0-9a-f]{2}.*`,
		`^objects/pack/.*\.(pack|idx|rev|bitmap)$`,
		`^objects/info/commit-graphs/.*\.graph$`,
		`^custom_hooks/.*`,
		`^packed-refs.*`,
		`^reftable/.*`,
		`^refs/.*`,
	}

	// regexExMatches contains the path patterns used to exclude files from the snapshot.
	// Any path matching a pattern in this list will be filtered out.
	regexExMatches = []string{
		`^refs/.*\.lock$`,
	}
)

// Filter is an interface to determine whether a given path should be included in a snapshot.
type Filter interface {
	Matches(path string, isDir bool) bool
}
type defaultFilter struct{}

// NewDefaultFilter create a dummy filter that will include everything.
func NewDefaultFilter() Filter {
	return &defaultFilter{}
}

func (f *defaultFilter) Matches(path string, isDir bool) bool {
	// Don't include worktrees in the snapshot. All of the worktrees in the repository should be leftover
	// state from before transaction management was introduced as the transactions would create their
	// worktrees in the snapshot.
	if path == housekeeping.WorktreesPrefix || path == housekeeping.GitlabWorktreePrefix {
		return false
	}
	return true
}

// regexSnapshotFilter is a filter based on regex patterns.
type regexSnapshotFilter struct {
	exactIncludeMatcher *map[string]struct{}
	regexIncludeMatcher *regexp.Regexp
	regexExcludeMatcher *regexp.Regexp
}

// NewRegexSnapshotFilter create a regex based filter to determine which files should be included in a repository snapshot.
func NewRegexSnapshotFilter() Filter {
	pattern := strings.Join(regexInMatches, "|")
	regexIncludeMatcher := regexp.MustCompile(pattern)

	var regexExcludeMatcher *regexp.Regexp
	if len(regexExMatches) != 0 {
		pattern = strings.Join(regexExMatches, "|")
		regexExcludeMatcher = regexp.MustCompile(pattern)
	}

	return &regexSnapshotFilter{
		exactIncludeMatcher: &exactInMatchPaths,
		regexIncludeMatcher: regexIncludeMatcher,
		regexExcludeMatcher: regexExcludeMatcher,
	}
}

// Matches checks if a given file or directory should be included in the snapshot based on the filter.
func (r *regexSnapshotFilter) Matches(file string, isDir bool) bool {
	// try exactMatcher first
	if _, found := (*r.exactIncludeMatcher)[file]; found {
		return true
	}

	// otherwise try regexMatcher
	if r.regexExcludeMatcher != nil {
		if r.regexIncludeMatcher.MatchString(file) && !r.regexExcludeMatcher.MatchString(file) {
			return true
		}
	} else {
		if r.regexIncludeMatcher.MatchString(file) {
			return true
		}
	}

	return false
}
