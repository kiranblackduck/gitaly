package main

import (
	"github.com/stretchr/testify/require"
	"os"
	"testing"
)

func TestDetect(t *testing.T) {
	tests := []struct {
		name           string
		inputFile      string
		jobName        string
		expectedFlakes []FlakyTest
	}{
		{
			name:      "when top-level and table test flakes are found",
			inputFile: "testdata/flakes.junit",
			jobName:   "test CI job",
			expectedFlakes: []FlakyTest{
				{
					GoVersion: "go1.23.6 darwin/arm64",
					Package:   "gitlab.com/gitlab-org/gitaly/tools/flake-detector/testdata",
					TestName:  "TestFlakyTopLevel",
					Log:       "=== RUN   TestFlakyTopLevel\n--- FAIL: TestFlakyTopLevel (0.00s)\n",
				},
				{
					GoVersion: "go1.23.6 darwin/arm64",
					Package:   "gitlab.com/gitlab-org/gitaly/tools/flake-detector/testdata",
					TestName:  "TestFlakyTableTest/test-one",
					Log:       "=== RUN   TestFlakyTableTest/test-one\n--- FAIL: TestFlakyTableTest/test-one (0.00s)\n",
				},
			},
		},
		{
			name:      "when top-level flakes are found",
			inputFile: "testdata/flakes-toplevel.junit",
			jobName:   "test CI job",
			expectedFlakes: []FlakyTest{
				{
					GoVersion: "go1.23.6 darwin/arm64",
					Package:   "gitlab.com/gitlab-org/gitaly/tools/flake-detector/testdata",
					TestName:  "TestFlakyTopLevel",
					Log:       "=== RUN   TestFlakyTopLevel\n--- FAIL: TestFlakyTopLevel (0.00s)\n",
				},
			},
		},
		{
			name:      "when table-test flakes are found",
			inputFile: "testdata/flakes-table.junit",
			jobName:   "test CI job",
			expectedFlakes: []FlakyTest{
				{
					GoVersion: "go1.23.6 darwin/arm64",
					Package:   "gitlab.com/gitlab-org/gitaly/tools/flake-detector/testdata",
					TestName:  "TestFlakyTableTest/test-one",
					Log:       "=== RUN   TestFlakyTableTest/test-one\n--- FAIL: TestFlakyTableTest/test-one (0.00s)\n",
				},
			},
		},
		{
			name:      "when table-test flakes are found (reordered)",
			inputFile: "testdata/flakes-table-reordered.junit",
			jobName:   "test CI job",
			expectedFlakes: []FlakyTest{
				{
					GoVersion: "go1.23.6 darwin/arm64",
					Package:   "gitlab.com/gitlab-org/gitaly/tools/flake-detector/testdata",
					TestName:  "TestFlakyTableTest/test-one",
					Log:       "=== RUN   TestFlakyTableTest/test-one\n--- FAIL: TestFlakyTableTest/test-one (0.00s)\n",
				},
			},
		},
		{
			name:      "when no flakes are found",
			inputFile: "testdata/pass.junit",
			jobName:   "test CI job",
		},
	}

	for _, tc := range tests {
		tc := tc
		t.Run(tc.name, func(t *testing.T) {
			_ = os.Setenv("CI_JOB_NAME", tc.jobName)
			defer os.Unsetenv("CI_JOB_NAME")

			actualFlakes, err := Detect(tc.inputFile)
			require.NoError(t, err)

			require.ElementsMatch(t, tc.expectedFlakes, actualFlakes)
		})
	}
}
