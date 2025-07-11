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

	"gitlab.com/gitlab-org/gitaly/v16/internal/command"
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
	"%(authordate:unix)",
	"%(authordate:format:%z)",
	"%(committername)",
	"%(committeremail)",
	"%(committerdate:unix)",
	"%(committerdate:format:%z)",
	"%(contents:signature)",
	"%(tree)",
	"%(parent)",
}

func parseRef(ref []byte, length int) ([][]byte, error) {
	elements := bytes.Split(ref, []byte("\x00"))
	if len(elements) != length {
		return nil, fmt.Errorf("error parsing ref %q", ref)
	}
	return elements, nil
}

func parseCommit(ref []byte) [][]byte {
	return bytes.Split(ref, []byte("\x00"))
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
			authorDateSec := git.ParseDateSeconds(string(element))
			author.Date = &timestamppb.Timestamp{Seconds: authorDateSec}
		case 7:
			author.Timezone = element
		case 8:
			committer.Name = element
		case 9:
			committer.Email = trimEmail(element)
		case 10:
			committerDateSec := git.ParseDateSeconds(string(element))
			committer.Date = &timestamppb.Timestamp{Seconds: committerDateSec}
		case 11:
			committer.Timezone = element
		case 12:
			commit.SignatureType = git.DetectSignatureType(string(element))
		case 13:
			commit.TreeId = string(element)
		case 14:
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
	return func(refs [][]byte, hasNextPage bool) error {
		ctx := stream.Context()
		var response *gitalypb.FindLocalBranchesResponse

		var branches []*gitalypb.Branch

		for _, ref := range refs {
			elements, err := parseRef(ref, len(localBranchFormatFields))
			if err != nil {
				return err
			}

			branch, err := buildBranch(ctx, objectReader, elements)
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
	return func(refs [][]byte, hasNextPage bool) error {
		var branches []*gitalypb.FindAllBranchesResponse_Branch
		ctx := stream.Context()

		for _, ref := range refs {
			elements, err := parseRef(ref, len(localBranchFormatFields))
			if err != nil {
				return err
			}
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
	return func(refs [][]byte, hasNextPage bool) error {
		var branches []*gitalypb.Branch
		ctx := stream.Context()

		for _, ref := range refs {
			elements, err := parseRef(ref, len(localBranchFormatFields))
			if err != nil {
				return err
			}
			branch, err := buildBranch(ctx, objectReader, elements)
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
	sortBy string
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

// Iterator is an iterator that iterates over a set of references
type Iterator interface {
	Next() bool
	Err() error
	Ref() *gitalypb.Branch
	Close() error
}

type commitIterator struct {
	scanner        *bufio.Scanner
	err            error
	currentBranch  *gitalypb.Branch
	stderr         bytes.Buffer
	numLines       int
	foundPageToken bool
	opts           *findRefsOpts
	done           bool
	cmd            *command.Command
}

var fullCommitFields = []string{
	"%(refname)",
	"%(objectname)",
	"%(subject)",
	"%(contents)",
	"%(authorname)",
	"%(authoremail)",
	"%(authordate:unix)",
	"%(authordate:format:%z)",
	"%(committername)",
	"%(committeremail)",
	"%(committerdate:unix)",
	"%(committerdate:format:%z)",
	"%(contents:signature)",
	"%(tree)",
	"%(parent)",
}

// NewBranchIterator creates a new iterator that populates branch information
func NewBranchIterator(
	ctx context.Context,
	repo gitcmd.RepositoryExecutor,
	opts *findRefsOpts,
	patterns []string,
) (Iterator, error) {
	c := &commitIterator{
		stderr:         bytes.Buffer{},
		opts:           opts,
		foundPageToken: !opts.PageTokenError,
	}

	delimiter := "\x03"

	options := []gitcmd.Option{
		// %00 inserts the null character into the output (see for-each-ref docs)
		gitcmd.Flag{Name: "--format=" + strings.Join(fullCommitFields, "%00") + delimiter},
	}

	if opts.sortBy != "" {
		options = append(options, gitcmd.Flag{Name: "--sort=" + opts.sortBy})
	}

	cmd, err := repo.Exec(ctx, gitcmd.Command{
		Name:  "for-each-ref",
		Flags: options,
		Args:  patterns,
	}, gitcmd.WithSetupStdout(), gitcmd.WithStderr(&c.stderr))
	if err != nil {
		return nil, fmt.Errorf("spawning for-each-ref: %w", err)
	}

	c.cmd = cmd

	scanner := bufio.NewScanner(cmd)
	buf := make([]byte, 1*1024*1024)
	scanner.Buffer(buf, 1*1024*1024)
	scanner.Split(splitFunc([]byte(delimiter + "\n")))
	c.scanner = scanner

	return c, nil
}

func (c *commitIterator) Next() bool {
	if c.numLines >= c.opts.Limit {
		c.done = true
	}

	if c.done {
		return false
	}

	for c.scanner.Scan() {
		line := c.scanner.Text()
		if !c.foundPageToken && c.opts.IsPageToken([]byte(line)) {
			c.foundPageToken = true
			continue
		}

		if !c.foundPageToken {
			continue
		}

		c.numLines++

		elements := bytes.Split([]byte(line), []byte("\x00"))

		branch, err := buildBranchWithoutCatfile(elements)
		if err != nil {
			c.err = err
			return false
		}

		c.currentBranch = branch
		return true
	}

	return false
}

func (c *commitIterator) Ref() *gitalypb.Branch {
	return c.currentBranch
}

func (c *commitIterator) Err() error {
	return c.err
}

func (c *commitIterator) Close() error {
	if c.opts.PageTokenError && !c.foundPageToken {
		return fmt.Errorf("sending lines: %w", lines.ErrInvalidPageToken)
	}

	if err := c.cmd.Wait(); err != nil {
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
				WithMetadata("stderr", c.stderr.String())
		}

		return fmt.Errorf("waiting for for-each-ref: %w", err)
	}

	return nil
}

func (s *server) findRefsWithIterator(
	ctx context.Context,
	chunker *chunk.Chunker,
	repo gitcmd.RepositoryExecutor,
	patterns []string,
	opts *findRefsOpts,
) (err error) {
	iterator, err := NewBranchIterator(ctx, repo, opts, patterns)
	if err != nil {
		return err
	}

	defer func() {
		err = iterator.Close()
	}()

	for iterator.Next() {
		if err := chunker.Send(iterator.Ref()); err != nil {
			return err
		}
	}

	if err := iterator.Err(); err != nil {
		return err
	}

	if err := chunker.Flush(); err != nil {
		return err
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

			fmt.Printf("stderr: %s\n", stderr.String())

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

	return refsOpts
}
