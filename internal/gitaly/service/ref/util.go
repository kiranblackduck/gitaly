package ref

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"math"
	"os/exec"
	"strings"
	"syscall"
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/featureflag"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/catfile"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gitcmd"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper/chunk"
	"gitlab.com/gitlab-org/gitaly/v16/internal/helper/lines"
	"gitlab.com/gitlab-org/gitaly/v16/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var localBranchFormatFields = []string{
	"%(refname)",
	"%(objectname)",
}

var localBranchCommitFormatFields = []string{
	"%(refname)",
	"%(objectname)",
	"%(subject)",
	"%(contents)",
	"%(authorname)",
	"%(authoremail)",
	"%(authordate)",
	"%(committername)",
	"%(committeremail)",
	"%(committerdate)",
	"%(contents:signature)",
	"%(tree)",
	"%(parent)",
}

func parseRef(ref []byte, length int) ([][]byte, error) {
	elements := bytes.Split(ref, []byte("\x00"))
	if len(elements) != length {
		return nil, fmt.Errorf("error parsing ref %q. expected len %d, got %d", ref, length, len(elements))
	}
	return elements, nil
}

func parseCommit(ref []byte) [][]byte {
	return bytes.Split(ref, []byte("\x00"))
}

func parseDate(date []byte) time.Time {
	layout := "Mon Jan 2 15:04:05 2006 -0700"

	t, err := time.Parse(layout, string(date))
	if err != nil {
		return time.Time{}
	}

	return t
}

func trimEmail(email []byte) []byte {
	return bytes.Trim(email, "<>")
}

func buildAllBranchesBranch(ctx context.Context, objectReader catfile.ObjectContentReader, elements [][]byte) (*gitalypb.FindAllBranchesResponse_Branch, error) {
	target, err := catfile.GetCommit(ctx, objectReader, git.Revision(elements[1]))
	if err != nil {
		return nil, err
	}

	return &gitalypb.FindAllBranchesResponse_Branch{
		Name:   elements[0],
		Target: target.GitCommit,
	}, nil
}

func buildBranch(ctx context.Context, objectReader catfile.ObjectContentReader, elements [][]byte) (*gitalypb.Branch, error) {
	target, err := catfile.GetCommit(ctx, objectReader, git.Revision(elements[1]))
	if err != nil {
		return nil, err
	}

	return &gitalypb.Branch{
		Name:         elements[0],
		TargetCommit: target.GitCommit,
	}, nil
}

func buildBranchWithoutCatfile(elements [][]byte) (*gitalypb.Branch, error) {
	var commit gitalypb.GitCommit
	var author, committer gitalypb.CommitAuthor

	for i, element := range elements {
		switch i {
		case 1:
			commit.Id = string(element)
		case 2:
			commit.Subject = element
		case 3:
			if len(element) > helper.MaxCommitOrTagMessageSize {
				element = element[:helper.MaxCommitOrTagMessageSize]
			}

			commit.Body = element
			commit.BodySize = int64(len(element))
		case 4:
			author.Name = elements[4]
		case 5:
			author.Email = trimEmail(element)
		case 6:
			authorDate := parseDate(element)
			author.Date = timestamppb.New(authorDate)
			author.Timezone = []byte(authorDate.Format("-0700"))
		case 7:
			committer.Name = element
		case 8:
			committer.Email = trimEmail(element)
		case 9:
			committerDate := parseDate(element)
			committer.Date = timestamppb.New(committerDate)
			committer.Timezone = []byte(committerDate.Format("-0700"))
		case 10:
			commit.SignatureType = catfile.DetectSignatureType(string(element))
		case 11:
			commit.TreeId = string(element)
		case 12:
			parentIDs := strings.Fields(string(elements[12]))
			if len(parentIDs) > 0 {
				commit.ParentIds = parentIDs
			}
		}
	}

	commit.Author = &author
	commit.Committer = &committer

	return &gitalypb.Branch{
		Name:         elements[0],
		TargetCommit: &commit,
	}, nil
}

