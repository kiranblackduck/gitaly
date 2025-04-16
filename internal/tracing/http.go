package tracing

import (
	"net/http"

	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
)

// HTTPOption configures an HTTP-related setting.
type HTTPOption func(*httpOptions)

type httpOptions struct {
	propagator propagation.TextMapPropagator
}

// WithPropagator sets the propagator for the HTTP round tripper.
func WithPropagator(p propagation.TextMapPropagator) HTTPOption {
	return func(o *httpOptions) {
		o.propagator = p
	}
}

// NewRoundTripper wraps an http.RoundTripper with OpenTelemetry tracing.
// If no RoundTripper is provided, http.DefaultTransport is used.
// This function replaces labkit's tracing.NewRoundTripper().
func NewRoundTripper(rt http.RoundTripper, opts ...HTTPOption) http.RoundTripper {
	// Default options
	options := &httpOptions{
		propagator: otel.GetTextMapPropagator(),
	}

	// Apply options
	for _, opt := range opts {
		opt(options)
	}

	// If no RoundTripper is provided, use the default transport
	if rt == nil {
		rt = http.DefaultTransport
	}

	// Create an otelhttp RoundTripper that wraps the provided RoundTripper
	return otelhttp.NewTransport(rt,
		otelhttp.WithTracerProvider(otel.GetTracerProvider()),
		otelhttp.WithPropagators(options.propagator),
	)
}

// WrapHandler wraps an http.Handler with OpenTelemetry tracing.
// This is useful for instrumenting HTTP servers.
func WrapHandler(handler http.Handler, operation string, opts ...HTTPOption) http.Handler {
	// Default options
	options := &httpOptions{
		propagator: otel.GetTextMapPropagator(),
	}

	// Apply options
	for _, opt := range opts {
		opt(options)
	}

	return otelhttp.NewHandler(
		handler,
		operation,
		otelhttp.WithTracerProvider(otel.GetTracerProvider()),
		otelhttp.WithPropagators(options.propagator),
	)
}
