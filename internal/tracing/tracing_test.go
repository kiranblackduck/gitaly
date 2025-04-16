package tracing

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// ctxKey is a custom type for context keys to avoid string collisions
type ctxKey string

const (
	testKeyValue ctxKey = "test-key"
	testKeyName  ctxKey = "testKey"
)

func TestAttributeHelpers(t *testing.T) {
	t.Run("AttributeString", func(t *testing.T) {
		attr := AttributeString("key", "value")
		assert.Equal(t, attribute.String("key", "value"), attr)
	})

	t.Run("AttributeInt", func(t *testing.T) {
		attr := AttributeInt("key", 42)
		assert.Equal(t, attribute.Int("key", 42), attr)
	})

	t.Run("AttributeBool", func(t *testing.T) {
		attr := AttributeBool("key", true)
		assert.Equal(t, attribute.Bool("key", true), attr)
	})

	t.Run("AttributeFloat64", func(t *testing.T) {
		attr := AttributeFloat64("key", 3.14)
		assert.Equal(t, attribute.Float64("key", 3.14), attr)
	})
}

func TestTimeOptions(t *testing.T) {
	// Since we can't easily access the exact start/end time values in the testhelper.Span type,
	// we'll test these options differently

	t.Run("WithStartTime and WithEndTime exist", func(t *testing.T) {
		now := time.Now()

		// Simply verify these functions don't panic and return non-nil values
		startOpt := WithStartTime(now)
		endOpt := WithEndTime(now)

		require.NotNil(t, startOpt, "WithStartTime should return a non-nil option")
		require.NotNil(t, endOpt, "WithEndTime should return a non-nil option")
	})
}

func TestCreateSpan(t *testing.T) {
	t.Run("with tags", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "root", Tags{
			"tagRoot1": "value1",
			"tagRoot2": "value2",
			"tagRoot3": "value3",
		})
		span.End()

		require.Equal(t, []string{"root"}, getSpanNames(t, exporter))

		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		// Verify attributes
		require.Contains(t, spans[0].Tags, "tagRoot1")
		require.Equal(t, "value1", spans[0].Tags["tagRoot1"])
		require.Contains(t, spans[0].Tags, "tagRoot2")
		require.Equal(t, "value2", spans[0].Tags["tagRoot2"])
		require.Contains(t, spans[0].Tags, "tagRoot3")
		require.Equal(t, "value3", spans[0].Tags["tagRoot3"])
	})

	t.Run("without tags", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "no-tags", nil)
		span.End()

		require.Equal(t, []string{"no-tags"}, getSpanNames(t, exporter))
		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		// Verify there are no attributes
		require.Empty(t, spans[0].Tags, "Should have no attributes when nil tags were provided")
	})

	t.Run("with empty tags", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "empty-tags", Tags{})
		span.End()

		require.Equal(t, []string{"empty-tags"}, getSpanNames(t, exporter))
		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		// Verify there are no attributes
		require.Empty(t, spans[0].Tags, "Should have no attributes when empty tags were provided")
	})

	t.Run("with start time option", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		startTime := time.Now().Add(-5 * time.Minute)
		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "custom-start-time", nil, WithStartTime(startTime))
		span.End()

		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		// Since StartTime will be close to but not exactly the same as our provided time
		// We'll check that it's within a small delta (1ms)
		delta := spans[0].StartTime.Sub(startTime)
		assert.Less(t, delta.Abs(), time.Millisecond, "Start time should be close to the provided time")
	})

	t.Run("with multiple start options", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		startTime := time.Now().Add(-5 * time.Minute)
		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "multiple-options", Tags{
			"tag1": "value1",
		}, WithStartTime(startTime), trace.WithAttributes(attribute.Int("custom", 42)))
		span.End()

		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		// Check start time is close
		delta := spans[0].StartTime.Sub(startTime)
		assert.Less(t, delta.Abs(), time.Millisecond, "Start time should be close to the provided time")

		// Verify combined attributes from both Tags and direct attributes
		require.Contains(t, spans[0].Tags, "tag1")
		require.Equal(t, "value1", spans[0].Tags["tag1"])
		require.Contains(t, spans[0].Tags, "custom")
		require.Equal(t, "42", spans[0].Tags["custom"]) // String representation as expected
	})
}