func newFindLocalBranchesWriter(stream gitalypb.RefService_FindLocalBranchesServer, objectReader catfile.ObjectContentReader) lines.Sender {
	return func(refs [][]byte) error {
		ctx := stream.Context()
		var response *gitalypb.FindLocalBranchesResponse

		var branches []*gitalypb.Branch

		for _, ref := range refs {
			var branch *gitalypb.Branch
			var err error
			if featureflag.NoCatfileForRefs.IsEnabled(ctx) {
				elements := parseCommit(ref)
				branch, err = buildBranchWithoutCatfile(elements)
			} else {
				elements, parseRefErr := parseRef(ref, len(localBranchFormatFields))
				if parseRefErr != nil {
					return parseRefErr
				}
				branch, err = buildBranch(ctx, objectReader, elements)
			}

			if err != nil {
				return err
			}

			branches = append(branches, branch)
		}

		response = &gitalypb.FindLocalBranchesResponse{LocalBranches: branches}

		return stream.Send(response)
	}
}

func newFindAllBranchesWriter(stream gitalypb.RefService_FindAllBranchesServer, objectReader catfile.ObjectContentReader) lines.Sender {
	return func(refs [][]byte) error {
		var branches []*gitalypb.FindAllBranchesResponse_Branch
		ctx := stream.Context()

		for _, ref := range refs {
			elements := parseCommit(ref)

			branch, err := buildAllBranchesBranch(ctx, objectReader, elements)
			if err != nil {
				return err
			}
			branches = append(branches, branch)
		}
		return stream.Send(&gitalypb.FindAllBranchesResponse{Branches: branches})
	}
}

func newFindAllRemoteBranchesWriter(stream gitalypb.RefService_FindAllRemoteBranchesServer, objectReader catfile.ObjectContentReader) lines.Sender {
	return func(refs [][]byte) error {
		var branches []*gitalypb.Branch
		ctx := stream.Context()

		for _, ref := range refs {
			elements := parseCommit(ref)

			var branch *gitalypb.Branch
			var err error
			if featureflag.NoCatfileForRefs.IsEnabled(ctx) {
				branch, err = buildBranchWithoutCatfile(elements)
			} else {
				branch, err = buildBranch(ctx, objectReader, elements)
			}

			if err != nil {
				return err
			}
			branches = append(branches, branch)
		}

		return stream.Send(&gitalypb.FindAllRemoteBranchesResponse{Branches: branches})
	}
}

type findRefsOpts struct {
	cmdArgs []gitcmd.Option
	delim   byte
	lines.SenderOpts
	scannerDelimiter string
	pageToken        string
}

func splitFunc(delim []byte) bufio.SplitFunc {
	return func(data []byte, atEOF bool) (advance int, token []byte, err error) {
		if atEOF && len(data) == 0 {
			return 0, nil, nil
		}

		if i := bytes.Index(data, delim); i >= 0 {
			// Return the token up to (but not including) the delimiter
			// Advance past the delimiter
			return i + len(delim), data[0:i], nil
		}

		// If we're at EOF, return whatever data we have left
		if atEOF {
			return len(data), data, nil
		}

		// Request more data
		return 0, nil, nil
	}
}

func (s *server) findRefsChunk(ctx context.Context, chunker *chunk.Chunker, repo gitcmd.RepositoryExecutor, patterns []string, opts *findRefsOpts) error {
	var options []gitcmd.Option

	if len(opts.cmdArgs) == 0 {
		options = append(options, gitcmd.Flag{Name: "--format=%(refname)"}) // Default format
	} else {
		options = append(options, opts.cmdArgs...)
	}

	var stderr strings.Builder
	cmd, err := repo.Exec(ctx, gitcmd.Command{
		Name:  "for-each-ref",
		Flags: options,
		Args:  patterns,
	}, gitcmd.WithSetupStdout(), gitcmd.WithStderr(&stderr))
	if err != nil {
		return fmt.Errorf("spawning for-each-ref: %w", err)
	}

	scanner := bufio.NewScanner(cmd)
	buf := make([]byte, 10*1024*1024)
	scanner.Buffer(buf, 10*1024*1024)
	scanner.Split(splitFunc([]byte(opts.scannerDelimiter + "\n")))

	foundPageToken := (opts.pageToken == "")

	var numLines int

	for scanner.Scan() {
		line := scanner.Text()
		if !foundPageToken && strings.HasPrefix(line, opts.pageToken) {
			foundPageToken = true
			continue
		}

		if !foundPageToken {
			continue
		}

		numLines++

		elements := bytes.Split([]byte(line), []byte("\x00"))

		branch, err := buildBranchWithoutCatfile(elements)
		if err != nil {
			return err
		}

		if err := chunker.Send(branch); err != nil {
			return err
		}

		if opts.Limit > 0 && numLines >= opts.Limit {
			break
		}
	}

	if scanner.Err() != nil {
		return scanner.Err()
	}

	if !foundPageToken {
		return fmt.Errorf("sending lines: %w", lines.ErrInvalidPageToken)
	}

	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// When we have a limit set up and have sent all references upstream then the call to `Wait()` may
			// indeed cause us to tear down the still-running git-for-each-ref(1) process. Because we close stdout
			// before sending a signal the end result may be that the process will die with EPIPE because it failed
			// to write to stdout.
			//
			// This is an expected error though, and thus we ignore it here.
			status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
			if ok && status.Signaled() && status.Signal() == syscall.SIGPIPE {
				return nil
			}

			return structerr.New("listing failed with exit code %d", status.ExitStatus()).
				WithMetadata("stderr", stderr.String())
		}

		return fmt.Errorf("waiting for for-each-ref: %w", err)
	}

	return nil
}

