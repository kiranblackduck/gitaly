package reftable

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"gitlab.com/gitlab-org/gitaly/v18/internal/git"
	"gitlab.com/gitlab-org/gitaly/v18/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v18/internal/git/localrepo"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/config"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper/testcfg"
)

type mockBlocker struct {
	repo    *localrepo.Repo
	block   func() error
	unblock func() error
}

func (mb *mockBlocker) Block() error {
	if mb.block != nil {
		return mb.block()
	}
	return nil
}

func (mb *mockBlocker) Unblock() error {
	if mb.unblock != nil {
		return mb.unblock()
	}
	return nil
}

func (mb *mockBlocker) Repo() *localrepo.Repo {
	return mb.repo
}

func TestMigrator(t *testing.T) {
	testhelper.SkipWithReftable(t, "checks migration from files-backend")

	t.Parallel()

	type setupData struct {
		blocker              *mockBlocker
		repoPath             string
		expectedErrSubstring string
	}

	for _, tc := range []struct {
		desc  string
		setup func(t *testing.T, ctx context.Context, cfg config.Cfg) setupData
	}{
		{
			desc: "no packed-refs",
			setup: func(t *testing.T, ctx context.Context, cfg config.Cfg) setupData {
				repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
					SkipCreationViaService: true,
				})

				return setupData{
					blocker: &mockBlocker{
						repo: localrepo.NewTestRepo(t, cfg, repoProto),
					},
					repoPath:             repoPath,
					expectedErrSubstring: "packed-refs not found",
				}
			},
		},
		{
			desc: "already on reftable",
			setup: func(t *testing.T, ctx context.Context, cfg config.Cfg) setupData {
				repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
					SkipCreationViaService: true,
				})
				gittest.Exec(t, cfg, "-C", repoPath, "refs", "migrate", "--ref-format=reftable")

				return setupData{
					blocker: &mockBlocker{
						repo: localrepo.NewTestRepo(t, cfg, repoProto),
					},
					repoPath: repoPath,
				}
			},
		},
		{
			desc: "already on reftable",
			setup: func(t *testing.T, ctx context.Context, cfg config.Cfg) setupData {
				repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
					SkipCreationViaService: true,
				})
				gittest.Exec(t, cfg, "-C", repoPath, "refs", "migrate", "--ref-format=reftable")

				return setupData{
					blocker: &mockBlocker{
						repo: localrepo.NewTestRepo(t, cfg, repoProto),
					},
					repoPath: repoPath,
				}
			},
		},
		{
			desc: "with packed-refs",
			setup: func(t *testing.T, ctx context.Context, cfg config.Cfg) setupData {
				repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
					SkipCreationViaService: true,
				})
				gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch("branch"))
				gittest.Exec(t, cfg, "-C", repoPath, "pack-refs", "--all")

				return setupData{
					blocker: &mockBlocker{
						repo: localrepo.NewTestRepo(t, cfg, repoProto),
					},
					repoPath: repoPath,
				}
			},
		},
		{
			desc: "with packed-refs and some loose refs",
			setup: func(t *testing.T, ctx context.Context, cfg config.Cfg) setupData {
				repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
					SkipCreationViaService: true,
				})
				c1 := gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch("branch"), gittest.WithTree(
					gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
						{Path: "foo", Mode: "100644", Content: "foo"},
					})),
				)
				gittest.Exec(t, cfg, "-C", repoPath, "pack-refs", "--all")

				gittest.WriteCommit(t, cfg, repoPath, gittest.WithParents(c1), gittest.WithBranch("loose"),
					gittest.WithTree(gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
						{Path: "foo", Mode: "100644", Content: "bar"},
					})),
				)

				return setupData{
					blocker: &mockBlocker{
						repo: localrepo.NewTestRepo(t, cfg, repoProto),
					},
					repoPath: repoPath,
				}
			},
		},
		{
			desc: "packed-refs modified",
			setup: func(t *testing.T, ctx context.Context, cfg config.Cfg) setupData {
				repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
					SkipCreationViaService: true,
				})
				gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch("branch"), gittest.WithTree(
					gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
						{Path: "foo", Mode: "100644", Content: "foo"},
					})),
				)
				gittest.Exec(t, cfg, "-C", repoPath, "pack-refs", "--all")

				blockFn := func() error {
					return os.Chtimes(filepath.Join(repoPath, "packed-refs"), time.Now(), time.Now())
				}

				return setupData{
					blocker: &mockBlocker{
						repo:  localrepo.NewTestRepo(t, cfg, repoProto),
						block: blockFn,
					},
					repoPath:             repoPath,
					expectedErrSubstring: "packed-refs modified",
				}
			},
		},
		{
			desc: "ref modified before blocking",
			setup: func(t *testing.T, ctx context.Context, cfg config.Cfg) setupData {
				repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
					SkipCreationViaService: true,
				})
				c1 := gittest.WriteCommit(t, cfg, repoPath, gittest.WithBranch("branch"), gittest.WithTree(
					gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
						{Path: "foo", Mode: "100644", Content: "foo"},
					})),
				)
				c2 := gittest.WriteCommit(t, cfg, repoPath, gittest.WithParents(c1), gittest.WithBranch("loose"),
					gittest.WithTree(gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
						{Path: "foo", Mode: "100644", Content: "bar"},
					})),
				)
				gittest.WriteCommit(t, cfg, repoPath, gittest.WithParents(c2), gittest.WithBranch("loose-2"),
					gittest.WithTree(gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
						{Path: "foo", Mode: "100644", Content: "goo"},
					})),
				)
				gittest.Exec(t, cfg, "-C", repoPath, "pack-refs", "--all")

				blockFn := func() error {
					gittest.WriteCommit(t, cfg, repoPath, gittest.WithParents(c2), gittest.WithBranch("loose"),
						gittest.WithTree(gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{
							{Path: "foo", Mode: "100644", Content: "boo"},
						})),
					)

					return nil
				}

				return setupData{
					blocker: &mockBlocker{
						repo:  localrepo.NewTestRepo(t, cfg, repoProto),
						block: blockFn,
					},
					repoPath: repoPath,
				}
			},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			ctx := testhelper.Context(t)
			cfg := testcfg.Build(t)
			data := tc.setup(t, ctx, cfg)

			before := gittest.Exec(t, cfg, "-C", data.repoPath, "refs", "list")
			// Some tests modify the repository in the block stage. We should update
			// the refs list accordingly.
			if data.blocker.block != nil {
				prev := data.blocker.block
				data.blocker.block = func() error {
					err := prev()
					before = gittest.Exec(t, cfg, "-C", data.repoPath, "refs", "list")
					return err
				}
			}

			migrator := Migrator{}
			migrateErr := migrator.Migrate(ctx, data.blocker)

			repo := localrepo.NewTestRepo(t, cfg, data.blocker.Repo().Repository)
			backend, err := repo.ReferenceBackend(ctx)
			require.NoError(t, err)

			if len(data.expectedErrSubstring) > 0 {
				require.Contains(t, migrateErr.Error(), data.expectedErrSubstring)
				require.Equal(t, git.ReferenceBackendFiles, backend)
			} else {
				require.NoError(t, migrateErr)
				require.Equal(t, git.ReferenceBackendReftables, backend)
			}

			after := gittest.Exec(t, cfg, "-C", data.repoPath, "refs", "list")
			require.Equal(t, string(before), string(after))
		})
	}
}
