package featureflag

// RefIterator enables the use of mailmap feature in GitLab
var RefIterator = NewFeatureFlag(
	"ref_iterator",
	"v18.3.0",
	"https://gitlab.com/gitlab-org/gitaly/-/issues/6839",
	true,
)
