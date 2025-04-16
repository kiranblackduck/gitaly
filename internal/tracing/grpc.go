package tracing

import (
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
)

// GRPCOption configures a gRPC-related setting.
type GRPCOption func(*grpcOptions)

type grpcOptions struct {
	propagator        propagation.TextMapPropagator
	tracerProvider    trace.TracerProvider
	filterSpan        func(string) bool
	spanNameFormatter func(string) string
}

// WithGRPCPropagator sets the propagator for the gRPC client or server handler.
func WithGRPCPropagator(p propagation.TextMapPropagator) GRPCOption {
	return func(o *grpcOptions) {
		o.propagator = p
	}
}

// WithGRPCFilterSpan sets a filter that determines whether a span should be created.
func WithGRPCFilterSpan(f func(string) bool) GRPCOption {
	return func(o *grpcOptions) {
		o.filterSpan = f
	}
}

// WithGRPCSpanNameFormatter sets a custom span name formatter.
func WithGRPCSpanNameFormatter(f func(string) string) GRPCOption {
	return func(o *grpcOptions) {
		o.spanNameFormatter = f
	}
}

// NewClientHandler creates a new gRPC client middleware handler that traces gRPC calls.
// This function is the recommended replacement for the deprecated UnaryClientInterceptor
// and StreamClientInterceptor functions.
func NewClientHandler(opts ...GRPCOption) grpc.UnaryClientInterceptor {
	// Default options
	options := &grpcOptions{
		propagator:     otel.GetTextMapPropagator(),
		tracerProvider: otel.GetTracerProvider(),
	}

	// Apply options
	for _, opt := range opts {
		opt(options)
	}

	// Create handler options
	handlerOpts := []otelgrpc.Option{
		otelgrpc.WithTracerProvider(options.tracerProvider),
		otelgrpc.WithPropagators(options.propagator),
	}

	// Create the interceptor directly
	return otelgrpc.UnaryClientInterceptor(handlerOpts...)
}

// NewStreamClientHandler creates a new gRPC client middleware handler for streaming RPCs.
func NewStreamClientHandler(opts ...GRPCOption) grpc.StreamClientInterceptor {
	// Default options
	options := &grpcOptions{
		propagator:     otel.GetTextMapPropagator(),
		tracerProvider: otel.GetTracerProvider(),
	}

	// Apply options
	for _, opt := range opts {
		opt(options)
	}

	// Create handler options
	handlerOpts := []otelgrpc.Option{
		otelgrpc.WithTracerProvider(options.tracerProvider),
		otelgrpc.WithPropagators(options.propagator),
	}

	// Create the interceptor directly
	return otelgrpc.StreamClientInterceptor(handlerOpts...)
}

// NewServerHandler creates a new gRPC server middleware handler that traces gRPC calls.
// This function is the recommended replacement for the deprecated UnaryServerInterceptor
// and StreamServerInterceptor functions.
func NewServerHandler(opts ...GRPCOption) grpc.UnaryServerInterceptor {
	// Default options
	options := &grpcOptions{
		propagator:     otel.GetTextMapPropagator(),
		tracerProvider: otel.GetTracerProvider(),
	}

	// Apply options
	for _, opt := range opts {
		opt(options)
	}

	// Create handler options
	handlerOpts := []otelgrpc.Option{
		otelgrpc.WithTracerProvider(options.tracerProvider),
		otelgrpc.WithPropagators(options.propagator),
	}

	// Create the interceptor directly
	return otelgrpc.UnaryServerInterceptor(handlerOpts...)
}

// NewStreamServerHandler creates a new gRPC server middleware handler for streaming RPCs.
func NewStreamServerHandler(opts ...GRPCOption) grpc.StreamServerInterceptor {
	// Default options
	options := &grpcOptions{
		propagator:     otel.GetTextMapPropagator(),
		tracerProvider: otel.GetTracerProvider(),
	}

	// Apply options
	for _, opt := range opts {
		opt(options)
	}

	// Create handler options
	handlerOpts := []otelgrpc.Option{
		otelgrpc.WithTracerProvider(options.tracerProvider),
		otelgrpc.WithPropagators(options.propagator),
	}

	// Create the interceptor directly
	return otelgrpc.StreamServerInterceptor(handlerOpts...)
}
