//nolint:spancheck
package tracing

import (
	"context"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	"go.opentelemetry.io/otel/trace/noop"
)

// Tags is a key-value map. It is used to set tags for a span
type Tags map[string]any

// AttributeString creates a string attribute for OpenTelemetry spans
func AttributeString(key string, value string) attribute.KeyValue {
	return attribute.String(key, value)
}

// AttributeInt creates an int attribute for OpenTelemetry spans
func AttributeInt(key string, value int) attribute.KeyValue {
	return attribute.Int(key, value)
}

// AttributeBool creates a bool attribute for OpenTelemetry spans
func AttributeBool(key string, value bool) attribute.KeyValue {
	return attribute.Bool(key, value)
}

// AttributeFloat64 creates a float64 attribute for OpenTelemetry spans
func AttributeFloat64(key string, value float64) attribute.KeyValue {
	return attribute.Float64(key, value)
}

// WithStartTime creates a span start option with a specified time
func WithStartTime(t time.Time) trace.SpanStartOption {
	return trace.WithTimestamp(t)
}

// WithEndTime creates a span end option with a specified time
func WithEndTime(t time.Time) trace.SpanEndOption {
	return trace.WithTimestamp(t)
}

// StartSpan creates a new span with name and options (mostly tags). This function is a wrapper for
// underlying tracing libraries. This method should only be used at the entrypoint of the program.
func StartSpan(ctx context.Context, spanName string, tags Tags, opts ...trace.SpanStartOption) (trace.Span, context.Context) {
	tracer := otel.Tracer("gitaly")
	attributes := tagsToAttributes(tags)
	if len(attributes) > 0 {
		opts = append(opts, trace.WithAttributes(attributes...))
	}

	ctx, span := tracer.Start(ctx, spanName, opts...)
	return span, ctx
}

// StartSpanIfHasParent creates a new span if the context already has an existing span. This function
// adds a simple validation to prevent orphan spans outside interested code paths. It returns a dummy
// span, which acts as normal span, but does absolutely nothing and is not recorded later.
func StartSpanIfHasParent(ctx context.Context, spanName string, tags Tags, opts ...trace.SpanStartOption) (trace.Span, context.Context) {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		noopTracer := noop.NewTracerProvider().Tracer("gitaly")
		ctx, span := noopTracer.Start(ctx, spanName)
		return span, ctx
	}

	tracer := otel.Tracer("gitaly")
	attributes := tagsToAttributes(tags)
	if len(attributes) > 0 {
		opts = append(opts, trace.WithAttributes(attributes...))
	}

	ctx, span := tracer.Start(ctx, spanName, opts...)
	return span, ctx
}

// DiscardSpanInContext discards the current active span from the context. This function is helpful
// when the current code path enters an area shared by other code paths. Git catfile cache is a
// good example of this type of span.
func DiscardSpanInContext(ctx context.Context) context.Context {
	spanContext := trace.SpanContextFromContext(ctx)
	if !spanContext.IsValid() {
		return ctx
	}

	// Create a new context with the same values but without the span context
	// We copy all values from the original context to preserve them
	return trace.ContextWithSpanContext(ctx, trace.SpanContext{})
}

// IsSampled tells whether a span belongs to a sampled trace
func IsSampled(ctx context.Context) bool {
	spanContext := trace.SpanContextFromContext(ctx)
	return spanContext.IsSampled()
}

func tagsToAttributes(tags Tags) []attribute.KeyValue {
	if len(tags) == 0 {
		return nil
	}

	attributes := make([]attribute.KeyValue, 0, len(tags))
	for key, value := range tags {
		attributes = append(attributes, attribute.String(key, toString(value)))
	}
	return attributes
}

func toString(value any) string {
	if value == nil {
		return ""
	}
	if s, ok := value.(string); ok {
		return s
	}
	return ""
}
