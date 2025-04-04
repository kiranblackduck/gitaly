package clientcontexthandler

import (
	"context"
	"encoding/base64"
	"encoding/json"

	grpcmw "github.com/grpc-ecosystem/go-grpc-middleware"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/metadata"
	"gitlab.com/gitlab-org/labkit/correlation"
	"google.golang.org/grpc"
)

func addCorrelationIDToClientContext(ctx context.Context) (context.Context, error) {
	gitalyClientContextEncoded := metadata.GetValue(ctx, metadata.ClientContextMetadataKey)
	gitalyClientContextDecoded, err := base64.StdEncoding.DecodeString(gitalyClientContextEncoded)
	if err != nil {
		return nil, err
	}

	// Create a map to store the decoded JSON
	var gitalyClientContext = make(map[string]interface{})

	if string(gitalyClientContextDecoded) != "" {
		// Unmarshal the JSON string into the map
		if err = json.Unmarshal([]byte(gitalyClientContextDecoded), &gitalyClientContext); err != nil {
			return nil, err
		}
	}

	gitalyClientContext["correlation_id"] = correlation.ExtractFromContext(ctx)

	jsonBytes, err := json.Marshal(gitalyClientContext)
	if err != nil {
		return nil, err
	}

	base64String := base64.StdEncoding.EncodeToString(jsonBytes)

	return metadata.ReplaceInIncomingContext(ctx, metadata.ClientContextMetadataKey, base64String), nil
}

// UnaryInterceptor returns a Unary Interceptor that initializes and injects a log.CustomFields object into the context
func UnaryInterceptor(ctx context.Context, req interface{}, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (interface{}, error) {

	ctx, err := addCorrelationIDToClientContext(ctx)
	if err != nil {
		return nil, err
	}

	res, err := handler(ctx, req)

	return res, err
}

// StreamInterceptor returns a Stream Interceptor that initializes and injects a log.CustomFields object into the context
func StreamInterceptor(srv interface{}, stream grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
	ctx, err := addCorrelationIDToClientContext(stream.Context())
	if err != nil {
		return err
	}

	wrapped := grpcmw.WrapServerStream(stream)
	wrapped.WrappedContext = ctx

	return handler(srv, wrapped)
}
