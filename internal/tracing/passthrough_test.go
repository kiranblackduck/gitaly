package tracing

import (
	"context"
	"fmt"
	"io"
	"net"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/grpc/client"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"go.opentelemetry.io/contrib/instrumentation/google.golang.org/grpc/otelgrpc"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/interop/grpc_testing"
)

func TestExtractSpanContextFromEnv(t *testing.T) {
	_, cleanup := testhelper.StubTracingReporter(t)
	defer cleanup()

	// Configure the propagator
	otel.SetTextMapPropagator(propagation.TraceContext{})

	// Start a span for testing
	ctx := testhelper.Context(t)
	tracer := otel.Tracer("")
	ctx, span := tracer.Start(ctx, "test")
	// Set baggage items manually if needed in the future

	createSpanContext := func() []string {
		env := envMap{}
		otel.GetTextMapPropagator().Inject(ctx, propagation.MapCarrier(env))
		return env.toSlice()
	}

	tests := []struct {
		desc        string
		envs        []string
		expectError bool
	}{
		{
			desc:        "empty environment map",
			envs:        []string{},
			expectError: true,
		},
		{
			desc:        "irrelevant environment map",
			envs:        []string{"SOME_THING=A", "SOMETHING_ELSE=B"},
			expectError: true,
		},
		{
			desc:        "environment variable includes span context",
			envs:        createSpanContext(),
			expectError: false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			spanContext, err := ExtractSpanContextFromEnv(tc.envs)
			if tc.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.True(t, spanContext.IsValid())

				// Create a new span that's a child of the extracted context
				childCtx := trace.ContextWithRemoteSpanContext(testhelper.Context(t), spanContext)
				_, childSpan := tracer.Start(childCtx, "child")
				childSpan.End()
			}
		})
	}

	span.End()
}

func TestUnaryPassthroughInterceptor(t *testing.T) {
	exporter, cleanup := testhelper.StubTracingReporter(t)
	defer cleanup()

	tests := []struct {
		desc          string
		setup         func(*testing.T) (trace.SpanContext, func())
		expectedSpans []string
	}{
		{
			desc: "empty span context",
			setup: func(t *testing.T) (trace.SpanContext, func()) {
				return trace.SpanContext{}, func() {}
			},
			expectedSpans: []string{
				"grpc.testing.TestService/UnaryCall",
			},
		},
		{
			desc: "span context with a simple span",
			setup: func(t *testing.T) (trace.SpanContext, func()) {
				ctx, span := otel.Tracer("").Start(testhelper.Context(t), "root")
				return trace.SpanContextFromContext(ctx), func() { span.End() }
			},
			expectedSpans: []string{
				"root",
				"grpc.testing.TestService/UnaryCall",
			},
		},
		{
			desc: "span context with a trace chain",
			setup: func(t *testing.T) (trace.SpanContext, func()) {
				ctx := testhelper.Context(t)
				tracer := otel.Tracer("")

				ctx, root := tracer.Start(ctx, "root")
				ctx, child := tracer.Start(ctx, "child")
				ctx, grandChild := tracer.Start(ctx, "grandChild")

				return trace.SpanContextFromContext(ctx), func() {
					grandChild.End()
					child.End()
					root.End()
				}
			},
			expectedSpans: []string{
				"root",
				"child",
				"grandChild",
				"grpc.testing.TestService/UnaryCall",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			exporter.Reset()

			var traceID trace.TraceID
			service := &testSvc{
				unaryCall: func(ctx context.Context, request *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error) {
					spanContext := trace.SpanContextFromContext(ctx)
					if spanContext.IsValid() {
						traceID = spanContext.TraceID()
					}
					return &grpc_testing.SimpleResponse{}, nil
				},
			}
			spanContext, finishFunc := tc.setup(t)

			client := startFakeGitalyServer(t, service, spanContext)
			_, err := client.UnaryCall(testhelper.Context(t), &grpc_testing.SimpleRequest{})
			require.NoError(t, err)

			finishFunc()

			// Verify the span names match the expected values
			gotSpans := getSpanNames(t, exporter)
			require.ElementsMatch(t, tc.expectedSpans, gotSpans)

			// If we have a valid span context, verify the trace propagation worked
			if spanContext.IsValid() {
				require.Equal(t, spanContext.TraceID(), traceID)
			}
		})
	}
}

