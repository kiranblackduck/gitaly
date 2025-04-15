package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
)

type Issue struct {
	IID int    `json:"iid"`
	URL string `json:"web_url"`
}

const (
	patEnvVar      = "GITALY_TOOLS_FLAKE_DETECTOR_PAT"
	gitalyRepoPath = "gitlab-org/gitaly"
)

type Reporter struct {
	baseURL string
	pat     string
	client  *http.Client
}

func NewReporter() (*Reporter, error) {
	r := Reporter{
		client:  &http.Client{},
		baseURL: "https://gitlab.com",
	}

	pat, ok := os.LookupEnv(patEnvVar)
	if !ok {
		return nil, fmt.Errorf("environment variable %s is not set", patEnvVar)
	}

	r.pat = pat

	return &r, nil
}

func (r *Reporter) WithBaseURL(url string) {
	r.baseURL = url
}

func (r *Reporter) Get(flake FlakyTest) (Issue, bool, error) {
	req, err := http.NewRequest("GET", fmt.Sprintf("%s/api/v4/projects/%s/issues", r.baseURL, url.QueryEscape(gitalyRepoPath)), nil)
	if err != nil {
		return Issue{}, false, fmt.Errorf("form request: %w", err)
	}

	q := req.URL.Query()
	q.Add("search", fmt.Sprintf("[Flaky Test] %s", flake.TestName))
	q.Add("in", "title")
	q.Add("labels", "type::maintenance,maintenance::pipelines,group::gitaly")
	q.Add("per_page", "1")
	req.URL.RawQuery = q.Encode()

	req.Header.Add("PRIVATE-TOKEN", r.pat)

	resp, err := r.client.Do(req)
	if err != nil {
		return Issue{}, false, fmt.Errorf("do request: %w", err)
	}

	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return Issue{}, false, fmt.Errorf("read response body: %w", err)
	}

	var issues []Issue
	if err := json.Unmarshal(b, &issues); err != nil {
		return Issue{}, false, fmt.Errorf("unmarshal response: %w", err)
	}

	if len(issues) == 0 {
		// Not found
		return Issue{}, false, nil
	}

	return issues[0], true, nil
}

func (r *Reporter) Create(flake FlakyTest) (Issue, error) {
	req, err := http.NewRequest("POST", fmt.Sprintf("%s/api/v4/projects/%s/issues", r.baseURL, url.QueryEscape(gitalyRepoPath)), nil)
	if err != nil {
		return Issue{}, fmt.Errorf("form request: %w", err)
	}

	q := req.URL.Query()
	q.Add("title", fmt.Sprintf("[Flaky Test] %s", flake.TestName))
	q.Add("labels", "type::maintenance,maintenance::pipelines,group::gitaly,~failure::flaky-test,~priority::1,~workflow::ready for development")
	q.Add("description", `
## Steps

- [ ] Additional information about the failure has been recorded.
- [ ] This issue has been assigned the current milestone.
- [ ] Flaky test has been quarantined with testhelper.SkipQuarantinedTest
- [ ] Flaky test has been fixed and quarantine removed.
`)
	req.URL.RawQuery = q.Encode()

	req.Header.Add("PRIVATE-TOKEN", r.pat)

	resp, err := r.client.Do(req)
	if err != nil {
		return Issue{}, fmt.Errorf("do request: %w", err)
	}

	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return Issue{}, fmt.Errorf("read response body: %w", err)
	}

	var issue Issue
	if err := json.Unmarshal(b, &issue); err != nil {
		return Issue{}, fmt.Errorf("unmarshal response: %w", err)
	}

	return issue, nil
}
