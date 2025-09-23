package featureflag

// DiffAlgorithm enables users to set a diff algorithm per file path
var DiffAlgorithm = NewFeatureFlag(
	"diff_algorithm",
	"v18.2.0",
	"https://gitlab.com/gitlab-org/gitaly/-/issues/6791",
	false,
)
