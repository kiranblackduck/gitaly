package driver

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/git/gittest"
	"gitlab.com/gitlab-org/gitaly/v18/internal/gitaly/storage"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper/testcfg"
)

func TestGetSealedLayers(t *testing.T) {
	logger := testhelper.NewLogger(t)
	workingDir := testhelper.TempDir(t)
	setupFn := func(t *testing.T, relativePath string, baseLSN storage.LSN) {

		layerDir := filepath.Join(workingDir, relativePath)

		baseDir := fmt.Sprintf("base-1-%s", baseLSN.String())
		require.NoError(t, os.MkdirAll(filepath.Join(layerDir, baseDir), 0755))
		require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(2).String(), "sealed"), 0755))
		require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(8).String(), "sealed"), 0755))
		require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(12).String(), "pending"), 0755))
		require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(17).String(), "pending"), 0755))
	}

	for _, tc := range []struct {
		desc         string
		relativePath string
		baseLSN      storage.LSN
		//setupFn       func(t *testing.T, relativePath string, baseLSN storage.LSN)
		expectedResFn func(t *testing.T, relativePath string) []string
		expectedErr   error
	}{
		{
			desc:         "base layer LSN is the smallest in sealed layers",
			relativePath: "@hashed/34/1f/341f0001.git",
			baseLSN:      0,
			expectedResFn: func(t *testing.T, relativePath string) []string {
				layerDir := filepath.Join(workingDir, relativePath)
				require.DirExists(t, layerDir)
				return []string{
					filepath.Join(filepath.Join(workingDir, relativePath), storage.LSN(2).String(), "sealed"),
					filepath.Join(filepath.Join(workingDir, relativePath), storage.LSN(8).String(), "sealed"),
				}
			},
			expectedErr: nil,
		},
		{
			desc:         "base layer LSN is the largest in sealed layers",
			relativePath: "@hashed/34/1f/341f0002.git",
			baseLSN:      100,
			expectedResFn: func(t *testing.T, relativePath string) []string {
				layerDir := filepath.Join(workingDir, relativePath)
				require.DirExists(t, layerDir)
				return []string{}
			},
			expectedErr: nil,
		},
		{
			desc:         "base layer LSN is among in sealed layer LSNs and expected all sealed layers",
			relativePath: "@hashed/34/1f/341f0003.git",
			baseLSN:      1,
			expectedResFn: func(t *testing.T, relativePath string) []string {
				layerDir := filepath.Join(workingDir, relativePath)
				require.DirExists(t, layerDir)
				return []string{
					filepath.Join(filepath.Join(workingDir, relativePath), storage.LSN(2).String(), "sealed"),
					filepath.Join(filepath.Join(workingDir, relativePath), storage.LSN(8).String(), "sealed"),
				}
			},
			expectedErr: nil,
		},
		{
			desc:         "base layer LSN is among in sealed layer LSNs and expected some sealed layers",
			relativePath: "@hashed/34/1f/341f0004.git",
			baseLSN:      4,
			expectedResFn: func(t *testing.T, relativePath string) []string {
				layerDir := filepath.Join(workingDir, relativePath)
				require.DirExists(t, layerDir)
				return []string{
					filepath.Join(filepath.Join(workingDir, relativePath), storage.LSN(8).String(), "sealed"),
				}
			},
			expectedErr: nil,
		},
		{
			desc:         "base layer LSN is among in sealed layer LSNs and expected some sealed layers",
			relativePath: "@hashed/34/1f/341f0005.git",
			baseLSN:      9,
			expectedResFn: func(t *testing.T, relativePath string) []string {
				layerDir := filepath.Join(workingDir, relativePath)
				require.DirExists(t, layerDir)
				return []string{}
			},
			expectedErr: nil,
		},
	} {
		t.Run(tc.desc, func(t *testing.T) {
			t.Parallel()
			setupFn(t, tc.relativePath, tc.baseLSN)
			sealedLayers, err := getSealedLayers(logger, workingDir, tc.relativePath, tc.baseLSN)
			if tc.expectedErr != nil {
				require.Equal(t, tc.expectedErr, err)

			} else {
				expected := tc.expectedResFn(t, tc.relativePath)
				require.ElementsMatch(t, expected, sealedLayers)
			}
		})
	}
}

