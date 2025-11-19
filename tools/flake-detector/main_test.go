package main

import (
	"github.com/stretchr/testify/require"
	"net/http"
	"net/http/httptest"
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

func TestReporter_Get(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		q := req.URL.Query()

		require.Equal(t, "[Flaky Test] TestLogManager_PruneLogEntries/trigger_log_entry_pruning_concurrently", q.Get("search"))
		require.Equal(t, "title", q.Get("in"))
		require.Equal(t, "type::maintenance,maintenance::pipelines,group::gitaly", q.Get("labels"))
		require.Equal(t, "1", q.Get("per_page"))

		require.NotEmpty(t, req.Header.Get("PRIVATE-TOKEN"))

		body, err := os.ReadFile("./testdata/issues_response.json")
		require.NoError(t, err)

		res.Write(body)
	}))

	require.NoError(t, os.Setenv("GITALY_TOOLS_FLAKE_DETECTOR_PAT", "nope"))
	defer os.Unsetenv("GITALY_TOOLS_FLAKE_DETECTOR_PAT")

	r, err := NewReporter()
	require.NoError(t, err)

	r.WithBaseURL(ts.URL)

	resp, found, err := r.Get(FlakyTest{TestName: "TestLogManager_PruneLogEntries/trigger_log_entry_pruning_concurrently"})
	require.NoError(t, err)
	require.True(t, found)

	require.EqualValues(t, Issue{
		IID: 6689,
		URL: "https://gitlab.com/gitlab-org/gitaly/-/issues/6689",
	}, resp)
}

func TestReporter_Create(t *testing.T) {
	ts := httptest.NewServer(http.HandlerFunc(func(res http.ResponseWriter, req *http.Request) {
		require.Equal(t, http.MethodPost, req.Method)

		q := req.URL.Query()

		require.Equal(t, "[Flaky Test] TestLogManager_PruneLogEntries/trigger_log_entry_pruning_concurrently", q.Get("title"))
		require.Equal(t, "type::maintenance,maintenance::pipelines,group::gitaly,~failure::flaky-test,~priority::1,~workflow::ready for development", q.Get("labels"))
		require.Equal(t, `
## Steps

- [ ] Additional information about the failure has been recorded.
- [ ] This issue has been assigned the current milestone.
- [ ] Flaky test has been quarantined with testhelper.SkipQuarantinedTest
- [ ] Flaky test has been fixed and quarantine removed.
`, q.Get("description"))

		require.NotEmpty(t, req.Header.Get("PRIVATE-TOKEN"))

		body, err := os.ReadFile("./testdata/issue_response.json")
		require.NoError(t, err)

		res.Write(body)
	}))

	require.NoError(t, os.Setenv("GITALY_TOOLS_FLAKE_DETECTOR_PAT", "nope"))
	defer os.Unsetenv("GITALY_TOOLS_FLAKE_DETECTOR_PAT")

	r, err := NewReporter()
	require.NoError(t, err)

	r.WithBaseURL(ts.URL)

	resp, err := r.Create(FlakyTest{TestName: "TestLogManager_PruneLogEntries/trigger_log_entry_pruning_concurrently"})
	require.NoError(t, err)

	require.EqualValues(t, Issue{
		IID: 6689,
		URL: "https://gitlab.com/gitlab-org/gitaly/-/issues/6689",
	}, resp)
}
