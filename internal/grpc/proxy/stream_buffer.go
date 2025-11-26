package proxy

import (
	"reflect"
	"sync"

	"google.golang.org/grpc"
	"google.golang.org/protobuf/proto"
)

// StreamBuffer allows for buffering the head (first message) of a gRPC stream
// in order to inspect it before being consumed by the intended recipient.
// It implements the `grpc.ServerStream` interface so it can be used as any
// other gRPC stream.
type StreamBuffer struct {
	grpc.ServerStream
	buffer chan any
	mutex  *sync.Mutex
}

// NewStreamBuffer returns a new StreamBuffer
func NewStreamBuffer(stream grpc.ServerStream) *StreamBuffer {
	return &StreamBuffer{
		ServerStream: stream,

		// buffer is a channel of 1 because we always only buffer
		// the head (first message) of the stream.
		buffer: make(chan any, 1),

		// mutex is used because it is possible that Head() and RecvMsg()
		// are called concurrently. If that happen, Head() might be in the
		// state where the buffer has been emptied and has not been refilled
		// back with the message. If RecvMsg() is executed during that time,
		// it will see the buffer as empty and will process the next message in the
		// stream. That will lead to re-ordering of messages, which we don't want.
		mutex: &sync.Mutex{},
	}
}

// Head returns in `m` the head (first message) in the gRPC stream.
// The head is always the first message not consumed by the intended
// recipient.
// Calling Head() multiple time without RecvMsg being called
// will always return the same result.
// For Head() to return the next message in the stream, RecvMsg
// must be called for the message to be fully consumed by the recipient.
func (s *StreamBuffer) Head(m any) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	// If a message is in the buffer, return it and put it back in the
	// buffer for the next call to RecvMsg(). We must not lose this message
	// since RecvMsg() will always return the message in the buffer if there
	// is one before reading from the actual stream.
	select {
	case msg := <-s.buffer:
		reflect.ValueOf(m).Elem().Set(reflect.ValueOf(msg).Elem())
		s.buffer <- msg
		return nil
	default:
	}

	// If the buffer is empty, read the head of the stream
	// into `m`.
	v := m.(proto.Message)
	err := s.ServerStream.RecvMsg(v)
	if err != nil {
		return err
	}

	// Add the message in the buffer
	s.buffer <- v
	return nil
}

// RecvMsg is a wrapper around the original stream. It looks into the
// buffer to see if there is a  message there. If so, it returns it.
// Else it reads from the stream as normal.
func (s *StreamBuffer) RecvMsg(m any) error {
	s.mutex.Lock()
	defer s.mutex.Unlock()

	select {
	case msg := <-s.buffer:
		reflect.ValueOf(m).Elem().Set(reflect.ValueOf(msg).Elem())
		return nil
	default:
		return s.ServerStream.RecvMsg(m)
	}
}
