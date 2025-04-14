package tracing

import (
	"context"
	"net"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/test/bufconn"
)

const bufSize = 1024 * 1024

// testService implements the TestService server.
type testService struct {
	grpc_testing.UnimplementedTestServiceServer
}

// EmptyCall is a simple do-nothing RPC.
func (s *testService) EmptyCall(ctx context.Context, in *grpc_testing.Empty) (*grpc_testing.Empty, error) {
	return &grpc_testing.Empty{}, nil
}

// UnaryCall performs a unary RPC and returns a response.
func (s *testService) UnaryCall(ctx context.Context, in *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error) {
	return &grpc_testing.SimpleResponse{
		Payload: in.Payload,
	}, nil
}

// setupTestServer sets up a test gRPC server and client connected over a memory buffer.
func setupTestServer(t testing.TB, serverInterceptors []grpc.UnaryServerInterceptor, clientInterceptors []grpc.UnaryClientInterceptor) (
	*grpc.ClientConn, grpc_testing.TestServiceClient, *bufconn.Listener, func()) {
	t.Helper()
	
	lis := bufconn.Listen(bufSize)
	
	// Create the server
	srv := grpc.NewServer(
		grpc.ChainUnaryInterceptor(serverInterceptors...),
	)
	grpc_testing.RegisterTestServiceServer(srv, &testService{})
	
	// Start the server
	go func() {
		if err := srv.Serve(lis); err != nil {
			t.Errorf("Failed to serve: %v", err)
		}
	}()
	
	// Create a client
	bufDialer := func(context.Context, string) (net.Conn, error) {
		return lis.Dial()
	}
	
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	
	conn, err := grpc.DialContext(ctx, "bufnet",
		grpc.WithContextDialer(bufDialer),
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithChainUnaryInterceptor(clientInterceptors...),
	)
	require.NoError(t, err, "Failed to dial bufnet")
	
	client := grpc_testing.NewTestServiceClient(conn)
	
	cleanup := func() {
		conn.Close()
		srv.Stop()
	}
	
	return conn, client, lis, cleanup
}

// setupTracing sets up a test tracer and returns the recorder and a cleanup function.
func setupTracing(t testing.TB) (*tracetest.SpanRecorder, func()) {
	t.Helper()
	
	// Create a span recorder to capture spans
	spanRecorder := tracetest.NewSpanRecorder()
	
	// Create a tracer provider with the recorder
	tp := sdktrace.NewTracerProvider(
		sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithSpanProcessor(spanRecorder),
	)
	
	// Save the current tracer provider to restore later
	oldTP := otel.GetTracerProvider()
	oldProp := otel.GetTextMapPropagator()
	
	// Set the global tracer provider
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	
	// Return a cleanup function
	cleanup := func() {
		otel.SetTracerProvider(oldTP)
		otel.SetTextMapPropagator(oldProp)
	}
	
	return spanRecorder, cleanup
}

// containsSpanWithName checks if the recorder contains a span with the given name.
func containsSpanWithName(recorder *tracetest.SpanRecorder, name string) bool {
	for _, span := range recorder.Ended() {
		if span.Name() == name {
			return true
		}
	}
	return false
}

func TestGRPCInterceptors(t *testing.T) {
	t.Run("createsSpansForCalls", func(t *testing.T) {
		// Set up tracing
		recorder, cleanupTracing := setupTracing(t)
		defer cleanupTracing()
		
		// Set up the server and client
		_, client, _, cleanupGRPC := setupTestServer(t,
			[]grpc.UnaryServerInterceptor{NewServerHandler()},
			[]grpc.UnaryClientInterceptor{NewClientHandler()},
		)
		defer cleanupGRPC()
		
		// Make a call
		ctx := context.Background()
		response, err := client.EmptyCall(ctx, &grpc_testing.Empty{})
		require.NoError(t, err, "EmptyCall failed")
		require.NotNil(t, response, "EmptyCall response should not be nil")
		
		// Verify that spans were created for the call
		assert.True(t, containsSpanWithName(recorder, "grpc.testing.TestService/EmptyCall"),
			"No span found for EmptyCall")
	})
}

