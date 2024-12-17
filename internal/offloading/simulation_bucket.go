package offloading

import (
	"context"
	"errors"
	"gocloud.dev/blob"
	"io"
	"sync"

	"time"
)

// Mock bucket drive based on fileblob,
// We intercepet upload, download and delete operations with delay and error

var (
	SimulationErrorUploadCanceled   = errors.New("upload canceled")
	SimulationErrorDownloadCanceled = errors.New("download canceled")
)

type SimulationBucket struct {
	SimulationOn bool
	Simulation   map[string][]Simulation
	retryStat    map[string]int
	mu           sync.Mutex
	*blob.Bucket
}

type Simulation struct {

	// each element is the N-th retry's simulated duration
	Delay time.Duration
	Err   error
}

// Client use this https://github.com/google/go-cloud/blob/9e81e8d4f2a83fc70eb74643da0485273ab2480d/blob/blob.go#L688
// to create a mock bucket

func NewSimulationBucket(bucket *blob.Bucket, simulationOn bool, simulation map[string][]Simulation) (Bucket, error) {
	//b, err := fileblob.OpenBucket(dir, nil)
	//if err != nil {
	//	return nil, err
	//}
	m := &SimulationBucket{
		Simulation:   simulation,
		Bucket:       bucket,
		SimulationOn: simulationOn,
		retryStat:    make(map[string]int),
		mu:           sync.Mutex{},
	}
	return m, nil
}

func (r *SimulationBucket) Download(ctx context.Context, key string, writer io.Writer, opts *blob.ReaderOptions) error {
	simulation, found := r.Simulation[key]
	if !r.SimulationOn || !found {
		return r.Bucket.Download(ctx, key, writer, opts)
	}

	r.mu.Lock()
	retryIndex, found := r.retryStat[key]
	if found {
		r.retryStat[key] = r.retryStat[key] + 1
	} else {
		r.retryStat[key] = 1
	}
	thisSimulation := simulation[retryIndex]
	timer := time.NewTimer(thisSimulation.Delay)
	r.mu.Unlock()

	select {
	case <-ctx.Done():
		return SimulationErrorDownloadCanceled
	case <-timer.C:
		if thisSimulation.Err != nil {
			return thisSimulation.Err
		}
		return r.Bucket.Download(ctx, key, writer, opts)
	}

}

func (r *SimulationBucket) Upload(ctx context.Context, key string, reader io.Reader, opts *blob.WriterOptions) error {
	simulation, found := r.Simulation[key]
	if !r.SimulationOn || !found {
		return r.Bucket.Upload(ctx, key, reader, opts)
	}

	r.mu.Lock()
	retryIndex, found := r.retryStat[key]
	if found {
		r.retryStat[key] = r.retryStat[key] + 1
	} else {
		r.retryStat[key] = 1
	}
	thisSimulation := simulation[retryIndex]
	timer := time.NewTimer(thisSimulation.Delay)
	r.mu.Unlock()

	select {
	case <-ctx.Done():
		return SimulationErrorUploadCanceled
	case <-timer.C:
		if thisSimulation.Err != nil {
			return thisSimulation.Err
		}
		return r.Bucket.Upload(ctx, key, reader, opts)
	}

}