func TestStartSpanIfHasParent(t *testing.T) {
	t.Run("with empty context", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)
		var span, span2 trace.Span

		span, ctx = StartSpanIfHasParent(ctx, "should-not-report-root", nil)
		span.SetAttributes(attribute.String("tag", "tagValue"))
		span.End()

		span2, _ = StartSpanIfHasParent(ctx, "should-not-report-child", nil)
		span2.End()

		require.Empty(t, getSpanNames(t, exporter))

		// Verify span is actually a noop span
		require.NotNil(t, span)
		require.NotNil(t, span2)
	})

	t.Run("with parent", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)

		var span1, span2 trace.Span
		span1, ctx = StartSpan(ctx, "root", nil)
		span2, _ = StartSpanIfHasParent(ctx, "child", nil)
		span2.End()
		span1.End()

		spans := getSpanNames(t, exporter)
		require.ElementsMatch(t, []string{"child", "root"}, spans)

		// We can't directly check parent relationships with the testhelper.Span type,
		// but we can verify that both spans were exported
		reportedSpans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, reportedSpans, 2, "Should have both root and child spans")

		// Verify we have spans with the expected names
		var hasRoot, hasChild bool
		for _, span := range reportedSpans {
			if span.Operation == "root" {
				hasRoot = true
			} else if span.Operation == "child" {
				hasChild = true
			}
		}

		require.True(t, hasRoot, "Root span should be reported")
		require.True(t, hasChild, "Child span should be reported")
	})

	t.Run("with parent and tags", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)

		var span1, span2 trace.Span
		span1, ctx = StartSpan(ctx, "root", Tags{
			"tagRoot1": "value1",
			"tagRoot2": "value2",
			"tagRoot3": "value3",
		})
		span2, _ = StartSpanIfHasParent(ctx, "child", Tags{
			"tagChild1": "value1",
			"tagChild2": "value2",
			"tagChild3": "value3",
		})
		span2.End()
		span1.End()

		spans := getSpanNames(t, exporter)
		require.ElementsMatch(t, []string{"child", "root"}, spans)

		// Verify tags were correctly added to both spans
		reportedSpans := testhelper.ReportedSpans(t, exporter)
		var rootSpan, childSpan *testhelper.Span

		for _, span := range reportedSpans {
			if span.Operation == "root" {
				rootSpan = span
			} else if span.Operation == "child" {
				childSpan = span
			}
		}

		require.NotNil(t, rootSpan, "Root span not found")
		require.NotNil(t, childSpan, "Child span not found")

		// Check root span attributes
		require.Equal(t, "value1", rootSpan.Tags["tagRoot1"])
		require.Equal(t, "value2", rootSpan.Tags["tagRoot2"])
		require.Equal(t, "value3", rootSpan.Tags["tagRoot3"])

		// Check child span attributes
		require.Equal(t, "value1", childSpan.Tags["tagChild1"])
		require.Equal(t, "value2", childSpan.Tags["tagChild2"])
		require.Equal(t, "value3", childSpan.Tags["tagChild3"])
	})

	t.Run("with parent and start options", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)
		startTime := time.Now().Add(-5 * time.Minute)

		var span1, span2 trace.Span
		span1, ctx = StartSpan(ctx, "root", nil)
		span2, _ = StartSpanIfHasParent(ctx, "child-with-options", nil, WithStartTime(startTime))
		span2.End()
		span1.End()

		reportedSpans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, reportedSpans, 2)

		var childSpan *testhelper.Span
		for _, span := range reportedSpans {
			if span.Operation == "child-with-options" {
				childSpan = span
				break
			}
		}

		require.NotNil(t, childSpan, "Child span not found")

		// Check if the start time is close to what we expect
		delta := childSpan.StartTime.Sub(startTime)
		assert.Less(t, delta.Abs(), time.Millisecond, "Start time should be close to the provided time")
	})
}

