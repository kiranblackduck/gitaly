package compressionhandler

import (
	"context"

	"gitlab.com/gitlab-org/gitaly/v16/internal/featureflag"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

var compressExcemptRPCs = map[string]interface{}{
	"/gitaly.SmartHTTPService/PostUploadPackWithSidechannel": struct{}{},
	"/gitaly.SSHService/SSHUploadPackWithSidechannel":        struct{}{},
}

func UnaryInterceptor(
	ctx context.Context,
	req interface{},
	info *grpc.UnaryServerInfo,
	handler grpc.UnaryHandler) (interface{}, error) {
	// Enable compression for this response

	if _, ok := compressExcemptRPCs[info.FullMethod]; featureflag.GRPCCompression.IsEnabled(ctx) && !ok {
		grpc.SetHeader(ctx, metadata.Pairs("grpc-encoding", "gzip"))
	}

	// Call the actual handler
	return handler(ctx, req)
}

func StreamInterceptor(
	srv interface{},
	stream grpc.ServerStream,
	info *grpc.StreamServerInfo,
	handler grpc.StreamHandler) error {
	// Enable compression for streaming responses

	if _, ok := compressExcemptRPCs[info.FullMethod]; featureflag.GRPCCompression.IsEnabled(stream.Context()) && !ok {
		stream.SetHeader(metadata.Pairs("grpc-encoding", "gzip"))
	}

	return handler(srv, stream)
}
