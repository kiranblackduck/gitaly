package tracing

import (
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/embedded"
)

// NoopSpan is a dummy span implementing trace.Span interface.
type NoopSpan struct {
	embedded.Span
}

// End does nothing.
func (s *NoopSpan) End(...trace.SpanEndOption) {}

// AddEvent does nothing.
func (s *NoopSpan) AddEvent(string, ...trace.EventOption) {}

// IsRecording returns false.
func (s *NoopSpan) IsRecording() bool { return false }

// RecordError does nothing.
func (s *NoopSpan) RecordError(error, ...trace.EventOption) {}

// SpanContext returns an empty span context.
func (s *NoopSpan) SpanContext() trace.SpanContext { return trace.SpanContext{} }

// SetStatus does nothing.
func (s *NoopSpan) SetStatus(codes.Code, string) {}

// SetName does nothing.
func (s *NoopSpan) SetName(string) {}

// SetAttributes does nothing.
func (s *NoopSpan) SetAttributes(...attribute.KeyValue) {}

// TracerProvider returns the global tracer provider.
func (s *NoopSpan) TracerProvider() trace.TracerProvider { return otel.GetTracerProvider() }

// AddLink does nothing.
func (s *NoopSpan) AddLink(trace.Link) {}
