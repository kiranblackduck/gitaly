package featureflag

// GRPCCompression enables grpc compression
var GRPCCompression = NewFeatureFlag(
	"grpc_compression",
	"v18.3.0",
	"https://gitlab.com/gitlab-org/gitaly/-/issues/5656",
	false,
)
