package proxy_test

import (
	"context"
	"io"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/grpc/proxy"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/interop/grpc_testing"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
)

func TestPipeUnary(t *testing.T) {
	const fullMethod = "grpc.testing.TestService/UnaryCall"
	const shortMethod = "UnaryCall"

	tests := []struct {
		name             string
		handler          func(ctx context.Context, request *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error)
		sender           func(ctx context.Context, client grpc_testing.TestServiceClient) (*grpc_testing.SimpleResponse, error)
		expectedResponse *grpc_testing.SimpleResponse
		expectedError    error
		doCancel         bool
	}{
		{
			name: "a normal request should succeed",
			handler: func(ctx context.Context, request *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error) {
				return &grpc_testing.SimpleResponse{
					Payload: &grpc_testing.Payload{
						Body: []byte("hello-world"),
					},
				}, nil
			},
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (*grpc_testing.SimpleResponse, error) {
				return client.UnaryCall(ctx, &grpc_testing.SimpleRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte("some-request"),
					},
				})
			},
			expectedResponse: &grpc_testing.SimpleResponse{
				Payload: &grpc_testing.Payload{
					Body: []byte("hello-world"),
				},
			},
		},
		{
			name: "headers and trailers must be propagated",
			handler: func(ctx context.Context, request *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error) {
				err := grpc.SetTrailer(ctx, metadata.Pairs("some", "trailer"))
				require.NoError(t, err)

				err = grpc.SetHeader(ctx, metadata.Pairs("some", "header"))
				require.NoError(t, err)

				return &grpc_testing.SimpleResponse{
					Payload: &grpc_testing.Payload{
						Body: []byte("hello-world"),
					},
				}, nil
			},
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (*grpc_testing.SimpleResponse, error) {
				var headers metadata.MD
				var trailers metadata.MD

				response, err := client.UnaryCall(ctx, &grpc_testing.SimpleRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte("some-request"),
					},
				}, grpc.Trailer(&trailers), grpc.Header(&headers))

				require.Equal(t, "trailer", trailers.Get("some")[0])
				require.Equal(t, "header", headers.Get("some")[0])

				return response, err
			},
			expectedResponse: &grpc_testing.SimpleResponse{
				Payload: &grpc_testing.Payload{
					Body: []byte("hello-world"),
				},
			},
		},
		{
			name: "when an error is returned by the remote, the proxy should return that error back to the client",
			handler: func(ctx context.Context, request *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error) {
				return nil, status.Error(codes.NotFound, "repo not found")
			},
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (*grpc_testing.SimpleResponse, error) {
				return client.UnaryCall(ctx, &grpc_testing.SimpleRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte("some-request"),
					},
				})
			},
			expectedResponse: nil,
			expectedError:    status.Error(codes.NotFound, "repo not found"),
		},
		{
			name: "when the context is cancelled, the error should be reported back to the client",
			handler: func(ctx context.Context, request *grpc_testing.SimpleRequest) (*grpc_testing.SimpleResponse, error) {
				return nil, status.Error(codes.NotFound, "repo not found")
			},
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (*grpc_testing.SimpleResponse, error) {
				return client.UnaryCall(ctx, &grpc_testing.SimpleRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte("some-request"),
					},
				})
			},
			expectedResponse: nil,
			expectedError:    status.Error(codes.Canceled, "context canceled"),
			doCancel:         true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			backEndCtx := context.Background()

			// Create remote backend
			remoteBackendConn, remoteBackend := newBackendPinger(t, backEndCtx)
			remoteBackend.unaryCall = tc.handler

			// Create client backend
			clientCtx, clientCancel := context.WithCancel(context.Background())
			defer clientCancel()

			unaryProxy := func(ctx context.Context, req any, info *grpc.UnaryServerInfo, handler grpc.UnaryHandler) (resp any, err error) {
				return proxy.
					NewGrpcProxier(remoteBackendConn, fullMethod, proxy.CommUnary).
					ProxyUnary(ctx, req.(*grpc_testing.SimpleRequest))
			}

			clientBackendConn, _ := newBackendPinger(t, clientCtx, grpc.ChainUnaryInterceptor(unaryProxy))
			client := grpc_testing.NewTestServiceClient(clientBackendConn)

			// If the test cases requires we cancel the request, we cancel
			// right before making the gRPC call, but after the connection
			// has been opened.
			if tc.doCancel {
				clientCancel()
			}

			response, err := tc.sender(clientCtx, client)
			require.Equal(t, tc.expectedError, err)

			if tc.expectedResponse == nil {
				require.Nil(t, response)
			} else {
				require.Equal(t, tc.expectedResponse.Payload.Body, response.Payload.Body)
			}
		})
	}
}