func (s *server) findRefs(ctx context.Context, writer lines.Sender, repo gitcmd.RepositoryExecutor, patterns []string, opts *findRefsOpts) error {
	var options []gitcmd.Option

	if len(opts.cmdArgs) == 0 {
		options = append(options, gitcmd.Flag{Name: "--format=%(refname)"}) // Default format
	} else {
		options = append(options, opts.cmdArgs...)
	}

	var stderr strings.Builder
	cmd, err := repo.Exec(ctx, gitcmd.Command{
		Name:  "for-each-ref",
		Flags: options,
		Args:  patterns,
	}, gitcmd.WithSetupStdout(), gitcmd.WithStderr(&stderr))
	if err != nil {
		return fmt.Errorf("spawning for-each-ref: %w", err)
	}

	if err := lines.Send(cmd, writer, lines.SenderOpts{
		IsPageToken:    opts.IsPageToken,
		Delimiter:      opts.delim,
		Limit:          opts.Limit,
		PageTokenError: opts.PageTokenError,
	}); err != nil {
		return fmt.Errorf("sending lines: %w", err)
	}

	if err := cmd.Wait(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			// When we have a limit set up and have sent all references upstream then the call to `Wait()` may
			// indeed cause us to tear down the still-running git-for-each-ref(1) process. Because we close stdout
			// before sending a signal the end result may be that the process will die with EPIPE because it failed
			// to write to stdout.
			//
			// This is an expected error though, and thus we ignore it here.
			status, ok := exitErr.ProcessState.Sys().(syscall.WaitStatus)
			if ok && status.Signaled() && status.Signal() == syscall.SIGPIPE {
				return nil
			}

			return structerr.New("listing failed with exit code %d", status.ExitStatus()).
				WithMetadata("stderr", stderr.String())
		}

		return fmt.Errorf("waiting for for-each-ref: %w", err)
	}

	return nil
}

type paginationOpts struct {
	// Limit allows to set the maximum numbers of elements
	Limit int
	// IsPageToken allows control over which results are sent as part of the
	// response. When IsPageToken evaluates to true for the first time,
	// results will start to be sent as part of the response. This function
	// will	be called with an empty slice previous to sending the first line
	// in order to allow sending everything right from the beginning.
	IsPageToken func([]byte) bool
	// When PageTokenError is true then the response will return an error when
	// PageToken is not found.
	PageTokenError bool
}

func buildPaginationOpts(ctx context.Context, p *gitalypb.PaginationParameter) *paginationOpts {
	opts := &paginationOpts{}
	opts.IsPageToken = func(_ []byte) bool { return true }
	opts.Limit = math.MaxInt32

	if p == nil {
		return opts
	}

	if p.GetLimit() >= 0 {
		opts.Limit = int(p.GetLimit())
	}

	if p.GetPageToken() != "" {
		opts.IsPageToken = func(line []byte) bool {
			// Only use the first part of the line before \x00 separator
			if nullByteIndex := bytes.IndexByte(line, 0); nullByteIndex != -1 {
				line = line[:nullByteIndex]
			}

			return bytes.Equal(line, []byte(p.GetPageToken()))
		}
		opts.PageTokenError = true
	}

	return opts
}

func buildFindRefsOpts(ctx context.Context, p *gitalypb.PaginationParameter) *findRefsOpts {
	opts := buildPaginationOpts(ctx, p)

	refsOpts := &findRefsOpts{delim: '\n'}
	refsOpts.Limit = opts.Limit
	refsOpts.IsPageToken = opts.IsPageToken
	refsOpts.PageTokenError = opts.PageTokenError
	refsOpts.pageToken = p.GetPageToken()

	return refsOpts
}
