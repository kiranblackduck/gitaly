package diff

import (
	"fmt"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/git/gittest"
)

func TestPatchParser(t *testing.T) {
	t.Parallel()

	zeroOID := gittest.DefaultObjectHash.ZeroOID
	oid1 := gittest.DefaultObjectHash.HashData([]byte("1"))
	oid2 := gittest.DefaultObjectHash.HashData([]byte("2"))

	addRaw := Raw{
		SrcMode: 0,
		DstMode: 0o100644,
		SrcOID:  zeroOID.String(),
		DstOID:  oid1.String(),
		Status:  'A',
		SrcPath: []byte("foo"),
	}

	addDiff := fmt.Sprintf(`diff --git a/foo b/foo
new file mode 100644
index %[1]s..%[2]s
--- /dev/null
+++ b/foo
@@ -0,0 +1 @@
+foo
`, zeroOID, oid1)

	deleteRaw := Raw{
		SrcMode: 0o100644,
		DstMode: 0,
		SrcOID:  oid1.String(),
		DstOID:  zeroOID.String(),
		Status:  'D',
		SrcPath: []byte("foo"),
	}

	deleteDiff := fmt.Sprintf(`diff --git a/foo b/foo
deleted file mode 100644
index %[1]s..%[2]s
--- a/foo
+++ /dev/null
@@ -1 +0,0 @@
-foo
`, oid1, zeroOID)

	for _, tc := range []struct {
		desc          string
		rawInfo       []Raw
		diffOutput    string
		limit         int32
		expectedDiffs []*Diff
		expectedErr   string
	}{
		{
			desc:          "empty diff",
			rawInfo:       nil,
			diffOutput:    "",
			expectedDiffs: nil,
		},
		{
			desc: "invalid diff header",
			rawInfo: []Raw{
				addRaw,
			},
			diffOutput:  "invalid --git a/file-01.txt b/file-01.txt\n",
			expectedErr: "read diff header: diff header regexp mismatch",
		},
		{
			desc: "single diff",
			rawInfo: []Raw{
				addRaw,
			},
			diffOutput: addDiff,
			expectedDiffs: []*Diff{
				{
					lineCount: 1,
					byteCount: 5,
					FromID:    zeroOID.String(),
					ToID:      oid1.String(),
					NewMode:   addRaw.DstMode,
					ToPath:    addRaw.SrcPath,
					PatchSize: 19,
					FromPath:  []byte("foo"),
					Patch:     []byte("@@ -0,0 +1 @@\n+foo\n"),
				},
			},
		},
		{
			desc: "multiple diffs",
			rawInfo: []Raw{
				addRaw,
				deleteRaw,
			},
			diffOutput: addDiff + deleteDiff,
			expectedDiffs: []*Diff{
				{
					lineCount: 1,
					byteCount: 5,
					FromID:    zeroOID.String(),
					ToID:      oid1.String(),
					NewMode:   addRaw.DstMode,
					ToPath:    addRaw.SrcPath,
					PatchSize: 19,
					FromPath:  []byte("foo"),
					Patch:     []byte("@@ -0,0 +1 @@\n+foo\n"),
				},
				{
					lineCount: 1,
					byteCount: 5,
					FromID:    oid1.String(),
					ToID:      zeroOID.String(),
					OldMode:   deleteRaw.SrcMode,
					ToPath:    deleteRaw.SrcPath,
					PatchSize: 19,
					FromPath:  []byte("foo"),
					Patch:     []byte("@@ -1 +0,0 @@\n-foo\n"),
				},
			},
		},
		{
			desc: "empty patch",
			rawInfo: []Raw{
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  oid1.String(),
					DstOID:  oid2.String(),
					Status:  'M',
					SrcPath: []byte("bar"),
				},
			},
			expectedDiffs: []*Diff{
				{
					OldMode:  0o100644,
					NewMode:  0o100644,
					FromID:   oid1.String(),
					ToID:     oid2.String(),
					FromPath: []byte("bar"),
					ToPath:   []byte("bar"),
					Patch:    nil,
				},
			},
		},
		{
			desc: "type change diff",
			rawInfo: []Raw{
				{
					SrcMode: 0o100644,
					DstMode: 0o120000,
					SrcOID:  oid1.String(),
					DstOID:  oid2.String(),
					Status:  'T',
					SrcPath: []byte("foo"),
				},
			},
			expectedDiffs: []*Diff{
				{
					FromID:   oid1.String(),
					ToID:     zeroOID.String(),
					OldMode:  0o100644,
					FromPath: []byte("foo"),
					ToPath:   []byte("foo"),
				},
				{
					FromID:   zeroOID.String(),
					ToID:     oid2.String(),
					NewMode:  0o120000,
					FromPath: []byte("foo"),
					ToPath:   []byte("foo"),
				},
			},
		},
		{
			desc: "limited diff",
			rawInfo: []Raw{
				addRaw,
			},
			limit:      10,
			diffOutput: addDiff,
			expectedDiffs: []*Diff{
				{
					lineCount: 1,
					byteCount: 5,
					FromID:    zeroOID.String(),
					ToID:      oid1.String(),
					NewMode:   addRaw.DstMode,
					ToPath:    addRaw.SrcPath,
					PatchSize: 19,
					FromPath:  []byte("foo"),
					Patch:     nil,
					TooLarge:  true,
				},
			},
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			var actual []*Diff
			parser := NewPatchParser(strings.NewReader(tc.diffOutput), tc.rawInfo, tc.limit, gittest.DefaultObjectHash)
			for parser.Parse() {
				// Make a deep copy of the diff.
				d := *parser.Diff()
				for _, p := range []*[]byte{&d.FromPath, &d.ToPath, &d.Patch} {
					*p = append([]byte(nil), *p...)
				}
				actual = append(actual, &d)
			}

			var actualErr string
			if err := parser.Err(); err != nil {
				actualErr = err.Error()
			}

			require.Equal(t, tc.expectedErr, actualErr)
			require.Equal(t, tc.expectedDiffs, actual)
		})
	}
}