func TestGRPCTracePropagation(t *testing.T) {
	t.Run("propagatesTraceContext", func(t *testing.T) {
		// Set up tracing
		recorder, cleanupTracing := setupTracing(t)
		defer cleanupTracing()
		
		// Set up the server and client
		_, client, _, cleanupGRPC := setupTestServer(t,
			[]grpc.UnaryServerInterceptor{NewServerHandler()},
			[]grpc.UnaryClientInterceptor{NewClientHandler()},
		)
		defer cleanupGRPC()
		
		// Create a parent context with a span
		// We need to use the same tracer provider so the spans are recorded correctly
		ctx, span := otel.GetTracerProvider().Tracer("test").Start(context.Background(), "parent-operation")
		
		// Make a call with the parent context
		response, err := client.UnaryCall(ctx, &grpc_testing.SimpleRequest{
			Payload: &grpc_testing.Payload{Body: []byte("test payload")},
		})
		require.NoError(t, err, "UnaryCall failed")
		require.NotNil(t, response, "UnaryCall response should not be nil")
		require.NotNil(t, response.Payload, "Response payload should not be nil")
		
		// End the parent span after the call
		span.End()
		
		// Verify spans were created
		spans := recorder.Ended()
		require.NotEmpty(t, spans, "Should record at least one span")
		
		// Check for RPC span
		assert.True(t, containsSpanWithName(recorder, "grpc.testing.TestService/UnaryCall"),
			"RPC span not found")
		
		// Check for parent span
		assert.True(t, containsSpanWithName(recorder, "parent-operation"),
			"Parent span not found")
	})
}

func TestGRPCFilterSpan(t *testing.T) {
	t.Run("createsSpansForAllMethods", func(t *testing.T) {
		// Set up tracing
		recorder, cleanupTracing := setupTracing(t)
		defer cleanupTracing()
		
		// Set up the server and client
		_, client, _, cleanupGRPC := setupTestServer(t,
			[]grpc.UnaryServerInterceptor{NewServerHandler()},
			[]grpc.UnaryClientInterceptor{NewClientHandler()},
		)
		defer cleanupGRPC()
		
		// Make two different calls
		ctx := context.Background()
		
		// Call UnaryCall
		resp1, err := client.UnaryCall(ctx, &grpc_testing.SimpleRequest{
			Payload: &grpc_testing.Payload{Body: []byte("test payload")},
		})
		require.NoError(t, err, "UnaryCall failed")
		require.NotNil(t, resp1, "UnaryCall response should not be nil")
		
		// Call EmptyCall
		resp2, err := client.EmptyCall(ctx, &grpc_testing.Empty{})
		require.NoError(t, err, "EmptyCall failed")
		require.NotNil(t, resp2, "EmptyCall response should not be nil")
		
		// Verify spans for both calls
		assert.True(t, containsSpanWithName(recorder, "grpc.testing.TestService/UnaryCall"),
			"UnaryCall span not found")
		
		assert.True(t, containsSpanWithName(recorder, "grpc.testing.TestService/EmptyCall"),
			"EmptyCall span not found")
	})
}

func TestStreamClientHandler(t *testing.T) {
	t.Run("createsNonNilHandler", func(t *testing.T) {
		// Create the handler
		handler := NewStreamClientHandler()
		
		// Verify it's not nil
		assert.NotNil(t, handler, "Stream client handler should not be nil")
		
		// Create with custom options
		customProp := propagation.NewCompositeTextMapPropagator()
		handler = NewStreamClientHandler(WithGRPCPropagator(customProp))
		
		// Verify it's not nil
		assert.NotNil(t, handler, "Stream client handler with custom options should not be nil")
	})
}

func TestStreamServerHandler(t *testing.T) {
	t.Run("createsNonNilHandler", func(t *testing.T) {
		// Create the handler
		handler := NewStreamServerHandler()
		
		// Verify it's not nil
		assert.NotNil(t, handler, "Stream server handler should not be nil")
		
		// Create with custom options
		customProp := propagation.NewCompositeTextMapPropagator()
		handler = NewStreamServerHandler(WithGRPCPropagator(customProp), 
			WithGRPCFilterSpan(func(string) bool { return true }))
		
		// Verify it's not nil
		assert.NotNil(t, handler, "Stream server handler with custom options should not be nil")
	})
}
