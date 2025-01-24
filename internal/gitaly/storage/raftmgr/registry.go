package raftmgr

import (
	"sync"

	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
	"golang.org/x/exp/maps"
)

// EventID uniquely identifies an event in the registry.
type EventID uint64

// Waiter holds the information required to wait for an event to be committed.
type Waiter struct {
	ID  EventID
	LSN storage.LSN
	C   chan struct{}
	Err error
}

// Registry manages events and their associated waiters, enabling the registration
// and removal of waiters upon event commitment.
type Registry struct {
	mu          sync.Mutex
	nextEventID EventID
	waiters     map[EventID]*Waiter
}

// NewRegistry initializes and returns a new instance of Registry.
func NewRegistry() *Registry {
	return &Registry{
		waiters: make(map[EventID]*Waiter),
	}
}

// Register creates a new Waiter for an upcoming event and returns it.
// It must be called whenever an event is proposed, with the event ID embedded
// in the corresponding Raft message.
func (r *Registry) Register() *Waiter {
	r.mu.Lock()
	defer r.mu.Unlock()

	r.nextEventID++
	waiter := &Waiter{
		ID: r.nextEventID,
		C:  make(chan struct{}),
	}
	r.waiters[r.nextEventID] = waiter

	return waiter
}

// AssignLSN assigns LSN to an event. LSN of an event is used to unlock obsolete proposals if Raft detects duplicated
// LSNs but with higher term.
func (r *Registry) AssignLSN(id EventID, lsn storage.LSN) {
	r.mu.Lock()
	defer r.mu.Unlock()

	waiter, exists := r.waiters[id]
	if !exists {
		return
	}
	waiter.LSN = lsn
}

// UntrackSince untracks all events having LSNs greater than or equal to the input LSN.
func (r *Registry) UntrackSince(lsn storage.LSN, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	var toRemove []EventID
	for id, w := range r.waiters {
		if w.LSN >= lsn {
			toRemove = append(toRemove, id)
		}
	}
	for _, id := range toRemove {
		close(r.waiters[id].C)
		r.waiters[id].Err = err
		delete(r.waiters, id)
	}
}

// UntrackAll untracks all events.
func (r *Registry) UntrackAll(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	for _, w := range r.waiters {
		close(w.C)
		w.Err = err
	}
	maps.Clear(r.waiters)
}

// Untrack closes the channel associated with a given EventID and removes the waiter from the registry once the event is
// committed. This function returns if the registry is still tracking the event.
func (r *Registry) Untrack(id EventID, err error) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	waiter, exists := r.waiters[id]
	if !exists {
		return false
	}

	// Close the channel to notify any goroutines waiting on this event.
	close(waiter.C)
	waiter.Err = err
	delete(r.waiters, id)
	return true
}