func TestPipeStream(t *testing.T) {
	const fullMethod = "grpc.testing.TestService/FullDuplexCall"
	const shortMethod = "FullDuplexCall"

	tests := []struct {
		name             string
		handler          func(grpc_testing.TestService_FullDuplexCallServer) error
		sender           func(ctx context.Context, client grpc_testing.TestServiceClient) ([]string, error)
		expectedPayloads []string
		expectedError    error
		doCancel         bool
	}{
		{
			name: "a simple request a and response should succeed",
			handler: func(stream grpc_testing.TestService_FullDuplexCallServer) error {
				msg, err := stream.Recv()
				require.NoError(t, err)

				return stream.Send(&grpc_testing.StreamingOutputCallResponse{
					Payload: msg.Payload,
				})
			},
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (responses []string, err error) {
				stream, err := client.FullDuplexCall(ctx)
				require.NoError(t, err)

				err = stream.Send(&grpc_testing.StreamingOutputCallRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte("hello"),
					},
				})
				require.NoError(t, err)

				response, err := stream.Recv()
				require.NoError(t, err)

				return []string{string(response.Payload.Body)}, nil
			},
			expectedPayloads: []string{"hello"},
			expectedError:    nil,
			doCancel:         false,
		},
		{
			name: "when the remote returns an error, it should be propagated to the client",
			handler: func(stream grpc_testing.TestService_FullDuplexCallServer) error {
				msg, err := stream.Recv()
				require.NoError(t, err)

				return stream.Send(&grpc_testing.StreamingOutputCallResponse{
					Payload: msg.Payload,
				})
			},
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (responses []string, err error) {
				stream, err := client.FullDuplexCall(ctx)
				if err != nil {
					return []string{}, err
				}

				err = stream.Send(&grpc_testing.StreamingOutputCallRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte("hello"),
					},
				})
				require.NoError(t, err)

				_, err = stream.Recv()
				return []string{}, err
			},
			expectedPayloads: []string{},
			expectedError:    status.Error(codes.Canceled, "context canceled"),
			doCancel:         true,
		},
		{
			name: "when the remote returns an error, it should be propagated to the client",
			handler: func(stream grpc_testing.TestService_FullDuplexCallServer) error {
				return status.Error(codes.NotFound, "repo not found")
			},
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (responses []string, err error) {
				stream, err := client.FullDuplexCall(ctx)
				require.NoError(t, err)

				err = stream.Send(&grpc_testing.StreamingOutputCallRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte("hello"),
					},
				})
				require.NoError(t, err)

				_, err = stream.Recv()
				return []string{}, err
			},
			expectedPayloads: []string{},
			expectedError:    status.Error(codes.NotFound, "repo not found"),
			doCancel:         false,
		},
		{
			name: "concurrent requests and response should succeed",
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (responses []string, err error) {
				payloads := []string{"hello", "hi", "bonjour"}
				stream, err := client.FullDuplexCall(ctx)
				require.NoError(t, err)

				errCh := make(chan error, 2)

				wg := sync.WaitGroup{}

				// Send requests
				wg.Add(1)
				go func() {
					defer wg.Done()
					defer func() {
						_ = stream.CloseSend()
					}()

					for _, p := range payloads {
						select {
						case <-stream.Context().Done():
							errCh <- stream.Context().Err()
							return
						default:
						}

						err := stream.Send(&grpc_testing.StreamingOutputCallRequest{
							Payload: &grpc_testing.Payload{
								Body: []byte(p),
							},
						})
						if err != nil {
							if err != io.EOF {
								errCh <- err
							}
							break
						}
					}
				}()

				// Collect responses
				wg.Add(1)
				go func() {
					defer wg.Done()
					for {
						select {
						case <-stream.Context().Done():
							errCh <- stream.Context().Err()
							return
						default:
						}

						res := grpc_testing.StreamingOutputCallResponse{}
						err := stream.RecvMsg(&res)
						if err != nil {
							if err != io.EOF {
								errCh <- err
							}
							break
						}
						responses = append(responses, string(res.Payload.Body))
					}
				}()

				go func() {
					defer close(errCh)
					wg.Wait()
				}()

				err = <-errCh
				return responses, err
			},
			handler: func(stream grpc_testing.TestService_FullDuplexCallServer) error {
				for {
					select {
					case <-stream.Context().Done():
						return stream.Context().Err()
					default:
					}

					// First receive a message
					req, err := stream.Recv()
					if err != nil {
						if err == io.EOF {
							break
						}
						return err
					}

					// send back the same payload that was received
					err = stream.Send(&grpc_testing.StreamingOutputCallResponse{
						Payload: req.Payload,
					})
					if err != nil {
						if err == io.EOF {
							break
						}
						return err
					}
				}
				return nil
			},
			expectedPayloads: []string{"hello", "hi", "bonjour"},
		},
		{
			name: "headers and trailers should be propagated",
			handler: func(stream grpc_testing.TestService_FullDuplexCallServer) error {
				// Assert that the headers set in the `sender` func were propagated
				// up to here.
				md, ok := metadata.FromIncomingContext(stream.Context())
				require.True(t, ok)
				require.Equal(t, "data", md["meta"][0])

				msg, err := stream.Recv()
				require.NoError(t, err)

				// Set headers to be sent back to the client
				md.Set("hello", "goodbye")
				err = stream.SetHeader(md)
				require.NoError(t, err)

				err = stream.Send(&grpc_testing.StreamingOutputCallResponse{
					Payload: msg.Payload,
				})
				require.NoError(t, err)

				stream.SetTrailer(metadata.New(map[string]string{"last": "trailer"}))
				return err
			},
			sender: func(ctx context.Context, client grpc_testing.TestServiceClient) (responses []string, err error) {
				stream, err := client.FullDuplexCall(ctx)
				require.NoError(t, err)

				err = stream.Send(&grpc_testing.StreamingOutputCallRequest{
					Payload: &grpc_testing.Payload{
						Body: []byte("goodbye"),
					},
				})
				require.NoError(t, err)

				err = stream.CloseSend()
				require.NoError(t, err)

				response, err := stream.Recv()
				require.NoError(t, err)

				// A stream must always be read until EOF
				_, err = stream.Recv()
				require.ErrorIs(t, err, io.EOF)

				// Assert that headers and trailers sent back from the remote
				// are propagated back up to the original client
				hd, err := stream.Header()
				require.NoError(t, err)
				require.Equal(t, "goodbye", hd.Get("hello")[0])

				// Assert that trailers are propagated
				trailers := stream.Trailer()
				require.Equal(t, "trailer", trailers.Get("last")[0])

				return []string{string(response.Payload.Body)}, nil
			},
			expectedPayloads: []string{"goodbye"},
			expectedError:    nil,
			doCancel:         false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Create remote backend
			backEndCtx := context.Background()
			remoteBackendConn, remoteBackend := newBackendPinger(t, backEndCtx)
			remoteBackend.fullDuplexCall = tc.handler

			// Create client backend
			clientCtx, clientCancel := context.WithCancel(context.Background())
			defer clientCancel()

			streamProxy := func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, handler grpc.StreamHandler) error {
				return proxy.
					NewGrpcProxier(remoteBackendConn, fullMethod, proxy.CommStream).
					ProxyStream(ss)
			}
			clientBackendConn, _ := newBackendPinger(t, clientCtx, grpc.ChainStreamInterceptor(streamProxy))
			client := grpc_testing.NewTestServiceClient(clientBackendConn)

			// If the test cases requires we cancel the request, we cancel
			// right before making the gRPC call, but after the connection
			// has been opened.
			if tc.doCancel {
				clientCancel()
			}

			// Set a custom metadata on the outgoing stream so
			// we can validate later on that headers are propagated
			clientCtx = metadata.NewOutgoingContext(clientCtx, metadata.New(map[string]string{"meta": "data"}))
			response, err := tc.sender(clientCtx, client)
			require.Equal(t, tc.expectedPayloads, response)
			require.Equal(t, tc.expectedError, err)
		})
	}
}
