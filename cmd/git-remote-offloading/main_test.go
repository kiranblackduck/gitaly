package main

import (
	"bytes"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
	"golang.org/x/exp/maps"
)

func TestCapabilitiesCmd(t *testing.T) {
	t.Parallel()
	var resultBuf bytes.Buffer
	ctx := testhelper.Context(t)
	err := capabilities(ctx, nil, &resultBuf)
	require.NoError(t, err)

	expectedCapabilities := maps.Keys(remoteCommandSupported)
	actualCapabilities := strings.Split(strings.TrimSpace(resultBuf.String()), "\n")

	require.ElementsMatch(t, expectedCapabilities, actualCapabilities)
}
