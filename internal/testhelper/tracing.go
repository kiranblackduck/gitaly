package testhelper

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

type stubTracingReporterConfig struct {
	sampler trace.Sampler
}

// StubTracingReporterOption is a function that modifies the config of stubbed tracing reporter
type StubTracingReporterOption func(*stubTracingReporterConfig)

// NeverSampled is an option that makes the stubbed tracer never sample spans
func NeverSampled() StubTracingReporterOption {
	return func(conf *stubTracingReporterConfig) {
		conf.sampler = trace.NeverSample()
	}
}

// StubTracingReporter stubs the distributed tracing's global tracer provider.
// It returns an in-memory exporter that records all generated spans along the way.
// The data is cleaned up afterward after the test is done.
func StubTracingReporter(t *testing.T, opts ...StubTracingReporterOption) (*tracetest.InMemoryExporter, func()) {
	conf := &stubTracingReporterConfig{
		sampler: trace.AlwaysSample(),
	}
	for _, opt := range opts {
		opt(conf)
	}

	exporter := tracetest.NewInMemoryExporter()

	tp := trace.NewTracerProvider(
		trace.WithSampler(conf.sampler),
		trace.WithSyncer(exporter),
	)
	oldProvider := otel.GetTracerProvider()
	oldPropagator := otel.GetTextMapPropagator()

	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))

	return exporter, func() {
		require.NoError(t, tp.Shutdown(context.Background()))
		otel.SetTracerProvider(oldProvider)
		otel.SetTextMapPropagator(oldPropagator)
	}
}

// Span is a struct that provides a more test-friendly way to assert distributed tracing spans.
type Span struct {
	// Operation is the name of the operation being traced.
	Operation string
	// StartTime is the point in time when the span started.
	StartTime time.Time
	// Duration captures the elapsed time of the operation traced by the span.
	Duration time.Duration
	// Tags is a map that contains key-value pairs of stringified tags associated with the span.
	Tags map[string]string
}

// ReportedSpans function converts the spans that were captured by the stubbed reporter into an
// assertable data structure.
func ReportedSpans(t *testing.T, exporter *tracetest.InMemoryExporter) []*Span {
	var reportedSpans []*Span
	for _, sdkSpan := range exporter.GetSpans() {
		reportedSpan := &Span{
			Operation: sdkSpan.Name,
			StartTime: sdkSpan.StartTime,
			Duration:  sdkSpan.EndTime.Sub(sdkSpan.StartTime),
			Tags:      map[string]string{},
		}

		for _, attr := range sdkSpan.Attributes {
			reportedSpan.Tags[string(attr.Key)] = fmt.Sprintf("%v", attr.Value.AsInterface())
		}
		reportedSpans = append(reportedSpans, reportedSpan)
	}
	return reportedSpans
}
