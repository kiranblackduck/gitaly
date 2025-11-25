package reftable

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"regexp"

	"gitlab.com/gitlab-org/gitaly/v18/internal/git"
	"gitlab.com/gitlab-org/gitaly/v18/internal/git/gitcmd"
	"gitlab.com/gitlab-org/gitaly/v18/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v18/internal/git/updateref"
)

var nameRegex = regexp.MustCompile("^[[:ascii:]]*'([[:ascii:]]*)'\n$")

type Blocker interface {
	Block() error
	Unblock() error
	Repo() *localrepo.Repo
}

type Migrator struct{}

func (m *Migrator) migrateWithDryRun(ctx context.Context, repo *localrepo.Repo) (string, error) {
	cmd, err := repo.Exec(ctx, gitcmd.Command{
		Name:   "refs",
		Action: "migrate",
		Flags: []gitcmd.Option{
			gitcmd.Flag{Name: "--ref-format=reftable"},
			gitcmd.Flag{Name: "--no-reflog"},
			gitcmd.Flag{Name: "--dry-run"},
		},
	}, gitcmd.WithSetupStdout())
	if err != nil {
		return "", fmt.Errorf("running refs migrate: %w", err)
	}

	output, err := io.ReadAll(cmd)
	if err != nil {
		return "", fmt.Errorf("reading refs migrate output: %w", err)
	}

	if err = cmd.Wait(); err != nil {
		return "", fmt.Errorf("closing refs migrate: %w", err)
	}

	matches := nameRegex.FindStringSubmatch(string(output))
	if len(matches) != 2 {
		return "", fmt.Errorf("couldn't find migration directory")
	}

	return matches[1], nil
}

func (m *Migrator) applyLooseRefs(
	ctx context.Context,
	repo *localrepo.Repo,
	repoPath string,
	updater *updateref.Updater,
) error {
	err := filepath.WalkDir(filepath.Join(repoPath, "refs"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}

		if d.IsDir() {
			return nil
		}

		content, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("reading file: %w", err)
		}
		content = bytes.TrimSpace(content)

		refname, err := filepath.Rel(repoPath, path)
		if err != nil {
			return fmt.Errorf("parsing refname: %w", err)
		}

		if strings.HasPrefix(string(content), "ref: ") {
			return updater.UpdateSymbolicReference(git.ReferenceName(refname), git.ReferenceName(content[5:]))
		} else {
			return updater.Update(git.ReferenceName(refname), git.ObjectID(content), "")
		}
	})
	if err != nil {
		return fmt.Errorf("walking refs folder: %w", err)
	}

	head, err := repo.GetDefaultBranch(ctx)
	if err != nil {
		return fmt.Errorf("reading HEAD ref: %w", err)
	}

	return updater.UpdateSymbolicReference("HEAD", head)
}

func (m *Migrator) swapBackend(
	ctx context.Context,
	repo *localrepo.Repo,
	repoPath, reftablePath string,
) error {
	if err := os.Rename(
		filepath.Join(reftablePath, "reftable"),
		filepath.Join(repoPath, "reftable"),
	); err != nil {
		return fmt.Errorf("moving the reftable folder: %w", err)
	}

	var stderr bytes.Buffer
	if err := repo.ExecAndWait(ctx, gitcmd.Command{
		Name:   "config",
		Action: "set",
		Args:   []string{"core.repositoryformatversion", "1"},
	}, gitcmd.WithStderr(&stderr)); err != nil {
		return fmt.Errorf("writing repository format version config: %w: %v", err, stderr.String())
	}

	if err := repo.ExecAndWait(ctx, gitcmd.Command{
		Name:   "config",
		Action: "set",
		Args:   []string{"extensions.refstorage", "reftable"},
	}, gitcmd.WithStderr(&stderr)); err != nil {
		return fmt.Errorf("writing refstorage config: %w: %v", err, stderr.String())
	}

	return nil
}

func (m *Migrator) cleanupRepo(repoPath, reftablePath string) error {
	if err := os.Rename(
		filepath.Join(reftablePath, "HEAD"),
		filepath.Join(repoPath, "HEAD"),
	); err != nil {
		return fmt.Errorf("replace HEAD: %w", err)
	}

	if err := os.Remove(filepath.Join(repoPath, "packed-refs")); err != nil {
		return fmt.Errorf("removing packed-refs: %w", err)
	}

	if err := os.RemoveAll(filepath.Join(repoPath, "refs")); err != nil {
		return fmt.Errorf("removing refs: %w", err)
	}

	if err := os.Rename(
		filepath.Join(reftablePath, "refs"),
		filepath.Join(repoPath, "refs"),
	); err != nil {
		return fmt.Errorf("move dry-run refs folder: %w", err)
	}

	if err := os.Remove(reftablePath); err != nil {
		return fmt.Errorf("removing migration folder: %w", err)
	}

	return nil
}

func (m *Migrator) Migrate(ctx context.Context, blocker Blocker) (err error) {
	repo := blocker.Repo()

	backend, err := repo.ReferenceBackend(ctx)
	if err != nil {
		return fmt.Errorf("reference backend: %w", err)
	}

	// Already migrated \m/
	if backend == git.ReferenceBackendReftables {
		return nil
	}

	repoPath, err := repo.Path(ctx)
	if err != nil {
		return fmt.Errorf("getting repo path: %w", err)
	}

	before, err := os.Stat(filepath.Join(repoPath, "packed-refs"))
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("packed-refs not found: %w", err)
		}
		return fmt.Errorf("stat packed-refs: %w", err)
	}

	reftablePath, err := m.migrateWithDryRun(ctx, repo)
	if err != nil {
		return fmt.Errorf("creating dry-run reftable: %w", err)
	}
	defer func() {
		if err != nil {
			if cleanupErr := os.RemoveAll(reftablePath); cleanupErr != nil {
				err = errors.Join(err, cleanupErr)
			}
		}
	}()

	uri := git.CreateRefURI(git.ReferenceBackendReftables, reftablePath)
	updater, err := updateref.New(
		ctx,
		repo,
		updateref.WithNoDeref(),
		updateref.WithDisabledTransactions(),
		updateref.WithRefURI(uri))
	if err != nil {
		return fmt.Errorf("creating updateref: %w", err)
	}

	if err := updater.Start(); err != nil {
		return fmt.Errorf("start update-ref: %w", err)
	}

	if err := func() (returnedErr error) {
		if returnedErr = blocker.Block(); returnedErr != nil {
			return fmt.Errorf("failed to block: %w", returnedErr)
		}

		if err = m.applyLooseRefs(ctx, repo, repoPath, updater); err != nil {
			return fmt.Errorf("applying loose-refs: %w", err)
		}

		if err := updater.Commit(); err != nil {
			return fmt.Errorf("commit update-ref: %w", err)
		}

		after, err := os.Stat(filepath.Join(repoPath, "packed-refs"))
		if err != nil {
			return fmt.Errorf("stat packed-refs: %w", err)
		}

		defer func() {
			if err := blocker.Unblock(); err != nil {
				returnedErr = errors.Join(fmt.Errorf("failed to unblock: %w", err), returnedErr)
			}
		}()

		if before.ModTime().Compare(after.ModTime()) != 0 {
			return fmt.Errorf("packed-refs modified")
		}

		return m.swapBackend(ctx, repo, repoPath, reftablePath)
	}(); err != nil {
		return fmt.Errorf("swapping backend: %w", err)
	}

	return m.cleanupRepo(repoPath, reftablePath)
}
