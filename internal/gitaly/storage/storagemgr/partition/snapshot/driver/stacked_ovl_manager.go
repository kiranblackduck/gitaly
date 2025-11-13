package driver

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	logger "gitlab.com/gitlab-org/gitaly/v16/internal/log"
	"gitlab.com/gitlab-org/gitaly/v16/proto/go/gitalypb"
	"golang.org/x/sync/singleflight"
)

type layerInfo struct {
	cnt     *atomic.Int32
	pending *atomic.Bool
}

type RepoSnapshotState struct {
	logger logger.Logger
	// when update the state, we need to acquire this lock
	lock *sync.RWMutex

	// Dir of the active read-only base
	activeBase      string
	activeBaseError error
	// baseLayerLsn is the LSN number when creating the layer
	baseLayerLsn storage.LSN

	standbyBase    string
	standbyBaseLsn storage.LSN

	cleanupLock *sync.Mutex
	// layerStatistics hold the reference counter of a lower layer
	// key is the lower layer dir, value is an atomic int64 counter
	layerStatistics *sync.Map
}

type StackedOvlManager struct {
	logger        logger.Logger
	storageRoot   string
	workingDir    string
	lowerDirLimit int

	// sf is the singleFight group where we can use to control
	// the creation of base layer or base layer take over
	sf singleflight.Group

	// states is the cache to store the state of the stacked ovl state of
	// each repo. Key is repo relative path, value is the pointer to state
	states *sync.Map
}

func NewStackedOvlManager(logger logger.Logger, storageRoot, workingDir string) *StackedOvlManager {
	return &StackedOvlManager{
		logger:        logger,
		storageRoot:   storageRoot,
		workingDir:    workingDir,
		lowerDirLimit: 50,
		states:        &sync.Map{},
	}
}

// Layers return the path to baselayer and paths to sealed layers
// the caller can use them to get the lower dirs of the overlayfs mounting
func (s *StackedOvlManager) Layers(ctx context.Context, originalDirectory, repoRelativePath string, currentLSN storage.LSN) (baseLayer string, sealedLayers []string, err error) {
	// get state from states
	v, _ := s.states.LoadOrStore(repoRelativePath, &RepoSnapshotState{
		logger:          s.logger,
		lock:            &sync.RWMutex{},
		cleanupLock:     &sync.Mutex{},
		layerStatistics: &sync.Map{},
	})
	ovlState := v.(*RepoSnapshotState)

	ovlState.lock.RLock()
	currentBase := ovlState.activeBase
	ovlState.lock.RUnlock()
	if currentBase != "" {
		if _, err := os.Stat(currentBase); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if ovlState.lock.TryLock() {
					ovlState.activeBase = ""
					ovlState.baseLayerLsn = storage.LSN(0)
					ovlState.lock.Unlock()
				}
			} else {
				return "", nil, fmt.Errorf("stat %s: %w", originalDirectory, err)
			}
		}
	}

	ovlState.lock.RLock()
	base := ovlState.activeBase
	baseLayerLSN := ovlState.baseLayerLsn
	ovlState.lock.RUnlock()

	if base != "" {
		// get sealed layer
		// counter base layer number
		sealedLayers, err = getSealedLayers(s.workingDir, repoRelativePath, baseLayerLSN)
		if err != nil {
			return "", nil, fmt.Errorf("get sealed layer: %w", err)
		}
	}

	if base == "" {
		// no base layer means this the base layer is not created yet, we use
		// single file to create it.
		// Since this the very first run to create base, we should not have any sealed layers
		sfKey := repoRelativePath + "-createBase"
		sfVal, sfErr, _ := s.sf.Do(sfKey, func() (interface{}, error) {
			// Check again inside the singleflight to avoid redundant work
			ovlState.lock.RLock()
			if ovlState.activeBase != "" {
				oldBase := ovlState.activeBase
				ovlState.lock.RUnlock()
				return oldBase, nil
			}
			ovlState.lock.RUnlock()

			layerName := fmt.Sprintf("base-%s", currentLSN.String())
			baseLayerDir := filepath.Join(s.workingDir, repoRelativePath, layerName)
			if err := createReadOnlyBase(originalDirectory, baseLayerDir, true); err != nil {
				if errors.Is(err, os.ErrExist) {
					return baseLayerDir, nil
				}
				return nil, fmt.Errorf("single flight createReadOnlyBase %w", err)
			}

			// Even though singleflight prevents duplicate creation,
			// we still need the lock to protect concurrent readers of ovlState fields.
			ovlState.lock.Lock()
			ovlState.activeBase = baseLayerDir
			ovlState.baseLayerLsn = currentLSN
			//ovlState.standbyBase = baseLayers[1]
			//ovlState.standbyBaseLsn = currentLSN
			ovlState.lock.Unlock()

			return baseLayerDir, nil
		})
		if sfErr != nil {
			return "", []string{}, sfErr
		}
		if sfVal == nil {
			return "", []string{}, fmt.Errorf("baseLayerDir is nil, singlefile excution err")
		}
		baseLayer = sfVal.(string)
	} else if len(sealedLayers) > s.lowerDirLimit {
		// Stop and wait implementation: create a new baseLayer from original repo
		// Other txn will wait for this to finish
		sfKey := repoRelativePath + "-resetBase"
		sfVal, sfErr, _ := s.sf.Do(sfKey, func() (res interface{}, resErr error) {
			// Check again inside the singleflight to avoid redundant work
			layerName := fmt.Sprintf("base-%s", currentLSN.String())
			baseLayerDir := filepath.Join(s.workingDir, repoRelativePath, layerName)
			// Check again inside the singleflight to avoid redundant work
			ovlState.lock.RLock()
			if ovlState.activeBase == baseLayerDir {
				ovlState.lock.RUnlock()
				return ovlState.activeBase, nil
			}
			ovlState.lock.RUnlock()
			if err := createReadOnlyBase(originalDirectory, baseLayerDir, true); err != nil {
				if errors.Is(err, os.ErrExist) {
					return baseLayerDir, nil
				}
				return nil, fmt.Errorf("single flight createReadOnlyBase %w", err)
			}

			// Even though singleflight prevents duplicate creation,
			// we still need the lock to protect concurrent readers of ovlState fields.
			ovlState.lock.Lock()
			ovlState.activeBase = baseLayerDir
			ovlState.baseLayerLsn = currentLSN
			ovlState.lock.Unlock()
			return baseLayerDir, nil
		})
		if sfErr != nil {
			return "", []string{}, sfErr
		}
		if sfVal == nil {
			return "", []string{}, fmt.Errorf("baseLayerDir is nil, singlefile excution err")
		}
		baseLayer = sfVal.(string)
		sealedLayers, err = getSealedLayers(s.workingDir, repoRelativePath, currentLSN)
		if err != nil {
			return "", nil, fmt.Errorf("recalculate sealed layer: %w", err)
		}

	} else {
		baseLayer = base
	}

	return baseLayer, sealedLayers, nil
}

