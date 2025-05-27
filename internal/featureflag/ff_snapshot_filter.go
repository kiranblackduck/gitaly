package featureflag

// SnapshotFilter enables snapshot filter feature.
var SnapshotFilter = NewFeatureFlag(
	"snapshot_filter",
	"v18.1.0",
	"https://gitlab.com/gitlab-org/gitaly/-/issues/5737",
	false,
)
