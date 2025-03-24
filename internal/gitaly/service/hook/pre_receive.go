package hook

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"sync"

	"github.com/golang/protobuf/ptypes/wrappers"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper/chunk"
	"gitlab.com/gitlab-org/gitaly/v16/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"gitlab.com/gitlab-org/gitaly/v16/streamio"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

func (s *server) PreReceiveHook(stream gitalypb.HookService_PreReceiveHookServer) error {
	firstRequest, err := stream.Recv()
	if err != nil {
		return structerr.NewInternal("receiving first request: %w", err)
	}

	if err := validatePreReceiveHookRequest(stream.Context(), s.locator, firstRequest); err != nil {
		return structerr.NewInvalidArgument("%w", err)
	}
	repository := firstRequest.GetRepository()

	stdin := streamio.NewReader(func() ([]byte, error) {
		req, err := stream.Recv()
		return req.GetStdin(), err
	})

	var m sync.Mutex
	stdout := streamio.NewSyncWriter(&m, func(p []byte) error {
		return stream.Send(&gitalypb.PreReceiveHookResponse{Stdout: p})
	})
	stderr := streamio.NewSyncWriter(&m, func(p []byte) error {
		return stream.Send(&gitalypb.PreReceiveHookResponse{Stderr: p})
	})

	if err := s.manager.PreReceiveHook(
		stream.Context(),
		repository,
		firstRequest.GetGitPushOptions(),
		firstRequest.GetEnvironmentVariables(),
		stdin,
		stdout,
		stderr,
	); err != nil {
		var exitError *exec.ExitError
		if errors.As(err, &exitError) {
			return preReceiveHookResponse(stream, int32(exitError.ExitCode()), "")
		}

		return preReceiveHookResponse(stream, 1, fmt.Sprintf("%s", err))
	}

	return preReceiveHookResponse(stream, 0, "")
}

func validatePreReceiveHookRequest(ctx context.Context, locator storage.Locator, in *gitalypb.PreReceiveHookRequest) error {
	return locator.ValidateRepository(ctx, in.GetRepository())
}

type preReceiveHookErrorSender struct {
	errorCode int32
	bytes     *wrappers.BytesValue
	send      func(*wrappers.BytesValue, int32) error
}

func (p *preReceiveHookErrorSender) Reset() {
	if p.bytes != nil {
		p.bytes.Value = p.bytes.Value[:0]
		return
	}

	p.bytes = &wrappers.BytesValue{}
}

func (p *preReceiveHookErrorSender) Append(m proto.Message) {
	p.bytes.Value = append(p.bytes.Value, m.(*wrappers.BytesValue).Value...)
}

func (p *preReceiveHookErrorSender) Send() error {
	return p.send(p.bytes, p.errorCode)
}

func preReceiveHookResponse(stream gitalypb.HookService_PreReceiveHookServer, code int32, stderr string) error {
	if stderr == "" {
		if err := stream.Send(&gitalypb.PreReceiveHookResponse{
			ExitStatus: &gitalypb.ExitStatus{Value: code},
			Stderr:     []byte(""),
		}); err != nil {
			return structerr.NewInternal("sending response: %w", err)
		}

		return nil
	}

	chunker := chunk.New(&preReceiveHookErrorSender{
		errorCode: code,
		send: func(bytes *wrappers.BytesValue, errorCode int32) error {
			return stream.Send(&gitalypb.PreReceiveHookResponse{
				ExitStatus: &gitalypb.ExitStatus{Value: errorCode},
				Stderr:     []byte(bytes.Value),
			})
		},
	})

	if err := chunker.Send(wrapperspb.Bytes([]byte(stderr))); err != nil {
		return structerr.NewInternal("sending response: %w", err)
	}

	if err := chunker.Flush(); err != nil {
		return structerr.NewInternal("sending response: %w", err)
	}

	return nil
}