func TestRaw_ToBytes(t *testing.T) {
	t.Parallel()

	zeroOID := gittest.DefaultObjectHash.ZeroOID
	oid1 := gittest.DefaultObjectHash.HashData([]byte("1"))
	oid2 := gittest.DefaultObjectHash.HashData([]byte("2"))

	for _, tc := range []struct {
		desc     string
		raw      Raw
		expected []byte
	}{
		{
			desc: "added",
			raw: Raw{
				SrcMode: 0,
				DstMode: 0o100644,
				SrcOID:  zeroOID.String(),
				DstOID:  oid1.String(),
				Status:  'A',
				SrcPath: []byte("foo"),
			},
			expected: []byte(":000000 100644 " + zeroOID.String() + " " + oid1.String() + " A\000foo\000"),
		},
		{
			desc: "renamed",
			raw: Raw{
				SrcMode: 0o100644,
				DstMode: 0o100644,
				SrcOID:  oid1.String(),
				DstOID:  oid2.String(),
				Status:  'R',
				Score:   50,
				SrcPath: []byte("foo"),
				DstPath: []byte("bar"),
			},
			expected: []byte(":100644 100644 " + oid1.String() + " " + oid2.String() + " R050\000foo\000bar\000"),
		},
		{
			desc: "copied",
			raw: Raw{
				SrcMode: 0o100644,
				DstMode: 0o100644,
				SrcOID:  oid1.String(),
				DstOID:  oid2.String(),
				Status:  'C',
				Score:   100,
				SrcPath: []byte("foo"),
				DstPath: []byte("bar"),
			},
			expected: []byte(":100644 100644 " + oid1.String() + " " + oid2.String() + " C100\000foo\000bar\000"),
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()

			toBytes := tc.raw.ToBytes()
			require.Equal(t, tc.expected, toBytes)

			// We might as well test the inverse too.
			rawFromLines, err := RawFromBytes(tc.expected)
			require.NoError(t, err)
			require.Equal(t, []Raw{tc.raw}, rawFromLines)
		})
	}
}