func TestStackedOvlManager_Layers_SingleFlightCreateBase(t *testing.T) {

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)
	logger := testhelper.NewLogger(t)
	workingDir := testhelper.TempDir(t)
	storageRoot := cfg.Storages[0].Path

	// Create a repository
	repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg,
		gittest.CreateRepositoryConfig{
			SkipCreationViaService: true,
		})
	relativePath := repoProto.GetRelativePath()
	baseLSN := storage.LSN(0)

	ovlMgr := StackedOvlManager{
		logger:        logger,
		workingDir:    workingDir,
		storageRoot:   storageRoot,
		lowerDirLimit: 50,
		states:        &sync.Map{},
	}

	wg := sync.WaitGroup{}
	mu := &sync.Mutex{}
	currentCall := 1
	actualBases := make([]string, currentCall)
	actualSealedLayers := make([][]string, currentCall)
	actualErrors := make([]error, currentCall)

	// Create base layer in the first run
	for i := 0; i < currentCall; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			base, sealed, err := ovlMgr.Layers(ctx, repoPath, repoProto.GetRelativePath(), baseLSN)
			mu.Lock()
			defer mu.Unlock()
			actualBases[i] = base
			actualSealedLayers[i] = sealed
			actualErrors[i] = err
		}(i)
	}
	wg.Wait()

	for i := 0; i < currentCall; i++ {
		require.NoError(t, actualErrors[i])
		require.Equal(t, filepath.Join(workingDir, relativePath, fmt.Sprintf("base-%s", baseLSN.String())), actualBases[i])
		require.Equal(t, 0, len(actualSealedLayers[i]))
	}

	// Start to have sealed layer
	layerDir := filepath.Join(workingDir, relativePath)
	require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(2).String(), "sealed"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(8).String(), "sealed"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(12).String(), "pending"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(17).String(), "pending"), 0755))

	for i := 0; i < currentCall; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			base, sealed, err := ovlMgr.Layers(ctx, repoPath, repoProto.GetRelativePath(), baseLSN)
			mu.Lock()
			defer mu.Unlock()
			actualBases[i] = base
			actualSealedLayers[i] = sealed
			actualErrors[i] = err
		}(i)
	}
	wg.Wait()

	for i := 0; i < currentCall; i++ {
		require.NoError(t, actualErrors[i])
		require.Equal(t, filepath.Join(workingDir, relativePath, fmt.Sprintf("base-%s", baseLSN.String())), actualBases[i])
		require.ElementsMatch(t, actualSealedLayers[i], []string{
			filepath.Join(filepath.Join(workingDir, relativePath), storage.LSN(2).String(), "sealed"),
			filepath.Join(filepath.Join(workingDir, relativePath), storage.LSN(8).String(), "sealed"),
		})
	}
}