// Run apply WAL to the coresponding standby baselayer; make sure then takeover happens the new
// standby layer wal can catch the WAL log
func (s *StackedOvlManager) Run(ctx context.Context) error {

	//s.states.Range(func(k, v interface{}) bool {
	//	relativePath := k.(string)
	//	state := v.(*RepoSnapshotState)
	//	lsn := state.standbyBaseLsn
	//	walEntryDir := filepath.Join(s.workingDir, "wal")
	//	logEntryPath := filepath.Join(walEntryDir, lsn.String())
	//	manifest, err := wal.ReadManifest(wal.ManifestPath(logEntryPath))
	//	if err != nil {
	//		return false
	//	}
	//	if err := applyOperations(ctx, safe.NewSyncer().Sync, state.standbyBase, walEntryDir, manifest.GetOperations()); err != nil {
	//		return fmt.Errorf("apply operations: %w", err)
	//	}
	//})

	return nil
}

func (s *StackedOvlManager) Cleanup(relativePath string) error {
	v, ok := s.states.Load(relativePath)
	if !ok {
		return fmt.Errorf("no ovl state: %s", relativePath)
	}
	state := v.(*RepoSnapshotState)
	// Read baseLayerLsn under lock ONCE
	state.lock.RLock()
	currentBaseLsn := state.baseLayerLsn
	state.lock.RUnlock()
	var retErr error
	state.layerStatistics.Range(func(key, value interface{}) bool {
		layerDir := key.(string)

		// deletionHandle for sealed layer (a/b/c/0001/sealed), handle is a/b/c/0001
		// for base layer (a/b/c/base-0001), it is a/b/c/base-0001
		deletionHandle := layerDir
		var lsn string
		if filepath.Base(layerDir) == "sealed" {
			lsn = filepath.Base(filepath.Dir(layerDir))
			deletionHandle = filepath.Dir(layerDir)
		} else {
			// base layer: "base-<lsn>"
			baseLayer := strings.Split(filepath.Base(layerDir), "-")
			if len(baseLayer) != 2 {
				retErr = fmt.Errorf("malformed base layer: %s", layerDir)
				return false
			}
			lsn = baseLayer[1]
		}
		layerLSN, err := storage.ParseLSN(lsn)
		if err != nil {
			retErr = err
			return false
		}
		if currentBaseLsn <= layerLSN {
			// layer can be used by current activeBase
			return false
		}

		info := value.(*layerInfo)
		if info.cnt.Load() != 0 {
			return true // skip
		}
		// try to mark pending under cleanupLock to avoid races with concurrent cleaners
		state.cleanupLock.Lock()
		if !info.pending.CompareAndSwap(false, true) {
			// someone else pending
			state.cleanupLock.Unlock()
			return true
		}
		// remove from map to prevent new creators
		state.layerStatistics.Delete(layerDir)
		state.cleanupLock.Unlock()

		// now delete without holding cleanupLock
		if err := os.RemoveAll(deletionHandle); err != nil {
			// on failure, reinsert the layerInfo and clear pending
			info.pending.Store(false)
			state.layerStatistics.Store(layerDir, info)
			retErr = err
			return false
		}

		return true
	})

	if retErr != nil {
		return fmt.Errorf("cleanup: %w", retErr)
	}
	return nil
}

