package snapshot

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage/mode"
	"gitlab.com/gitlab-org/gitaly/v16/internal/testhelper"
)

func TestSnapshotFilter(t *testing.T) {
	// create a tmp dir and all its structure, notice the leading "/" is needed.
	testingRootDir := testhelper.TempDir(t)
	umask := testhelper.Umask()
	entriesShouldStay := testhelper.DirectoryState{
		"/":                              {Mode: fs.ModeDir | umask.Mask(0o700)},
		"/config":                        {Mode: mode.File, Content: []byte{}},
		"/.gitaly-full-repack-timestamp": {Mode: mode.File, Content: []byte("1999-July-1")},
		"/gitaly-language.stats":         {Mode: mode.File, Content: []byte("en")},
		"/custom_hooks":                  {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/custom_hooks/a-hook":           {Mode: mode.File, Content: []byte("a hook")},
		"/refs":                          {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/refs/heads":                    {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/refs/tags":                     {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/reftable":                      {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/objects":                       {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/objects/info":                  {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/objects/pack":                  {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/objects/info/commit-graphs":    {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/objects/info/alternates":       {Mode: mode.File, Content: []byte("bla")},
		"/objects/info/commit-graph":     {Mode: mode.File, Content: []byte("bla")},
		"/objects/info/commit-graphs/commit-graph-chain":       {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/multi-pack-index":                       {Mode: mode.File, Content: []byte("bla")},
		"/objects/12":                                          {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/objects/12/3f7d4e2cba986d43d9a4d5e58e1f2305f0c0b6a1": {Mode: mode.File, Content: []byte("bla")},
		"/objects/a6":                                          {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/objects/a6/a6f4d6cb2e1b9a7930e01db68bc3c1f5943733e52ff6cb7b2dcf1a4738d29c18":               {Mode: mode.File, Content: []byte("bla")},
		"/objects/info/commit-graphs/graph-1.graph":                                                  {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-1234567890abcdef1234567890abcdef12345678.pack":                           {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-1234567890abcdef1234567890abcdef12345678.idx":                            {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-1234567890abcdef1234567890abcdef12345678.rev":                            {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-1234567890abcdef1234567890abcdef12345678.bitmap":                         {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-9c07ab982ccbd33e3ea1a8b2048b1c6c3d1f6e5bcbfa3d3ce13e6ec01e5935f2.pack":   {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-c81a913b8b08f7d69bfaab9a9db9a1d8a9ec4ef9b4e556290cb9a8cf867e3d04.idx":    {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-1a35b2d0f2f3c0adca8b5c1d3a98b09e0a3fa5d4516c2d5e5cce9b21a7b9f3a2.rev":    {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-5fa2f4c4e8c3a9e1dc7f5e4c8b1a0dbf0c2d3f4b1d5a6c9e3e8b7d0c4f9a2e61.bitmap": {Mode: mode.File, Content: []byte("bla")},

		"/HEAD":                     {Mode: mode.File, Content: []byte("bla")},
		"/packed-refs":              {Mode: mode.File, Content: []byte("bla")},
		"/refs/heads/master":        {Mode: mode.File, Content: []byte("bla")},
		"/refs/heads/feature-x":     {Mode: mode.File, Content: []byte("bla")},
		"/refs/remotes":             {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/refs/remotes/origin":      {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/refs/remotes/origin/main": {Mode: mode.File, Content: []byte("bla")},
		"/refs/tags/v1.0.0":         {Mode: mode.File, Content: []byte("bla")},
		"/reftable/0x000000000001-0x000000000004-b74a713a.ref": {Mode: mode.File, Content: []byte("bla")},
		"/reftable/tables.list":                                {Mode: mode.File, Content: []byte("bla")},
	}

	entriesShouldBeRemoved := testhelper.DirectoryState{
		"/description":     {Mode: mode.File, Content: []byte("bla")},
		"/info":            {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/hooks":           {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/worktrees":       {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/gitlab-worktree": {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/some-garbage":    {Mode: fs.ModeDir | umask.Mask(fs.ModePerm)},
		"/info/attributes": {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-234567890abcdef1234567890abcdef12345678.keep":                           {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-1234567890abcdef1234567890abcdef12345678.mtime":                         {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-3ed1a7c8f0b2e4c1d9a8e3f4b0c5d6a1b9f3e7c4d2b1f0e8a3c7d5b2e0a9c6d3.keep":  {Mode: mode.File, Content: []byte("bla")},
		"/objects/pack/pack-0b2e4c1d9a3ed1a7c8f8e3f4b0c5d6a1b9f3e7c4d2b1f0e8a3c7d5b2e0a9abcd.mtime": {Mode: mode.File, Content: []byte("bla")},
		"/refs/heads/main.lock": {Mode: mode.File, Content: []byte("bla")},
	}

	// Create all entries.
	allEntries := map[string]testhelper.DirectoryEntry{}
	maps.Copy(allEntries, entriesShouldStay)
	maps.Copy(allEntries, entriesShouldBeRemoved)
	for path, metadata := range allEntries {
		if path == "/" {
			continue
		}
		err := os.MkdirAll(filepath.Join(testingRootDir, filepath.Dir(path)), fs.ModePerm)
		require.NoError(t, err)
		if metadata.Mode.IsDir() {
			err = os.MkdirAll(filepath.Join(testingRootDir, path), metadata.Mode)
			require.NoError(t, err)
		} else {
			err = os.WriteFile(filepath.Join(testingRootDir, path), metadata.Content.([]byte), mode.File)
			require.NoError(t, err)
		}

	}

	// Create a filter and 	do a walk and delete unmatched files.
	filter := NewRegexSnapshotFilter()
	walkError := filepath.WalkDir(testingRootDir, func(path string, d os.DirEntry, err error) error {
		relPath, relPathErr := filepath.Rel(testingRootDir, path)
		require.NoError(t, relPathErr)
		if !filter.Matches(relPath, d.IsDir()) {
			require.NoError(t, os.RemoveAll(filepath.Join(testingRootDir, relPath)))
		}

		return nil
	})
	require.NoError(t, walkError)
	testhelper.RequireDirectoryState(t, testingRootDir, "", entriesShouldStay)
}
