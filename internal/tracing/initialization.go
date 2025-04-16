package tracing

import (
	"context"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

// Config holds the configuration for initializing a tracer.
type Config struct {
	// ServiceName is the name of the service being traced.
	ServiceName string
	// ConnectionString is the connection string for the tracing backend.
	// Format is typically: protocol://host:port
	ConnectionString string
	// SamplingRatio is the ratio of traces to sample (0.0-1.0)
	SamplingRatio float64
}

// TracerCloser is a simple wrapper around the cleanup function for a tracer.
type TracerCloser struct {
	shutdownFunc func() error
}

// Close implements io.Closer for TracerCloser.
func (tc *TracerCloser) Close() error {
	if tc.shutdownFunc != nil {
		return tc.shutdownFunc()
	}
	return nil
}

// NoopCloser is a no-op closer.
type NoopCloser struct{}

// Close implements io.Closer for NoopCloser.
func (NoopCloser) Close() error { return nil }

// InitOption configures an initialization setting.
type InitOption func(*Config)

// WithServiceName sets the service name for the tracer.
func WithServiceName(serviceName string) InitOption {
	return func(c *Config) {
		c.ServiceName = serviceName
	}
}

// WithConnectionString sets the connection string for the tracer.
func WithConnectionString(connectionString string) InitOption {
	return func(c *Config) {
		c.ConnectionString = connectionString
	}
}

// WithSamplingRatio sets the sampling ratio for the tracer.
func WithSamplingRatio(ratio float64) InitOption {
	return func(c *Config) {
		c.SamplingRatio = ratio
	}
}

// Initialize sets up an OpenTelemetry tracer.
// It returns an io.Closer that should be called when shutting down the application.
//
// It supports configuration through:
// 1. The provided options
// 2. The GITLAB_TRACING environment variable (if opts don't specify a connection string)
func Initialize(opts ...InitOption) io.Closer {
	// Default configuration
	cfg := &Config{
		ServiceName:   "gitaly",
		SamplingRatio: 0.1, // Default to sampling 10% of traces
	}

	// Apply options
	for _, opt := range opts {
		opt(cfg)
	}

	// If no connection string provided via options, check GITLAB_TRACING env var
	if cfg.ConnectionString == "" {
		if envConnStr := os.Getenv("GITLAB_TRACING"); envConnStr != "" {
			cfg.ConnectionString = envConnStr
		}
	}

	// If still no connection string, return a no-op implementation
	if cfg.ConnectionString == "" {
		return &NoopCloser{}
	}

	// Parse the connection string
	protocol, endpoint, options, err := parseConnectionString(cfg.ConnectionString)
	if err != nil {
		return &NoopCloser{}
	}

	// Check for service name in options
	if svcName, ok := options["service_name"]; ok {
		cfg.ServiceName = svcName
	}

	// Create a resource describing the service
	res, err := resource.New(context.Background(),
		resource.WithAttributes(
			semconv.ServiceName(cfg.ServiceName),
		),
	)
	if err != nil {
		return &NoopCloser{}
	}

	// Set up the exporter based on protocol
	var exporter sdktrace.SpanExporter
	ctx := context.Background()

	switch strings.ToLower(protocol) {
	case "otlp", "otlp-grpc":
		exporter, err = createOTLPGRPCExporter(ctx, endpoint, options)
	case "otlp-http":
		exporter, err = createOTLPHTTPExporter(ctx, endpoint, options)
	case "jaeger":
		// Legacy protocol support - convert to OTLP
		exporter, err = createOTLPGRPCExporter(ctx, endpoint, options)
	default:
		err = fmt.Errorf("unsupported protocol: %s", protocol)
	}

	if err != nil {
		return &NoopCloser{}
	}

	// Create batch span processor
	bsp := sdktrace.NewBatchSpanProcessor(exporter)

	// Set sampling ratio
	sampler := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(cfg.SamplingRatio))

	// Create tracer provider
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sampler),
		sdktrace.WithResource(res),
		sdktrace.WithSpanProcessor(bsp),
	)

	// Set global propagator
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	// Set global tracer provider
	otel.SetTracerProvider(tp)

	// Return a closer that will shut down the tracer provider
	return &TracerCloser{
		shutdownFunc: func() error {
			return tp.Shutdown(context.Background())
		},
	}
}

