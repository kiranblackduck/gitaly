package tracing

import (
	"context"
	"errors"
	"strings"

	grpcmwmetadata "github.com/grpc-ecosystem/go-grpc-middleware/v2/metadata"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
)

// ErrInvalidSpanContext is returned when a span context could not be extracted from the environment variables.
var ErrInvalidSpanContext = errors.New("invalid span context")

// ExtractSpanContextFromEnv extracts a SpanContext from the environment variable list. The caller
// usually passes the result of os.Environ() into this method.
func ExtractSpanContextFromEnv(envs []string) (trace.SpanContext, error) {
	envMap := environAsMap(envs)

	ctx := context.Background()
	propagator := otel.GetTextMapPropagator()
	ctx = propagator.Extract(ctx, propagation.MapCarrier(envMap))

	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return trace.SpanContext{}, ErrInvalidSpanContext
	}

	return spanContext, nil
}

// UnaryPassthroughInterceptor is a client gRPC unary interceptor that rewrites a span context into
// the outgoing metadata of the call. It is useful for intermediate systems who don't want to
// start new spans.
func UnaryPassthroughInterceptor(spanContext trace.SpanContext) grpc.UnaryClientInterceptor {
	return func(parentCtx context.Context, method string, req, reply interface{}, cc *grpc.ClientConn, invoker grpc.UnaryInvoker, opts ...grpc.CallOption) error {
		ctxWithSpanContext := trace.ContextWithRemoteSpanContext(parentCtx, spanContext)
		ctxWithMetadata := injectSpanContext(ctxWithSpanContext)
		return invoker(ctxWithMetadata, method, req, reply, cc, opts...)
	}
}

// StreamPassthroughInterceptor is equivalent to UnaryPassthroughInterceptor, but for streaming
// gRPC calls.
func StreamPassthroughInterceptor(spanContext trace.SpanContext) grpc.StreamClientInterceptor {
	return func(parentCtx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string, streamer grpc.Streamer, opts ...grpc.CallOption) (grpc.ClientStream, error) {
		ctxWithSpanContext := trace.ContextWithRemoteSpanContext(parentCtx, spanContext)
		ctxWithMetadata := injectSpanContext(ctxWithSpanContext)
		return streamer(ctxWithMetadata, desc, cc, method, opts...)
	}
}

func injectSpanContext(ctx context.Context) context.Context {
	md := grpcmwmetadata.ExtractOutgoing(ctx).Clone()

	propagator := otel.GetTextMapPropagator()
	propagator.Inject(ctx, metadataTextMap(md))

	return md.ToOutgoing(ctx)
}

func environAsMap(env []string) map[string]string {
	envMap := make(map[string]string, len(env))
	for _, v := range env {
		s := strings.SplitN(v, "=", 2)
		if len(s) == 2 {
			envMap[s[0]] = s[1]
		}
	}
	return envMap
}

// metadataTextMap is a wrapper for gRPC's metadata.MD. It implements propagation.TextMapCarrier,
// which is to set opentelemetry-related fields.
type metadataTextMap metadata.MD

func (m metadataTextMap) Get(key string) string {
	values := metadata.MD(m).Get(key)
	if len(values) == 0 {
		return ""
	}
	return values[0]
}

func (m metadataTextMap) Set(key, val string) {
	m[strings.ToLower(key)] = []string{val}
}

func (m metadataTextMap) Keys() []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