func TestStreamPassthroughInterceptor(t *testing.T) {
	exporter, cleanup := testhelper.StubTracingReporter(t)
	defer cleanup()

	tests := []struct {
		desc          string
		setup         func(*testing.T) (trace.SpanContext, func())
		expectedSpans []string
	}{
		{
			desc: "empty span context",
			setup: func(t *testing.T) (trace.SpanContext, func()) {
				return trace.SpanContext{}, func() {}
			},
			expectedSpans: []string{
				"grpc.testing.TestService/FullDuplexCall",
			},
		},
		{
			desc: "span context with a simple span",
			setup: func(t *testing.T) (trace.SpanContext, func()) {
				ctx, span := otel.Tracer("").Start(testhelper.Context(t), "root")
				return trace.SpanContextFromContext(ctx), func() { span.End() }
			},
			expectedSpans: []string{
				"root",
				"grpc.testing.TestService/FullDuplexCall",
			},
		},
		{
			desc: "span context with a trace chain",
			setup: func(t *testing.T) (trace.SpanContext, func()) {
				ctx := testhelper.Context(t)
				tracer := otel.Tracer("")

				ctx, root := tracer.Start(ctx, "root")
				ctx, child := tracer.Start(ctx, "child")
				ctx, grandChild := tracer.Start(ctx, "grandChild")

				return trace.SpanContextFromContext(ctx), func() {
					grandChild.End()
					child.End()
					root.End()
				}
			},
			expectedSpans: []string{
				"root",
				"child",
				"grandChild",
				"grpc.testing.TestService/FullDuplexCall",
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.desc, func(t *testing.T) {
			exporter.Reset()

			var traceID trace.TraceID
			service := &testSvc{
				fullDuplexCall: func(stream grpc_testing.TestService_FullDuplexCallServer) error {
					_, err := stream.Recv()
					require.NoError(t, err)

					spanContext := trace.SpanContextFromContext(stream.Context())
					if spanContext.IsValid() {
						traceID = spanContext.TraceID()
					}

					require.NoError(t, stream.Send(&grpc_testing.StreamingOutputCallResponse{}))
					return nil
				},
			}
			spanContext, finishFunc := tc.setup(t)

			client := startFakeGitalyServer(t, service, spanContext)
			stream, err := client.FullDuplexCall(testhelper.Context(t))
			require.NoError(t, err)

			require.NoError(t, stream.Send(&grpc_testing.StreamingOutputCallRequest{}))

			resp, err := stream.Recv()
			require.NoError(t, err)
			testhelper.ProtoEqual(t, &grpc_testing.StreamingOutputCallResponse{}, resp)

			resp, err = stream.Recv()
			require.Equal(t, io.EOF, err)
			require.Nil(t, resp)

			finishFunc()

			// Verify the span names match the expected values
			gotSpans := getSpanNames(t, exporter)
			require.ElementsMatch(t, tc.expectedSpans, gotSpans)

			// If we have a valid span context, verify the trace propagation worked
			if spanContext.IsValid() {
				require.Equal(t, spanContext.TraceID(), traceID)
			}
		})
	}
}

type testSvc struct {
	grpc_testing.UnimplementedTestServiceServer
	unaryCall      func(context.Context, *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error)
	fullDuplexCall func(stream grpc_testing.TestService_FullDuplexCallServer) error
}

func (ts *testSvc) UnaryCall(ctx context.Context, r *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error) {
	return ts.unaryCall(ctx, r)
}

func (ts *testSvc) FullDuplexCall(stream grpc_testing.TestService_FullDuplexCallServer) error {
	return ts.fullDuplexCall(stream)
}

func startFakeGitalyServer(t *testing.T, svc *testSvc, spanContext trace.SpanContext) grpc_testing.TestServiceClient {
	t.Helper()

	listener, err := net.Listen("tcp", "localhost:0")
	require.NoError(t, err)

	srv := grpc.NewServer(
		grpc.StatsHandler(otelgrpc.NewServerHandler()),
	)
	grpc_testing.RegisterTestServiceServer(srv, svc)

	go testhelper.MustServe(t, srv, listener)
	t.Cleanup(srv.Stop)

	conn, err := client.New(
		testhelper.Context(t),
		fmt.Sprintf("tcp://%s", listener.Addr().String()),
		client.WithGrpcOptions([]grpc.DialOption{
			grpc.WithUnaryInterceptor(UnaryPassthroughInterceptor(spanContext)),
			grpc.WithStreamInterceptor(StreamPassthroughInterceptor(spanContext)),
		}))
	require.NoError(t, err)
	t.Cleanup(func() { testhelper.MustClose(t, conn) })

	return grpc_testing.NewTestServiceClient(conn)
}

// envMap implements propagation.TextMapCarrier. It is used to create
// testing environment maps used in below tests
type envMap map[string]string

func (e envMap) Get(key string) string {
	return e[key]
}

func (e envMap) Set(key, val string) {
	e[key] = val
}

func (e envMap) Keys() []string {
	keys := make([]string, 0, len(e))
	for k := range e {
		keys = append(keys, k)
	}
	return keys
}

func (e envMap) toSlice() []string {
	var envSlice []string
	for key, value := range e {
		envSlice = append(envSlice, fmt.Sprintf("%s=%s", key, value))
	}
	return envSlice
}