func TestStackedOvlManager_Layers_BaseLayerSwitch(t *testing.T) {

	ctx := testhelper.Context(t)
	cfg := testcfg.Build(t)
	logger := testhelper.NewLogger(t)
	workingDir := testhelper.TempDir(t)
	storageRoot := cfg.Storages[0].Path

	// Create a repository
	repoProto, repoPath := gittest.CreateRepository(t, ctx, cfg,
		gittest.CreateRepositoryConfig{
			SkipCreationViaService: true,
		})
	relativePath := repoProto.GetRelativePath()
	baseLSN := storage.LSN(0)

	ovlMgr := StackedOvlManager{
		logger:        logger,
		workingDir:    workingDir,
		storageRoot:   storageRoot,
		lowerDirLimit: 2,
		states:        &sync.Map{},
	}

	wg := sync.WaitGroup{}
	mu := &sync.Mutex{}
	currentCall := 4
	actualBases := make([]string, currentCall)
	actualSealedLayers := make([][]string, currentCall)
	actualErrors := make([]error, currentCall)

	// Create base layer in the first run
	for i := 0; i < currentCall; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			base, sealed, err := ovlMgr.Layers(ctx, repoPath, repoProto.GetRelativePath(), baseLSN)
			mu.Lock()
			defer mu.Unlock()
			actualBases[i] = base
			actualSealedLayers[i] = sealed
			actualErrors[i] = err
		}(i)
	}
	wg.Wait()

	for i := 0; i < currentCall; i++ {
		require.NoError(t, actualErrors[i])
		require.Equal(t, filepath.Join(workingDir, relativePath, fmt.Sprintf("base-%s", baseLSN.String())), actualBases[i])
		require.Equal(t, 0, len(actualSealedLayers[i]))
	}

	// Start to have sealed layer
	layerDir := filepath.Join(workingDir, relativePath)
	require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(2).String(), "sealed"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(8).String(), "sealed"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(12).String(), "sealed"), 0755))
	require.NoError(t, os.MkdirAll(filepath.Join(layerDir, storage.LSN(17).String(), "pending"), 0755))

	currentLSN := storage.LSN(9)
	for i := 0; i < currentCall; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			base, sealed, err := ovlMgr.Layers(ctx, repoPath, repoProto.GetRelativePath(), currentLSN)
			mu.Lock()
			defer mu.Unlock()
			actualBases[i] = base
			actualSealedLayers[i] = sealed
			actualErrors[i] = err
		}(i)
	}
	wg.Wait()

	for i := 0; i < currentCall; i++ {
		require.NoError(t, actualErrors[i])
		require.Equal(t, filepath.Join(workingDir, relativePath, fmt.Sprintf("base-%s", currentLSN.String())), actualBases[i])
		require.ElementsMatch(t, actualSealedLayers[i], []string{
			filepath.Join(filepath.Join(workingDir, relativePath), storage.LSN(12).String(), "sealed"),
		})
	}
}

func TestStackedOvlManager_TrackUsage(t *testing.T) {

	// Setup OvlMar state
	//ctx := testhelper.Context(t)
	baseLayerLSN := 1
	sealedLayerNumber := 3
	cfg := testcfg.Build(t)
	logger := testhelper.NewLogger(t)
	workingDir := testhelper.TempDir(t)
	storageRoot := cfg.Storages[0].Path
	ovlMgr := StackedOvlManager{
		logger:        logger,
		workingDir:    workingDir,
		storageRoot:   storageRoot,
		lowerDirLimit: 50,
		states:        &sync.Map{},
	}
	repoRelativePath := "@hashed/14/86/14863228a.git"

	base := filepath.Join(workingDir, repoRelativePath, "base-"+storage.LSN(baseLayerLSN).String())
	sealedLayers := make([]string, sealedLayerNumber)
	for i, lsn := 0, baseLayerLSN; i < sealedLayerNumber; i++ {
		lsn++
		sealedLayers[i] = filepath.Join(workingDir, repoRelativePath, storage.LSN(lsn).String(), "sealed")
	}
	slices.Reverse(sealedLayers)
	lowerDirs := append(sealedLayers, base)
	// We have len(lowerDirs) possibilities, e.g. lowerDirs is [3,2,1,base]
	// we have [base], [1, base], [2, 1, base], [3,2,1,base]
	lower := make([]string, len(lowerDirs))
	for i := 0; i < len(lowerDirs); i++ {
		lower[i] = strings.Join(lowerDirs[len(lowerDirs)-i-1:], ":")
	}

	ovlMgr.states.Store(repoRelativePath, &RepoSnapshotState{
		logger:          logger,
		lock:            &sync.RWMutex{},
		activeBase:      base,
		baseLayerLsn:    storage.LSN(1),
		layerStatistics: &sync.Map{},
	})

	// Counter increase
	wg := sync.WaitGroup{}
	for i := 0; i < len(lowerDirs); i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			require.NoError(t, ovlMgr.TrackUsage(repoRelativePath, lower[i], 1))

		}(i)
	}
	wg.Wait()

	// If we have len(lowerDirs) is 4, the counter is
	// base:4, layer1:3, layer2:2, layer1:1
	v, ok := ovlMgr.states.Load(repoRelativePath)
	require.True(t, ok)
	state := v.(*RepoSnapshotState)
	for i := 0; i < len(lowerDirs); i++ {
		v, ok = state.layerStatistics.Load(lowerDirs[i])
		require.True(t, ok)
		info := v.(*layerInfo)
		require.Equal(t, int32(i+1), info.cnt.Load())
	}

	// Counter decrease
	wg = sync.WaitGroup{}
	for i := 0; i < len(lowerDirs); i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			require.NoError(t, ovlMgr.TrackUsage(repoRelativePath, lower[i], -1))

		}(i)
	}
	wg.Wait()
	v, ok = ovlMgr.states.Load(repoRelativePath)
	require.True(t, ok)
	state = v.(*RepoSnapshotState)
	for i := 0; i < len(lowerDirs); i++ {
		v, ok = state.layerStatistics.Load(lowerDirs[i])
		require.True(t, ok)
		info := v.(*layerInfo)
		require.Equal(t, int32(0), info.cnt.Load())
	}
}

