package gossip

import (
	"testing"

	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
)

// TestMain is the entry point for the test suite in the gossip package.
func TestMain(m *testing.M) {
	testhelper.Run(m)
}
