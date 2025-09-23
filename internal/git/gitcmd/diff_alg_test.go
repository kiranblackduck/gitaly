package gitcmd_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/featureflag"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gitcmd"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/diff"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper/testcfg"
)

func TestCustomDiffAlgorithms(t *testing.T) {
	ctx := featureflag.ContextWithFeatureFlag(testhelper.Context(t), featureflag.DiffAlgorithm, true)
	cfg := testcfg.Build(t)

	gitCmdFactory, cleanup, err := gitcmd.NewExecCommandFactory(cfg, testhelper.SharedLogger(t))
	require.NoError(t, err)
	defer cleanup()

	testCases := []struct {
		algorithm      string
		expectedResult string
	}{
		{
			algorithm: "myers",
			expectedResult: `@@ -1,9 +1,9 @@
-unique line 1
+unique line 3
 common
 common
 common
-unique line 2
+unique line 1
 common
 common
 common
-unique line 3
+unique line 2
`,
		},
		{
			algorithm: "minimal",
			expectedResult: `@@ -1,9 +1,9 @@
-unique line 1
+unique line 3
 common
 common
 common
-unique line 2
+unique line 1
 common
 common
 common
-unique line 3
+unique line 2
`,
		},
		{
			algorithm: "histogram",
			expectedResult: `@@ -1,9 +1,9 @@
+unique line 3
+common
+common
+common
 unique line 1
 common
 common
 common
 unique line 2
-common
-common
-common
-unique line 3
`,
		},
		{
			algorithm: "patience",
			expectedResult: `@@ -1,9 +1,9 @@
+unique line 3
+common
+common
+common
 unique line 1
 common
 common
 common
 unique line 2
-common
-common
-common
-unique line 3
`,
		},
		{
			algorithm: "unknown", // unknown should default to myers
			expectedResult: `@@ -1,9 +1,9 @@
-unique line 1
+unique line 3
 common
 common
 common
-unique line 2
+unique line 1
 common
 common
 common
-unique line 3
+unique line 2
`,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.algorithm, func(t *testing.T) {
			repo, repoPath := gittest.CreateRepository(t, ctx, cfg, gittest.CreateRepositoryConfig{
				SkipCreationViaService: true,
			})

			before := gittest.TreeEntry{Path: "file.txt", Mode: "100644", Content: `unique line 1
common
common
common
unique line 2
common
common
common
unique line 3
`}
			after := gittest.TreeEntry{Path: "file.txt", Mode: "100644", Content: `unique line 3
common
common
common
unique line 1
common
common
common
unique line 2
`}
			tree := gittest.WriteTree(t, cfg, repoPath, []gittest.TreeEntry{{Path: ".gitattributes", Mode: "100644", Content: fmt.Sprintf("*.txt diff=%s", tc.algorithm)}})
			gitAttributes := gittest.WriteCommit(t, cfg, repoPath, gittest.WithTree(tree), gittest.WithBranch("HEAD"))

			commitB := gittest.WriteCommit(t, cfg, repoPath, gittest.WithTreeEntries(before), gittest.WithParents(gitAttributes))
			commitC := gittest.WriteCommit(t, cfg, repoPath, gittest.WithTreeEntries(after), gittest.WithParents(commitB))

			cmd, err := gitCmdFactory.New(ctx, repo, gitcmd.Command{
				Name: "diff",
				Flags: []gitcmd.Option{
					gitcmd.Flag{Name: "--raw"},
					gitcmd.Flag{Name: "--patch"},
					gitcmd.Flag{Name: fmt.Sprintf("--abbrev=%d", gittest.DefaultObjectHash.EncodedLen())},
				},
				Args:        []string{commitB.String(), commitC.String()},
				PostSepArgs: []string{"file.txt"},
			},
				gitcmd.WithConfig(gitcmd.ConfigPair{Key: "attr.tree", Value: tree.String()}),
				gitcmd.WithSetupStdout())
			require.NoError(t, err)

			diffParser := diff.NewDiffParser(gittest.DefaultObjectHash, cmd, diff.Limits{EnforceLimits: false})

			for !diffParser.Parse() {
				require.Nil(t, diffParser.Err())
			}

			require.NoError(t, cmd.Wait())

			result := diffParser.Diff()

			require.Equal(t, []byte(tc.expectedResult), result.Patch)
		})
	}
}