func TestStackedOvlManager_Cleanup_HasPreviousBase(t *testing.T) {
	previousBaseLayerLSN := 1
	sealedLayerNumber := 3

	// current base has moved, so the previouse base should be removed too
	currentBaseLayerLSN := previousBaseLayerLSN + sealedLayerNumber + 1
	cfg := testcfg.Build(t)
	logger := testhelper.NewLogger(t)
	workingDir := testhelper.TempDir(t)
	storageRoot := cfg.Storages[0].Path
	ovlMgr := StackedOvlManager{
		logger:        logger,
		workingDir:    workingDir,
		storageRoot:   storageRoot,
		lowerDirLimit: 50,
		states:        &sync.Map{},
	}
	repoRelativePath := "@hashed/14/86/14863228a.git"
	statistics := sync.Map{}
	previousBase := filepath.Join(workingDir, repoRelativePath, "base-"+storage.LSN(previousBaseLayerLSN).String())
	require.NoError(t, os.MkdirAll(previousBase, 0755))
	counter := atomic.Int32{}
	counter.Store(0)
	pending := atomic.Bool{}
	pending.Store(false)
	statistics.Store(previousBase, &layerInfo{cnt: &counter, pending: &pending})
	sealedLayers := make([]string, sealedLayerNumber)
	for i, lsn := 0, previousBaseLayerLSN; i < sealedLayerNumber; i++ {
		lsn++
		sealedLayers[i] = filepath.Join(workingDir, repoRelativePath, storage.LSN(lsn).String(), "sealed")
		require.NoError(t, os.MkdirAll(sealedLayers[i], 0755))

		counter := atomic.Int32{}
		counter.Store(0)
		pending := atomic.Bool{}
		pending.Store(false)
		statistics.Store(sealedLayers[i], &layerInfo{cnt: &counter, pending: &pending})
	}

	ovlMgr.states.Store(repoRelativePath, &RepoSnapshotState{
		logger:          logger,
		lock:            &sync.RWMutex{},
		activeBase:      filepath.Join(workingDir, repoRelativePath, "base-"+storage.LSN(currentBaseLayerLSN).String()),
		baseLayerLsn:    storage.LSN(currentBaseLayerLSN),
		layerStatistics: &statistics,
		cleanupLock:     &sync.Mutex{},
	})

	require.NoError(t, ovlMgr.Cleanup(repoRelativePath))
	for i := 0; i < len(sealedLayers); i++ {
		require.NoDirExists(t, sealedLayers[i])
	}
	require.NoDirExists(t, previousBase)

}

