package diff

import (
	"bufio"
	"bytes"
	"fmt"
	"io"

	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gitcmd"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/diff"
	"gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/internal/structerr"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
)

func (s *server) CommitDiff(in *gitalypb.CommitDiffRequest, stream gitalypb.DiffService_CommitDiffServer) error {
	ctx := stream.Context()

	s.logger.WithFields(log.Fields{
		"LeftCommitId":  in.GetLeftCommitId(),
		"RightCommitId": in.GetRightCommitId(),
		"Paths":         logPaths(in.GetPaths()),
	}).DebugContext(ctx, "CommitDiff")

	if err := validateRequest(ctx, s.locator, in); err != nil {
		return structerr.NewInvalidArgument("%w", err)
	}

	leftSha := in.GetLeftCommitId()
	rightSha := in.GetRightCommitId()
	whitespaceChanges := in.GetWhitespaceChanges()
	paths := in.GetPaths()

	repo := s.localRepoFactory.Build(in.GetRepository())

	objectHash, err := repo.ObjectHash(ctx)
	if err != nil {
		return fmt.Errorf("detecting object format: %w", err)
	}

	var limits diff.Limits
	if in.GetEnforceLimits() {
		limits.EnforceLimits = true
		limits.MaxFiles = int(in.GetMaxFiles())
		limits.MaxLines = int(in.GetMaxLines())
		limits.MaxBytes = int(in.GetMaxBytes())
		limits.MaxPatchBytes = int(in.GetMaxPatchBytes())

		if len(in.GetMaxPatchBytesForFileExtension()) > 0 {
			limits.MaxPatchBytesForFileExtension = map[string]int{}

			for extension, size := range in.GetMaxPatchBytesForFileExtension() {
				limits.MaxPatchBytesForFileExtension[extension] = int(size)
			}
		}
	}
	limits.CollapseDiffs = in.GetCollapseDiffs()
	limits.CollectAllPaths = in.GetCollectAllPaths()
	limits.SafeMaxFiles = int(in.GetSafeMaxFiles())
	limits.SafeMaxLines = int(in.GetSafeMaxLines())
	limits.SafeMaxBytes = int(in.GetSafeMaxBytes())

	cb := func(diff *diff.Diff) error {
		response := &gitalypb.CommitDiffResponse{
			FromPath:       diff.FromPath,
			ToPath:         diff.ToPath,
			FromId:         diff.FromID,
			ToId:           diff.ToID,
			OldMode:        diff.OldMode,
			NewMode:        diff.NewMode,
			Binary:         diff.Binary,
			OverflowMarker: diff.OverflowMarker,
			Collapsed:      diff.Collapsed,
			TooLarge:       diff.TooLarge,
		}

		if len(diff.Patch) <= s.MsgSizeThreshold {
			response.RawPatchData = diff.Patch
			response.EndOfPatch = true

			if err := stream.Send(response); err != nil {
				return structerr.NewInternal("send: %w", err)
			}
		} else {
			patch := diff.Patch

			for len(patch) > 0 {
				if len(patch) > s.MsgSizeThreshold {
					response.RawPatchData = patch[:s.MsgSizeThreshold]
					patch = patch[s.MsgSizeThreshold:]
				} else {
					response.RawPatchData = patch
					response.EndOfPatch = true
					patch = nil
				}

				if err := stream.Send(response); err != nil {
					return structerr.NewInternal("send: %w", err)
				}

				// Use a new response so we don't send other fields (FromPath, ...) over and over
				response = &gitalypb.CommitDiffResponse{}
			}
		}

		return nil
	}

	commonFlags := []gitcmd.Option{
		gitcmd.Flag{Name: "--find-renames=30%"},
		gitcmd.Flag{Name: fmt.Sprintf("--abbrev=%d", objectHash.EncodedLen())},
		gitcmd.Flag{Name: "--full-index"},
	}
	if in.GetDiffMode() == gitalypb.CommitDiffRequest_WORDDIFF {
		commonFlags = append(commonFlags, gitcmd.Flag{Name: "--word-diff=porcelain"})
	}

	var commonPostSepArgs []string
	if len(paths) > 0 {
		for _, path := range paths {
			commonPostSepArgs = append(commonPostSepArgs, string(path))
		}
	}

	if whitespaceChanges == gitalypb.CommitDiffRequest_WHITESPACE_CHANGES_UNSPECIFIED {
		cmd := gitcmd.Command{
			Name: "diff",
			Flags: []gitcmd.Option{
				gitcmd.Flag{Name: "--patch"},
				gitcmd.Flag{Name: "--raw"},
			},
			Args: []string{leftSha, rightSha},
		}
		cmd.Flags = append(cmd.Flags, commonFlags...)
		cmd.PostSepArgs = append(cmd.PostSepArgs, commonPostSepArgs...)

		return s.eachDiff(ctx, repo, objectHash, cmd, limits, cb)
	}

	// git-diff-tree(1) gives us the raw format output. We purposely don't apply any
	// whitespace ignoring flags here.
	diffTree := gitcmd.Command{
		Name: "diff-tree",
		Flags: []gitcmd.Option{
			gitcmd.Flag{Name: "-r"},
			gitcmd.Flag{Name: "-z"},
		},
		Args: []string{leftSha, rightSha},
	}
	diffTree.Flags = append(diffTree.Flags, commonFlags...)
	diffTree.PostSepArgs = append(diffTree.PostSepArgs, commonPostSepArgs...)

	diffTreeExec, err := repo.Exec(ctx, diffTree,
		gitcmd.WithSetupStdout())
	if err != nil {
		return structerr.NewInternal("diff-tree: %w", err)
	}

	// We need to consume the raw format output here in order to transform it into a slice of
	// diff.Raw structs that diff.PatchParser expects. We also need to pass the raw output directly
	// to git-diff-pairs. Because we need to fully-consume the output first, we can't simply use
	// an io.TeeReader to split the stream.
	rawLines, err := io.ReadAll(diffTreeExec)
	if err != nil {
		return structerr.NewInternal("diff-tree: read raw lines: %w", err)
	}

	var parsedRawLines []diff.Raw
	// This is icky, but the parser is internally-dependent on bufio.Reader's functions.
	if err := parsePaths(bufio.NewReader(bytes.NewReader(rawLines)), func(path *gitalypb.ChangedPaths) error {
		// The status byte is always the first character of the status string.
		var status byte
		if len(path.GetStatus().String()) > 0 {
			status = path.GetStatus().String()[0]
		}

		// In our case, we expect both paths to be populated. It's not necessary, but this
		// eliminates a potentially breaking change for clients.
		srcPath := path.GetOldPath()
		if len(srcPath) == 0 {
			srcPath = path.GetPath()
		}

		parsedRawLines = append(parsedRawLines, diff.Raw{
			SrcMode: path.GetOldMode(),
			DstMode: path.GetNewMode(),
			SrcOID:  path.GetOldBlobId(),
			DstOID:  path.GetNewBlobId(),
			Status:  status,
			SrcPath: srcPath,
			DstPath: path.GetPath(),
		})
		return nil
	}); err != nil {
		return structerr.NewInternal("diff-tree: read raw lines: %w", err)
	}

	// git-diff-pairs(1) consumes the raw format output to return the actual patch bodies.
	diffPairs := gitcmd.Command{
		Name: "diff-pairs",
		Flags: []gitcmd.Option{
			gitcmd.Flag{Name: "-z"},
		},
	}
	if whitespaceChanges == gitalypb.CommitDiffRequest_WHITESPACE_CHANGES_IGNORE_ALL {
		diffPairs.Flags = append(diffPairs.Flags, gitcmd.Flag{Name: "--ignore-all-space"})
	} else if whitespaceChanges == gitalypb.CommitDiffRequest_WHITESPACE_CHANGES_IGNORE {
		diffPairs.Flags = append(diffPairs.Flags, gitcmd.Flag{Name: "--ignore-space-change"})
	}
	diffPairs.Flags = append(diffPairs.Flags, commonFlags...)

	diffPairsExec, err := repo.Exec(ctx, diffPairs,
		gitcmd.WithConfig(gitcmd.ConfigPair{Key: "diff.noprefix", Value: "false"}),
		gitcmd.WithStdin(bytes.NewReader(rawLines)),
		gitcmd.WithSetupStdout())
	if err != nil {
		return structerr.NewInternal("diff-pairs: %w", err)
	}

	// Now we combine the two and call diff.PatchParser to assemble the results. This will
	// give us diffs with empty patch bodies if whitespace is ignored, and the diff only
	// contains whitespace.
	if err := s.eachDiffWithPatchParser(objectHash, diffPairsExec, limits, parsedRawLines, cb); err != nil {
		return structerr.NewInternal("parse patches: %w", err)
	}

	if err := diffPairsExec.Wait(); err != nil {
		return structerr.NewInternal("wait diff-pairs: %w", err)
	}

	return nil
}
