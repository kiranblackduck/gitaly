package proxy

import (
	"context"
	"io"
	"strings"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/anypb"
)

const (
	CommUnary  = "unary"
	CommStream = "stream"
)

// readWriteStream is a helper interface that wraps
// a subset of the grpc.ServerStream interface to
// facilitate some operations below.
type readWriteStream interface {
	SendMsg(m any) error
	RecvMsg(m any) error
}

type CommPattern string

// GrpcProxier is an object that allows proxying gRPC requests.
// It can proxy unary and stream requests.
// This proxier is simple and limited in scope. It can only
// be used for one request at a time. For each instance of
// GrpcProxier, the full method must be specified.
type GrpcProxier struct {
	// conn is the gRPC connection to use to connect to the remote server
	conn *grpc.ClientConn

	// fullMethod is the full method to call on the remote server
	fullMethod string

	// opts defines the type of communication to open with the remote server
	// ie: unary, full duplex, etc.
	opts *grpc.StreamDesc
}

// NewGrpcProxier creates a new GrpcProxier.
func NewGrpcProxier(conn *grpc.ClientConn, fullMethod string, comm CommPattern) *GrpcProxier {
	// The stream name must be the short method name
	// Example:
	// Full method name = `package.ServiceName/MethodName`
	// Short method name = `MethodName`
	fullMethodParts := strings.Split(fullMethod, "/")
	shortMethodName := fullMethodParts[len(fullMethodParts)-1]

	opts := &grpc.StreamDesc{
		StreamName: shortMethodName,
	}

	if comm == CommStream {
		opts.ServerStreams = true
		opts.ClientStreams = true
	}

	return &GrpcProxier{
		conn:       conn,
		fullMethod: fullMethod,
		opts:       opts,
	}
}

func (proxier *GrpcProxier) ProxyStream(incomingStream grpc.ServerStream) error {
	// Get metadata from client
	md, ok := metadata.FromIncomingContext(incomingStream.Context())
	if !ok {
		md = metadata.New(nil)
	}

	// Propagate headers to remote server and create outgoing stream
	outCtx := metadata.NewOutgoingContext(context.Background(), md.Copy())
	outgoingStream, err := proxier.conn.NewStream(outCtx, proxier.opts, proxier.fullMethod)
	if err != nil {
		return err
	}

	// Buffer length of 2 because we have 2 goroutines running:
	// 1. Handle communication client <-> remote
	// 2. Handle communication remote <-> client
	// As such, there can, at most, be only 2 errors reported.
	errCh := make(chan error, 2)
	doneCh := make(chan struct{}, 1)

	wg := sync.WaitGroup{}

	// Handle client -> remote communication
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() { _ = outgoingStream.CloseSend() }()

		for {
			select {
			case <-doneCh:
			case <-incomingStream.Context().Done():
				return
			default:
			}

			msg := new(anypb.Any)
			if recvErr := incomingStream.RecvMsg(msg); recvErr != nil {
				// If err is EOF, it means the client closed
				// the send stream, so there is nothing else to
				// send to the remote, so we in turn close the
				// outgoing stream by calling CloseSend()
				// EOF is a non-error, so we don't send an error
				// through the error channel in that case.
				if recvErr != io.EOF {
					errCh <- recvErr
				}
				break
			}

			// Send the message to the remote
			if sendErr := outgoingStream.SendMsg(msg); sendErr != nil {
				// Any errors when sending a message should be reported
				// because here we assume the send stream is still opened.
				errCh <- sendErr
				break
			}
		}
	}()

	// Handle remote -> client communication
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer func() {
			incomingStream.SetTrailer(outgoingStream.Trailer().Copy())
		}()

		// this is used to control when to
		// propagate headers
		firstRecvMsg := true

		for {
			select {
			case <-doneCh:
			case <-outgoingStream.Context().Done():
				return
			default:
			}

			msg := new(anypb.Any)
			if recvErr := outgoingStream.RecvMsg(msg); recvErr != nil {
				// If error is EOF, it means the remote server closed
				// the `send` part of the stream, which means we should
				// not expect any more new messages from the remote. So
				// we stop sending messages back to the client.
				// Else we report the error.
				if recvErr != io.EOF {
					errCh <- recvErr
				}
				break
			}

			// Headers must always be set before sending the first message
			if firstRecvMsg {
				if hd, hdErr := outgoingStream.Header(); hdErr == nil {
					_ = incomingStream.SetHeader(hd)
				}
				firstRecvMsg = false
			}

			if sendErr := incomingStream.SendMsg(msg); sendErr != nil {
				errCh <- sendErr
				break
			}
		}
	}()

	go func() {
		defer close(errCh)
		wg.Wait()
	}()

	// Return the first error encountered
	firstErr := <-errCh

	// Once an error has been returned, signal to all goroutines
	// that they must abort by closing the channel.
	close(doneCh)

	return firstErr
}

func (proxier *GrpcProxier) ProxyUnary(incomingCtx context.Context, incomingRequest proto.Message) (any, error) {
	// Get metadata from client
	md, ok := metadata.FromIncomingContext(incomingCtx)
	if !ok {
		md = metadata.New(nil)
	}

	// Propagate headers to remote server and create outgoing stream
	outCtx := metadata.NewOutgoingContext(context.Background(), md.Copy())
	outgoingStream, err := proxier.conn.NewStream(outCtx, proxier.opts, proxier.fullMethod)
	if err != nil {
		return nil, err
	}

	// Send the request to the remote server
	if err := outgoingStream.SendMsg(incomingRequest); err != nil && err != io.EOF {
		return nil, err
	}

	// Close the stream to signal to the server that the request has been sent
	if err := outgoingStream.CloseSend(); err != nil {
		return nil, err
	}

	// Receive the response.
	// Here we use `mi.NewRequest()` because it creates a new proto.Message
	// object that we can use to marshal the response in.
	var response = anypb.Any{}
	if err := outgoingStream.RecvMsg(&response); err != nil {
		return nil, err
	}

	// Send the headers back to the client
	if headers, err := outgoingStream.Header(); err == nil && headers != nil {
		if err := grpc.SendHeader(incomingCtx, headers); err != nil {
			return nil, err
		}
	}

	// Send the trailers back to the client
	if trailers := outgoingStream.Trailer(); trailers != nil {
		if err := grpc.SetTrailer(incomingCtx, trailers); err != nil {
			return nil, err
		}
	}
	return &response, nil
}
