package tracing

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	oteltrace "go.opentelemetry.io/otel/trace"
)

func TestEnvCarrier(t *testing.T) {
	t.Run("conversion", func(t *testing.T) {
		// Create an environment slice
		env := []string{
			"PATH=/usr/bin",
			"HOME=/home/user",
		}

		// Convert to carrier
		carrier := envToCarrier(env)

		// Check the values
		assert.Equal(t, "/usr/bin", carrier.Get("PATH"))
		assert.Equal(t, "/home/user", carrier.Get("HOME"))

		// Test adding a value
		carrier.Set("TEST", "value")
		assert.Equal(t, "value", carrier.Get("TEST"))

		// Test the keys
		keys := carrier.Keys()
		assert.Len(t, keys, 3)

		// Convert back to env
		newEnv := carrier.toEnv()
		assert.Len(t, newEnv, 3)

		// Verify each environment variable exists
		envMap := make(map[string]bool)
		for _, e := range newEnv {
			envMap[e] = true
		}
		
		assert.Contains(t, envMap, "PATH=/usr/bin", "PATH should be in environment")
		assert.Contains(t, envMap, "HOME=/home/user", "HOME should be in environment")
		assert.Contains(t, envMap, "TEST=value", "TEST should be in environment")
	})
}

func TestNewEnvInjector(t *testing.T) {
	t.Run("injectsTraceContext", func(t *testing.T) {
		// Set up a propagator that we can control
		prop := propagation.TraceContext{}
		otel.SetTextMapPropagator(prop)

		// Create a real tracer using an exporter that records spans
		spanRecorder := tracetest.NewSpanRecorder()
		tp := trace.NewTracerProvider(
			trace.WithSampler(trace.AlwaysSample()),
			trace.WithSpanProcessor(spanRecorder),
		)
		
		// Set the trace provider for this test
		originalTP := otel.GetTracerProvider()
		defer otel.SetTracerProvider(originalTP)
		otel.SetTracerProvider(tp)

		// Create a context with a span
		ctx, span := tp.Tracer("test").Start(context.Background(), "test-span")
		defer span.End()

		// Create the injector
		injector := NewEnvInjector()

		// Inject into environment
		env := []string{"ORIGINAL=value"}
		newEnv := injector(ctx, env)

		// The new environment should be longer because trace context vars were added
		assert.Greater(t, len(newEnv), len(env), "expected more environment variables")

		// Should include at least traceparent
		hasTraceparent := false
		for _, e := range newEnv {
			if strings.HasPrefix(e, "traceparent=") {
				hasTraceparent = true
				break
			}
		}
		assert.True(t, hasTraceparent, "traceparent not found in environment")

		// Original values should be preserved
		originalFound := false
		for _, e := range newEnv {
			if e == "ORIGINAL=value" {
				originalFound = true
				break
			}
		}
		assert.True(t, originalFound, "original environment variable not preserved")
	})
}

func TestExtractFromEnv(t *testing.T) {
	t.Run("extractsValidTraceContext", func(t *testing.T) {
		// Set up a propagator
		prop := propagation.TraceContext{}
		otel.SetTextMapPropagator(prop)

		// Create a traceparent string
		traceparent := "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"

		// Create an environment with trace context
		env := []string{
			"PATH=/usr/bin",
			"traceparent=" + traceparent,
		}

		// Extract the context
		ctx := ExtractFromEnv(env)

		// Check that we got a valid span context
		spanContext := oteltrace.SpanContextFromContext(ctx)
		require.True(t, spanContext.IsValid(), "span context is not valid")

		// Check that the trace ID matches
		expectedTraceID := oteltrace.TraceID{0x4b, 0xf9, 0x2f, 0x35, 0x77, 0xb3, 0x4d, 0xa6, 0xa3, 0xce, 0x92, 0x9d, 0x0e, 0x0e, 0x47, 0x36}
		assert.Equal(t, expectedTraceID, spanContext.TraceID())

		// Check that the span ID matches
		expectedSpanID := oteltrace.SpanID{0x00, 0xf0, 0x67, 0xaa, 0x0b, 0xa9, 0x02, 0xb7}
		assert.Equal(t, expectedSpanID, spanContext.SpanID())
	})
}