func (s *StackedOvlManager) Stop() {

}

// TrackUsage record the usage of lower dirs. When a snapshot is created, all its lower dirs
// usage should +1; when a snapshot is closed, usage should -1. Based on the usage counter
// we will know if a sealed dir can be removed or a base dir be switched to standby mode
func (s *StackedOvlManager) TrackUsage(relativePath string, lowerDirs string, delta int32) error {

	if relativePath == "" || lowerDirs == "" {
		return fmt.Errorf("track usage relativePath or lowerDirs is empty")
	}

	v, ok := s.states.Load(relativePath)
	if !ok {
		return fmt.Errorf("no ovl state: %s", relativePath)
	}
	state := v.(*RepoSnapshotState)
	layers := strings.Split(lowerDirs, ":")
	for _, layer := range layers {
		if layer == "" {
			continue
		}
		v, _ := state.layerStatistics.LoadOrStore(layer, &layerInfo{cnt: &atomic.Int32{}, pending: &atomic.Bool{}})
		info := v.(*layerInfo)
		if info.pending.Load() {
			return fmt.Errorf("layer %s pending deletion", layer)
		}
		if delta < 0 {
			// For decrement, validate we don't go negative
			newValue := info.cnt.Add(delta)
			if newValue < 0 {
				// Went negative this shouldn't happen!
				info.cnt.Add(-delta) // Restore
				s.logger.WithError(fmt.Errorf("counter went negative")).
					WithField("layer", layer).
					WithField("delta", delta).
					WithField("newValue", newValue).
					Error("usage tracking error")
				return fmt.Errorf("counter would go negative for layer %s", layer)
			}
		} else {
			info.cnt.Add(delta)
		}
	}
	return nil
}

func createReadOnlyBase(originalDirectory, readOnlyBase string, withRename bool) error {

	if _, err := os.Stat(readOnlyBase); err == nil {
		return os.ErrExist
	}

	stagingDir := readOnlyBase
	if withRename {
		stagingDir = readOnlyBase + ".tmp-" + strconv.FormatInt(time.Now().UnixNano(), 10)
	}

	if err := os.MkdirAll(stagingDir, 0755); err != nil {
		return fmt.Errorf("create read only base dir: %w", err)
	}
	defer func() {
		if withRename {
			_ = os.RemoveAll(stagingDir)
		}
	}()
	if err := filepath.Walk(originalDirectory, func(oldPath string, info fs.FileInfo, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && oldPath == originalDirectory {
				// The directory being snapshotted does not exist. This is fine as the transaction
				// may be about to create it.
				return nil
			}
			return err
		}
		relativePath, err := filepath.Rel(originalDirectory, oldPath)
		if err != nil {
			return fmt.Errorf("rel: %w", err)
		}
		newPath := filepath.Join(stagingDir, relativePath)
		if info.IsDir() {
			if err := os.Mkdir(newPath, info.Mode().Perm()); err != nil {
				if !os.IsExist(err) {
					return fmt.Errorf("create dir: %w", err)
				}
			}
		} else if info.Mode().IsRegular() {
			if err := os.Link(oldPath, newPath); err != nil {
				return fmt.Errorf("link file: %w", err)
			}
		} else {
			return fmt.Errorf("unsupported file mode: %q", info.Mode())
		}
		return nil
	}); err != nil {
		return fmt.Errorf("walk: %w", err)
	}

	if withRename {
		if err := os.Rename(stagingDir, readOnlyBase); err != nil {
			if errors.Is(err, fs.ErrExist) {
				// someone else created it; ok
				_ = os.RemoveAll(stagingDir)
				return os.ErrExist
			}
			return fmt.Errorf("rename tmp->base: %w", err)
		}
	}

	return nil
}