func TestRawFromLines(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		desc          string
		rawLines      []byte
		expected      []Raw
		expectedError string
	}{
		{
			desc:     "multiple modified files",
			rawLines: []byte(":100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 M\x00internal/gitaly/service/diff/commit_delta.go\x00:100644 100644 6038af70cd3a7e5fece0f3e48962653e8275b6f6 5bff1713a955d0aaf46e4c12128812ac03503c28 M\x00internal/gitaly/service/diff/commit_diff.go\x00:100644 100644 b92087af5fe304892fc56735fc85904d17755dbf d7bcb940b018da013e43fc53e674c30940c2a63d M\x00internal/gitaly/service/diff/utils.go\x00"),
			expected: []Raw{
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "2f8d8678a7ab8a78cb7ac330437a144f3660043f",
					DstOID:  "73bcf150bc30b0a3ee21a45a10e97f5cccc07c49",
					Status:  'M',
					SrcPath: []byte("internal/gitaly/service/diff/commit_delta.go"),
				},
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "6038af70cd3a7e5fece0f3e48962653e8275b6f6",
					DstOID:  "5bff1713a955d0aaf46e4c12128812ac03503c28",
					Status:  'M',
					SrcPath: []byte("internal/gitaly/service/diff/commit_diff.go"),
				},
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "b92087af5fe304892fc56735fc85904d17755dbf",
					DstOID:  "d7bcb940b018da013e43fc53e674c30940c2a63d",
					Status:  'M',
					SrcPath: []byte("internal/gitaly/service/diff/utils.go"),
				},
			},
		},
		{
			desc:     "modified, copied, and renamed files",
			rawLines: []byte(":100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 M\x00internal/gitaly/service/diff/commit_delta.go\x00:100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 C100\x00old_file\x00new_file\x00:100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 R92\x00old_file\x00new_file\x00"),
			expected: []Raw{
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "2f8d8678a7ab8a78cb7ac330437a144f3660043f",
					DstOID:  "73bcf150bc30b0a3ee21a45a10e97f5cccc07c49",
					Status:  'M',
					SrcPath: []byte("internal/gitaly/service/diff/commit_delta.go"),
				},
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "2f8d8678a7ab8a78cb7ac330437a144f3660043f",
					DstOID:  "73bcf150bc30b0a3ee21a45a10e97f5cccc07c49",
					Status:  'C',
					Score:   100,
					SrcPath: []byte("old_file"),
					DstPath: []byte("new_file"),
				},
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "2f8d8678a7ab8a78cb7ac330437a144f3660043f",
					DstOID:  "73bcf150bc30b0a3ee21a45a10e97f5cccc07c49",
					Status:  'R',
					Score:   92,
					SrcPath: []byte("old_file"),
					DstPath: []byte("new_file"),
				},
			},
		},
		{
			desc:     "renamed file - two digit similarity score",
			rawLines: []byte(":100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 R92\x00old_file\x00new_file\x00"),
			expected: []Raw{
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "2f8d8678a7ab8a78cb7ac330437a144f3660043f",
					DstOID:  "73bcf150bc30b0a3ee21a45a10e97f5cccc07c49",
					Status:  'R',
					Score:   92,
					SrcPath: []byte("old_file"),
					DstPath: []byte("new_file"),
				},
			},
		},
		{
			desc:     "renamed file - one digit similarity score",
			rawLines: []byte(":100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 R8\x00old_file\x00new_file\x00"),
			expected: []Raw{
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "2f8d8678a7ab8a78cb7ac330437a144f3660043f",
					DstOID:  "73bcf150bc30b0a3ee21a45a10e97f5cccc07c49",
					Status:  'R',
					Score:   8,
					SrcPath: []byte("old_file"),
					DstPath: []byte("new_file"),
				},
			},
		},
		{
			desc:     "copied file - three digit similarity score",
			rawLines: []byte(":100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 C100\x00old_file\x00new_file\x00"),
			expected: []Raw{
				{
					SrcMode: 0o100644,
					DstMode: 0o100644,
					SrcOID:  "2f8d8678a7ab8a78cb7ac330437a144f3660043f",
					DstOID:  "73bcf150bc30b0a3ee21a45a10e97f5cccc07c49",
					Status:  'C',
					Score:   100,
					SrcPath: []byte("old_file"),
					DstPath: []byte("new_file"),
				},
			},
		},
		{
			desc:          "malformed - second line starts without colon",
			rawLines:      []byte(":100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 C100\x00old_file\x00new_file\x00100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 C100\x00old_file\x00new_file"),
			expectedError: "expected line starting at index 120 but input appears malformed",
		},
		{
			desc:          "malformed - modes are not numeric",
			rawLines:      []byte(":foo bar 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 C100\x00old_file\x00new_file\x00"),
			expectedError: "parse raw line: parse src mode at 1",
		},
		{
			desc:          "malformed - truncated line",
			rawLines:      []byte(":100644 100644 2f8d8678a7ab8a78cb7ac330437a144"),
			expectedError: "expected line starting at index 19 but input appears malformed",
		},
		{
			desc:          "malformed - similarity score",
			rawLines:      []byte(":100644 100644 2f8d8678a7ab8a78cb7ac330437a144f3660043f 73bcf150bc30b0a3ee21a45a10e97f5cccc07c49 C-100\x00old_file\x00new_file\x00"),
			expectedError: "parse raw line: parse score at 97",
		},
		{
			desc:          "malformed - only delimiters after colon",
			rawLines:      []byte(":\x00\x00\x00"),
			expectedError: "parse raw line: parse src mode at 1",
		},
		{
			desc:          "malformed - empty line after colon",
			rawLines:      []byte(":"),
			expectedError: "parse raw line: parse src mode at 1",
		},
		{
			desc:          "malformed - only delimiters",
			rawLines:      []byte(" \x00 \x00\x00  "),
			expectedError: "expected line starting at index 0 but input appears malformed",
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			actual, err := RawFromBytes(tc.rawLines)
			if tc.expectedError == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, tc.expectedError)
			}

			require.Equal(t, tc.expected, actual)
		})
	}
}