// parseConnectionString parses a connection string into protocol, endpoint, and options.
// Supports both OpenTelemetry native format and GitLab's GITLAB_TRACING format
// (opentracing://provider?params).
func parseConnectionString(connStr string) (protocol, endpoint string, options map[string]string, err error) {
	// Handle empty connection string
	if connStr == "" {
		return "", "", nil, fmt.Errorf("empty connection string")
	}

	// Parse URL
	u, err := url.Parse(connStr)
	if err != nil {
		return "", "", nil, fmt.Errorf("failed to parse connection string: %w", err)
	}

	// Extract protocol
	protocol = u.Scheme
	if protocol == "" {
		return "", "", nil, fmt.Errorf("no protocol specified in connection string")
	}

	// Extract options from query parameters
	options = make(map[string]string)
	for k, v := range u.Query() {
		if len(v) > 0 {
			options[k] = v[0]
		}
	}

	// Handle the opentracing:// scheme specially (GITLAB_TRACING format)
	if protocol == "opentracing" {
		// The provider is in the host section
		provider := u.Host
		if provider == "" {
			return "", "", nil, fmt.Errorf("no provider specified in opentracing connection string")
		}

		// Map OpenTracing providers to OpenTelemetry protocols
		switch provider {
		case "jaeger":
			protocol = "otlp-grpc"
			// Default Jaeger endpoint if not specified
			endpoint = "localhost:4317"
			if udpEndpoint, ok := options["udp_endpoint"]; ok {
				// Parse the UDP endpoint to extract host:port
				parts := strings.Split(udpEndpoint, ":")
				if len(parts) == 2 {
					// We'll use the host from UDP endpoint but with the OTLP port
					endpoint = parts[0] + ":4317"
				}
			}
		case "datadog":
			protocol = "otlp-http"
			endpoint = "localhost:4318"
			options["datadog"] = "true"
		case "lightstep":
			protocol = "otlp-grpc"
			endpoint = "ingest.lightstep.com:443"
			if lightstepHost, ok := options["host"]; ok {
				endpoint = lightstepHost
			}
		case "stackdriver":
			protocol = "otlp-grpc"
			endpoint = "monitoring.googleapis.com:443"
		default:
			// For unknown providers, default to OTLP gRPC
			protocol = "otlp-grpc"
			endpoint = "localhost:4317"
		}

		// Add a note about the provider for diagnostics
		options["original_provider"] = provider
	} else {
		// For non-opentracing schemes, extract endpoint from the host section
		endpoint = u.Host
		if endpoint == "" {
			return "", "", nil, fmt.Errorf("no endpoint specified in connection string")
		}
	}

	return protocol, endpoint, options, nil
}

// createOTLPGRPCExporter creates an OTLP gRPC exporter.
func createOTLPGRPCExporter(ctx context.Context, endpoint string, options map[string]string) (sdktrace.SpanExporter, error) {
	opts := []otlptracegrpc.Option{
		otlptracegrpc.WithEndpoint(endpoint),
	}

	// Check if we need insecure connection
	if insecure, ok := options["insecure"]; ok && insecure == "true" {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}

	return otlptrace.New(ctx, otlptracegrpc.NewClient(opts...))
}

// createOTLPHTTPExporter creates an OTLP HTTP exporter.
func createOTLPHTTPExporter(ctx context.Context, endpoint string, options map[string]string) (sdktrace.SpanExporter, error) {
	opts := []otlptracehttp.Option{
		otlptracehttp.WithEndpoint(endpoint),
	}

	// Check if we need insecure connection
	if insecure, ok := options["insecure"]; ok && insecure == "true" {
		opts = append(opts, otlptracehttp.WithInsecure())
	}

	return otlptrace.New(ctx, otlptracehttp.NewClient(opts...))
}