func getSealedLayers(workingDir, repoRelativePath string, baseLsn storage.LSN) ([]string, error) {
	layerDir := filepath.Join(workingDir, repoRelativePath)
	layers, err := os.ReadDir(layerDir)
	var sealedLayers []string
	if err != nil {
		return nil, fmt.Errorf("read layer dir: %w", err)
	}
	for _, layer := range layers {
		if strings.HasPrefix(layer.Name(), "base") {
			continue
		}
		sealedLayerLSN, err := storage.ParseLSN(layer.Name())
		if err != nil {
			return nil, fmt.Errorf("parse sealed layer LSN: %w", err)
		}
		if sealedLayerLSN <= baseLsn {
			continue
		}
		// There are two possible optimization here:
		// 1. we don't need to scan all dirs over and over again, remember last scanned sealed
		// 2. in theory, if Nth dir is pending, all the dir after N should be pending too
		// because LSN is applied one by one in order
		sealedLayer := filepath.Join(layerDir, layer.Name(), "sealed")
		if _, err := os.Stat(sealedLayer); err == nil {
			sealedLayers = append(sealedLayers, sealedLayer)
		} else if errors.Is(err, os.ErrNotExist) {
			break
		} else {
			return nil, fmt.Errorf("scan sealed layer %s: %w", layer.Name(), err)
		}
	}
	return sealedLayers, nil
}

// applyOperations is basical a duplication of transaction manager applyOperations. We use it to apply operations
// on standby base
//
// applies the operations from the log entry to the storage.
//
// ErrExists is ignored when creating directories and hard links. They could have been created
// during an earlier interrupted attempt to apply the log entry. Similarly ErrNotExist is ignored
// when removing directory entries. We can be stricter once log entry application becomes atomic
// through https://gitlab.com/gitlab-org/gitaly/-/issues/5765.
func applyOperations(ctx context.Context, sync func(context.Context, string) error, storageRoot, walEntryDirectory string, operations []*gitalypb.LogEntry_Operation) error {
	// dirtyDirectories holds all directories that have been dirtied by the operations.
	// As files have already been synced to the disk when the log entry was written, we
	// only need to sync the operations on directories.
	dirtyDirectories := map[string]struct{}{}
	for _, wrappedOp := range operations {
		switch wrapper := wrappedOp.GetOperation().(type) {
		case *gitalypb.LogEntry_Operation_CreateHardLink_:
			op := wrapper.CreateHardLink

			basePath := walEntryDirectory
			if op.GetSourceInStorage() {
				basePath = storageRoot
			}

			destinationPath := string(op.GetDestinationPath())

			if err := os.Link(
				filepath.Join(basePath, string(op.GetSourcePath())),
				filepath.Join(storageRoot, destinationPath),
			); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("link: %w", err)
			}

			// Sync the parent directory of the newly created directory entry.
			dirtyDirectories[filepath.Dir(destinationPath)] = struct{}{}
		case *gitalypb.LogEntry_Operation_CreateDirectory_:
			op := wrapper.CreateDirectory

			path := string(op.GetPath())
			if err := os.Mkdir(filepath.Join(storageRoot, path), fs.FileMode(op.GetMode())); err != nil && !errors.Is(err, fs.ErrExist) {
				return fmt.Errorf("mkdir: %w", err)
			}

			// Sync the newly created directory itself.
			dirtyDirectories[path] = struct{}{}
			// Sync the parent directory where the new directory's directory entry was created.
			dirtyDirectories[filepath.Dir(path)] = struct{}{}
		case *gitalypb.LogEntry_Operation_RemoveDirectoryEntry_:
			op := wrapper.RemoveDirectoryEntry

			path := string(op.GetPath())
			if err := os.Remove(filepath.Join(storageRoot, path)); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("remove: %w", err)
			}

			// Remove the dirty marker from the removed directory entry if it exists. There's
			// no need to sync it anymore as it doesn't exist.
			delete(dirtyDirectories, path)
			// Sync the parent directory where directory entry was removed from.
			dirtyDirectories[filepath.Dir(path)] = struct{}{}
		case *gitalypb.LogEntry_Operation_SetKey_:
			return nil
		case *gitalypb.LogEntry_Operation_DeleteKey_:
			return nil
		default:
			return fmt.Errorf("unhandled operation type: %T", wrappedOp)
		}
	}

	// Sync all the dirty directories.
	for relativePath := range dirtyDirectories {
		if err := sync(ctx, filepath.Join(storageRoot, relativePath)); err != nil {
			return fmt.Errorf("sync: %w", err)
		}
	}

	return nil
}
