package featureflag

// NoCatfileForRefs enables the use of mailmap feature in GitLab
var NoCatfileForRefs = NewFeatureFlag(
	"no_catfile_for_refs",
	"v18.2.0",
	"https://gitlab.com/gitlab-org/gitaly/-/issues/5394",
	true,
)