func TestStackedOvlManager_Cleanup_HasPreviousBase_CounterNotZero(t *testing.T) {
	previousBaseLayerLSN := 1
	sealedLayerNumber := 3

	// current base has moved, so the previouse base should be removed too
	currentBaseLayerLSN := previousBaseLayerLSN + sealedLayerNumber + 1
	cfg := testcfg.Build(t)
	logger := testhelper.NewLogger(t)
	workingDir := testhelper.TempDir(t)
	storageRoot := cfg.Storages[0].Path
	ovlMgr := StackedOvlManager{
		logger:        logger,
		workingDir:    workingDir,
		storageRoot:   storageRoot,
		lowerDirLimit: 50,
		states:        &sync.Map{},
	}
	repoRelativePath := "@hashed/14/86/14863228a.git"
	statistics := sync.Map{}
	previousBase := filepath.Join(workingDir, repoRelativePath, "base-"+storage.LSN(previousBaseLayerLSN).String())
	require.NoError(t, os.MkdirAll(previousBase, 0755))
	counter := atomic.Int32{}
	counter.Store(4)
	pending := atomic.Bool{}
	pending.Store(false)
	statistics.Store(previousBase, &layerInfo{cnt: &counter, pending: &pending})
	sealedLayers := make([]string, sealedLayerNumber)
	for i, lsn := 0, previousBaseLayerLSN; i < sealedLayerNumber; i++ {
		lsn++
		sealedLayers[i] = filepath.Join(workingDir, repoRelativePath, storage.LSN(lsn).String(), "sealed")
		require.NoError(t, os.MkdirAll(sealedLayers[i], 0755))

		counter := atomic.Int32{}
		counter.Store(int32(i + 2)) // let reference counter not zero
		pending := atomic.Bool{}
		pending.Store(false)
		statistics.Store(sealedLayers[i], &layerInfo{cnt: &counter, pending: &pending})
	}

	ovlMgr.states.Store(repoRelativePath, &RepoSnapshotState{
		logger:          logger,
		lock:            &sync.RWMutex{},
		activeBase:      filepath.Join(workingDir, repoRelativePath, "base-"+storage.LSN(currentBaseLayerLSN).String()),
		baseLayerLsn:    storage.LSN(currentBaseLayerLSN),
		layerStatistics: &statistics,
		cleanupLock:     &sync.Mutex{},
	})

	require.NoError(t, ovlMgr.Cleanup(repoRelativePath))
	for i := 0; i < len(sealedLayers); i++ {
		require.DirExists(t, sealedLayers[i])
	}
	require.DirExists(t, previousBase)

}

func TestStackedOvlManager_Cleanup_NoNewBase(t *testing.T) {
	currentBaseLayerLSN := 1
	sealedLayerNumber := 3

	cfg := testcfg.Build(t)
	logger := testhelper.NewLogger(t)
	workingDir := testhelper.TempDir(t)
	storageRoot := cfg.Storages[0].Path
	ovlMgr := StackedOvlManager{
		logger:        logger,
		workingDir:    workingDir,
		storageRoot:   storageRoot,
		lowerDirLimit: 50,
		states:        &sync.Map{},
	}
	repoRelativePath := "@hashed/14/86/14863228a.git"
	statistics := sync.Map{}
	currentBase := filepath.Join(workingDir, repoRelativePath, "base-"+storage.LSN(currentBaseLayerLSN).String())
	require.NoError(t, os.MkdirAll(currentBase, 0755))
	counter := atomic.Int32{}
	counter.Store(0)
	statistics.Store(currentBase, &counter)
	sealedLayers := make([]string, sealedLayerNumber)
	for i, lsn := 0, currentBaseLayerLSN; i < sealedLayerNumber; i++ {
		lsn++
		sealedLayers[i] = filepath.Join(workingDir, repoRelativePath, storage.LSN(lsn).String(), "sealed")
		require.NoError(t, os.MkdirAll(sealedLayers[i], 0755))

		counter := atomic.Int32{}
		counter.Store(0)
		statistics.Store(sealedLayers[i], &counter)
	}

	ovlMgr.states.Store(repoRelativePath, &RepoSnapshotState{
		logger:          logger,
		lock:            &sync.RWMutex{},
		activeBase:      currentBase,
		baseLayerLsn:    storage.LSN(currentBaseLayerLSN),
		layerStatistics: &statistics,
		cleanupLock:     &sync.Mutex{},
	})

	require.NoError(t, ovlMgr.Cleanup(repoRelativePath))

	// Because we don't have new base, all the sealed layers should still exist
	for i := 0; i < len(sealedLayers); i++ {
		require.DirExists(t, sealedLayers[i])
	}
	require.DirExists(t, currentBase)

}