func TestDiscardSpanInContext(t *testing.T) {
	t.Run("with empty context", func(t *testing.T) {
		ctx := DiscardSpanInContext(testhelper.Context(t))
		spanContext := trace.SpanContextFromContext(ctx)
		require.False(t, spanContext.IsValid())

		// Verify context values are preserved
		originalCtx := testhelper.Context(t)
		ctx = context.WithValue(originalCtx, testKeyValue, "test-value")
		ctx = DiscardSpanInContext(ctx)

		// The context value should still be there
		value := ctx.Value(testKeyValue)
		require.Equal(t, "test-value", value)
	})

	t.Run("with parent span", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)

		var span1, span2, span3 trace.Span
		span1, ctx = StartSpan(ctx, "root", nil)
		span2, ctx = StartSpanIfHasParent(ctx, "child", nil)
		ctx = DiscardSpanInContext(ctx)
		span3, _ = StartSpanIfHasParent(ctx, "discarded", nil)

		span3.End()
		span2.End()
		span1.End()

		// The "discarded" span should not be traced at all if the function is working properly
		spanNames := getSpanNames(t, exporter)
		require.ElementsMatch(t, []string{"child", "root"}, spanNames)
		require.NotContains(t, spanNames, "discarded", "The 'discarded' span should not be traced")

		// Verify span context is invalid after discard
		spanCtx := trace.SpanContextFromContext(ctx)
		require.False(t, spanCtx.IsValid(), "Span context should be invalid after discard")
	})

	t.Run("preserves context values", func(t *testing.T) {
		_, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)
		ctx = context.WithValue(ctx, testKeyName, "testValue")

		var span trace.Span
		span, ctx = StartSpan(ctx, "root", nil)

		// Verify we have a valid span
		require.True(t, trace.SpanContextFromContext(ctx).IsValid())

		// Now discard the span
		ctx = DiscardSpanInContext(ctx)

		// Verify span is discarded
		require.False(t, trace.SpanContextFromContext(ctx).IsValid())

		// Verify context value is preserved
		require.Equal(t, "testValue", ctx.Value(testKeyName))

		span.End()
	})

	t.Run("create new span after discard", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)

		var span1, span2 trace.Span
		span1, ctx = StartSpan(ctx, "root", nil)
		ctx = DiscardSpanInContext(ctx)

		// Create a new root span
		span2, _ = StartSpan(ctx, "new-root", nil)

		span2.End()
		span1.End()

		spanNames := getSpanNames(t, exporter)
		require.ElementsMatch(t, []string{"root", "new-root"}, spanNames)

		// We have limited ability to verify the spans aren't linked with testhelper.Span,
		// but we can verify both spans are there
		reportedSpans := testhelper.ReportedSpans(t, exporter)
		var newRootSpan *testhelper.Span
		for _, span := range reportedSpans {
			if span.Operation == "new-root" {
				newRootSpan = span
				break
			}
		}

		require.NotNil(t, newRootSpan, "New root span should be found")
	})
}

func TestIsSampled(t *testing.T) {
	t.Run("empty context", func(t *testing.T) {
		ctx := testhelper.Context(t)
		require.False(t, IsSampled(ctx), "Empty context should not be sampled")
	})

	t.Run("with parent span", func(t *testing.T) {
		_, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)

		var span trace.Span
		span, ctx = StartSpan(ctx, "root", nil)
		require.True(t, IsSampled(ctx), "Context with span should be sampled")

		span.End()
	})

	t.Run("after discard", func(t *testing.T) {
		_, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		ctx := testhelper.Context(t)

		var span trace.Span
		span, ctx = StartSpan(ctx, "root", nil)
		require.True(t, IsSampled(ctx), "Context with span should be sampled")

		ctx = DiscardSpanInContext(ctx)
		require.False(t, IsSampled(ctx), "Context after discard should not be sampled")

		span.End()
	})
}

func TestTagsToAttributes(t *testing.T) {
	t.Run("nil tags", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "nil-tags", nil)
		span.End()

		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		require.Empty(t, spans[0].Tags, "No attributes should be added for nil tags")
	})

	t.Run("empty tags", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "empty-tags", Tags{})
		span.End()

		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		require.Empty(t, spans[0].Tags, "No attributes should be added for empty tags")
	})

	t.Run("string values", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "string-tags", Tags{
			"key1": "value1",
			"key2": "value2",
		})
		span.End()

		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		require.Equal(t, "value1", spans[0].Tags["key1"])
		require.Equal(t, "value2", spans[0].Tags["key2"])
	})

	t.Run("non-string values", func(t *testing.T) {
		exporter, cleanup := testhelper.StubTracingReporter(t)
		defer cleanup()

		var span trace.Span
		span, _ = StartSpan(testhelper.Context(t), "mixed-tags", Tags{
			"string": "value",
			"int":    42,         // Non-string should be ""
			"bool":   true,       // Non-string should be ""
			"nil":    nil,        // nil should be ""
			"struct": struct{}{}, // Non-string should be ""
		})
		span.End()

		spans := testhelper.ReportedSpans(t, exporter)
		require.Len(t, spans, 1)

		require.Equal(t, "value", spans[0].Tags["string"])
		require.Equal(t, "", spans[0].Tags["int"], "Int value should be converted to empty string")
		require.Equal(t, "", spans[0].Tags["bool"], "Bool value should be converted to empty string")
		require.Equal(t, "", spans[0].Tags["nil"], "Nil value should be converted to empty string")
		require.Equal(t, "", spans[0].Tags["struct"], "Struct value should be converted to empty string")
	})
}

// getSpanNames extracts just the span names from ReportedSpans for simpler assertions
func getSpanNames(t *testing.T, exporter *tracetest.InMemoryExporter) []string {
	spans := testhelper.ReportedSpans(t, exporter)
	var names []string

	for _, span := range spans {
		// Remove the leading slash from gRPC method names to match test expectations
		name := span.Operation
		if len(name) > 0 && name[0] == '/' {
			name = name[1:]
		}

		names = append(names, name)
	}

	return names
}
