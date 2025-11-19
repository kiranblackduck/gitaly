package proxy_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/grpc/proxy"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/status"
)

func TestNewStreamBuffer(t *testing.T) {
	tests := []struct {
		name string
		// This is the payloads of each request sent to the server
		sentPayloads []string

		// This function returns orderly collected payload from the StreamBuffer
		// from either calls to Head() or RecvMsg()
		collectedPayloads func(stream grpc_testing.TestService_FullDuplexCallServer) ([]string, error)

		// This is the expected reads by the StreamBuffer. It is the ordered
		// reads of either Head() or RecvMsg()
		expectedPayloads []string

		// The expected error if any
		expectedError error

		// if true, cancel request in flight
		cancelRequest bool
	}{
		{
			name: "should return expected collected payloads",
			sentPayloads: []string{
				"1", "2", "3",
			},
			collectedPayloads: func(stream grpc_testing.TestService_FullDuplexCallServer) ([]string, error) {
				var payloads []string
				streamBuffer := proxy.NewStreamBuffer(stream)
				req := grpc_testing.StreamingOutputCallRequest{}

				// Fetch head
				err := streamBuffer.Head(&req)
				if err != nil {
					return nil, err
				}
				payloads = append(payloads, string(req.Payload.Body))

				// Fetch message
				err = streamBuffer.RecvMsg(&req)
				if err != nil {
					return nil, err
				}
				payloads = append(payloads, string(req.Payload.Body))

				// Fetch message
				err = streamBuffer.RecvMsg(&req)
				if err != nil {
					return nil, err
				}
				payloads = append(payloads, string(req.Payload.Body))

				// Fetch head
				err = streamBuffer.Head(&req)
				if err != nil {
					return nil, err
				}
				payloads = append(payloads, string(req.Payload.Body))

				// Fetch message
				err = streamBuffer.RecvMsg(&req)
				if err != nil {
					return nil, err
				}
				payloads = append(payloads, string(req.Payload.Body))
				return payloads, nil
			},
			expectedPayloads: []string{
				"1", "1", "2", "3", "3",
			},
			expectedError: nil,
		},
		{
			name: "when context is cancelled, it should return the error",
			collectedPayloads: func(stream grpc_testing.TestService_FullDuplexCallServer) ([]string, error) {
				var payloads []string
				streamBuffer := proxy.NewStreamBuffer(stream)
				req := grpc_testing.StreamingOutputCallRequest{}

				// Fetch head
				err := streamBuffer.Head(&req)
				if err != nil {
					return nil, err
				}
				payloads = append(payloads, string(req.Payload.Body))

				// Fetch message
				err = streamBuffer.RecvMsg(&req)
				if err != nil {
					return nil, err
				}
				return payloads, nil
			},
			expectedError: status.Error(codes.Canceled, "context canceled"),
			cancelRequest: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := testhelper.Context(t)
			ctx, cancel := context.WithCancel(ctx)
			clientConn, backend := newBackendPinger(t, ctx)

			var collectedPayloads []string
			backend.fullDuplexCall = func(stream grpc_testing.TestService_FullDuplexCallServer) error {
				var err error
				collectedPayloads, err = tt.collectedPayloads(stream)
				if err != nil {
					return err
				}
				return stream.Send(&grpc_testing.StreamingOutputCallResponse{
					Payload: &grpc_testing.Payload{
						Body: []byte("bye"),
					},
				})
			}

			clientStream, err := clientConn.NewStream(ctx, &grpc.StreamDesc{
				ServerStreams: true,
				ClientStreams: true,
			}, "grpc.testing.TestService/FullDuplexCall")
			if err != nil {
				t.Fatal(err)
			}

			defer func() { _ = clientStream.CloseSend() }()

			// Handle the scenarios where the request
			// should be canceled
			if tt.cancelRequest {
				cancel()
			} else {
				defer cancel()
			}

			for _, p := range tt.sentPayloads {
				err := clientStream.SendMsg(&grpc_testing.StreamingOutputCallRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte(p),
					},
				})
				require.NoError(t, err)
			}

			ws := grpc_testing.StreamingOutputCallResponse{}
			err = clientStream.RecvMsg(&ws)
			require.Equal(t, tt.expectedError, err)
			require.Equal(t, tt.expectedPayloads, collectedPayloads)
		})
	}
}
