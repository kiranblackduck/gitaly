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
	SimulationErrorDeleteCanceled   = errors.New("delete canceled")
	SimulationErrorListCanceled     = errors.New("list canceled")
)

type SimulationBucket struct {
	SimulationOn bool
	Simulation   map[string][]Simulation

	// We can intercept iterator
	ListOperationCtx           context.Context
	ListOperationErr           error
	ListCurrentSimulationRound int
	itSimulation               []Simulation

	retryStat map[string]int
	mu        sync.Mutex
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
	itSimulation := make([]Simulation, 0)
	for _, s := range simulation {
		itSimulation = append(itSimulation, s...)
	}
	m := &SimulationBucket{
		Simulation:                 simulation,
		Bucket:                     bucket,
		SimulationOn:               simulationOn,
		retryStat:                  make(map[string]int),
		mu:                         sync.Mutex{},
		ListCurrentSimulationRound: 0,
		itSimulation:               itSimulation,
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

func (r *SimulationBucket) Delete(ctx context.Context, key string) error {
	simulation, found := r.Simulation[key]
	if !r.SimulationOn || !found {
		return r.Bucket.Delete(ctx, key)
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
		return SimulationErrorDeleteCanceled
	case <-timer.C:
		if thisSimulation.Err != nil {
			return thisSimulation.Err
		}
		return r.Bucket.Delete(ctx, key)
	}

}

//func (r *SimulationBucket) List(opts *blob.ListOptions) *blob.ListIterator {
//
//	simulation, found := r.Simulation[opts.Prefix]
//	if !r.SimulationOn || !found {
//		return r.Bucket.List(opts)
//	}
//
//	r.mu.Lock()
//	retryIndex, found := r.retryStat[opts.Prefix]
//	if found {
//		r.retryStat[opts.Prefix] = r.retryStat[opts.Prefix] + 1
//	} else {
//		r.retryStat[opts.Prefix] = 1
//	}
//	thisSimulation := simulation[retryIndex]
//	timer := time.NewTimer(thisSimulation.Delay)
//	r.mu.Unlock()
//
//	select {
//	case <-r.ListOperationCtx.Done():
//		r.ListOperationErr = SimulationErrorListCanceled
//		return nil
//	case <-timer.C:
//		if thisSimulation.Err != nil {
//			r.ListOperationErr = thisSimulation.Err
//			return nil
//		}
//		return r.Bucket.List(opts)
//	}
//
//}

func (r *SimulationBucket) ListSimu(opts *blob.ListOptions) *ListIteratorWrapper {
	defer func() {
		r.ListCurrentSimulationRound++
	}()

	it := r.Bucket.List(opts)

	simulationOn := r.SimulationOn
	var currentSimulation Simulation
	if r.ListCurrentSimulationRound >= len(r.itSimulation) {
		simulationOn = false
		currentSimulation = Simulation{}
	} else {
		currentSimulation = r.itSimulation[r.ListCurrentSimulationRound]
	}

	return &ListIteratorWrapper{
		ListIterator: it,
		SimulationOn: simulationOn,
		Simulation:   currentSimulation,
	}
}

func (r *SimulationBucket) SetListContext(ctx context.Context) {
	r.ListOperationCtx = ctx
}

type ListIteratorWrapper struct {
	SimulationOn bool
	Simulation   Simulation
	*blob.ListIterator
}

func (r *ListIteratorWrapper) Next(ctx context.Context) (*blob.ListObject, error) {
	// Create a channel for signaling when each timer completes
	//done := make(chan err)
	if !r.SimulationOn {
		return r.ListIterator.Next(ctx)
	}

	timer := time.NewTimer(r.Simulation.Delay)
	select {
	case <-ctx.Done():
		return nil, SimulationErrorListCanceled
	case <-timer.C:
		if r.Simulation.Err != nil {
			return nil, r.Simulation.Err
		}
		return r.ListIterator.Next(ctx)
	}

	// Iterate over durations and start a goroutine for each timer
	//for i, d := range r.Simulation {
	//	go func(idx int, s Simulation) {
	//		// Wait for the time to pass
	//		<-time.After(s.Delay)
	//		r.ListIterator.Next(ctx)
	//	}(i, d)
	//}

	// Listen for the completion of each timer
	//for range durations {
	//	fmt.Println(<-done)
	//}
}
