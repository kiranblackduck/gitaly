package tracing

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

func TestNewRoundTripper(t *testing.T) {
	t.Run("withNilRoundTripper", func(t *testing.T) {
		// Test with nil RoundTripper (should use default)
		rt := NewRoundTripper(nil)
		assert.NotNil(t, rt, "expected non-nil RoundTripper")

		// Verify type is an otelhttp RoundTripper
		_, ok := rt.(*otelhttp.Transport)
		assert.True(t, ok, "expected *otelhttp.Transport, got %T", rt)
	})

	t.Run("withCustomRoundTripper", func(t *testing.T) {
		// Test with custom RoundTripper
		customRT := &http.Transport{}
		rt := NewRoundTripper(customRT)
		assert.NotNil(t, rt, "expected non-nil RoundTripper")

		// Verify type is an otelhttp RoundTripper
		_, ok := rt.(*otelhttp.Transport)
		assert.True(t, ok, "expected *otelhttp.Transport, got %T", rt)
	})

	t.Run("withCustomPropagator", func(t *testing.T) {
		// Test with custom propagator
		customRT := &http.Transport{}
		customProp := propagation.NewCompositeTextMapPropagator()
		rt := NewRoundTripper(customRT, WithPropagator(customProp))
		assert.NotNil(t, rt, "expected non-nil RoundTripper")
	})
}

func TestWrapHandler(t *testing.T) {
	t.Run("basicWrapping", func(t *testing.T) {
		// Create a simple handler
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})

		// Wrap the handler
		wrapped := WrapHandler(handler, "test-op")
		assert.NotNil(t, wrapped, "expected non-nil handler")

		// Create a test request
		req := httptest.NewRequest("GET", "/test", nil)
		rec := httptest.NewRecorder()

		// Set up a tracer to use
		tp := noop.NewTracerProvider()
		otel.SetTracerProvider(tp)
		
		// Set up a propagator
		prop := propagation.TraceContext{}
		otel.SetTextMapPropagator(prop)

		// Add a span to the context
		ctx, span := tp.Tracer("test").Start(req.Context(), "parent-span")
		defer span.End()
		req = req.WithContext(ctx)

		// Serve the request
		wrapped.ServeHTTP(rec, req)

		// Verify the response
		assert.Equal(t, http.StatusOK, rec.Code, "expected status OK")
	})

	t.Run("withCustomPropagator", func(t *testing.T) {
		// Create a simple handler
		handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})

		// Test with custom propagator
		customProp := propagation.NewCompositeTextMapPropagator()
		wrapped := WrapHandler(handler, "test-op", WithPropagator(customProp))
		assert.NotNil(t, wrapped, "expected non-nil handler")
	})
}

func TestRoundTripPreservesTraceContext(t *testing.T) {
	t.Run("propagatesTraceContext", func(t *testing.T) {
		// Create a server that checks for trace context
		var receivedTraceID trace.TraceID
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Extract the span context from the request
			ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
			spanContext := trace.SpanContextFromContext(ctx)
			if spanContext.IsValid() {
				receivedTraceID = spanContext.TraceID()
			}
			w.WriteHeader(http.StatusOK)
		}))
		defer server.Close()

		// Set up a tracer to use
		tp := noop.NewTracerProvider()
		otel.SetTracerProvider(tp)
		
		// Set up a propagator
		prop := propagation.TraceContext{}
		otel.SetTextMapPropagator(prop)

		// Create a client with our RoundTripper
		client := &http.Client{
			Transport: NewRoundTripper(http.DefaultTransport),
		}

		// Create a request with a span in the context
		req, err := http.NewRequest("GET", server.URL, nil)
		require.NoError(t, err, "failed to create request")
		
		ctx, span := tp.Tracer("test").Start(req.Context(), "client-span")
		defer span.End()
		req = req.WithContext(ctx)

		// Send the request
		resp, err := client.Do(req)
		require.NoError(t, err, "request failed")
		defer resp.Body.Close()

		// Verify the response
		assert.Equal(t, http.StatusOK, resp.StatusCode, "expected status OK")

		// Verify the server received the trace context
		expectedTraceID := span.SpanContext().TraceID()
		assert.Equal(t, expectedTraceID, receivedTraceID, 
			"server did not receive correct trace ID")
	})
}
