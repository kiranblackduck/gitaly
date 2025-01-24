package raftmgr

import (
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v16/internal/gitaly/storage"
)

func TestRegistry_Untrack(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name           string
		action         func(*testing.T, *Registry) []*Waiter
		expectedEvents []EventID
	}{
		{
			name: "Register and Remove single event",
			action: func(t *testing.T, r *Registry) []*Waiter {
				waiter := r.Register()
				require.True(t, r.Untrack(waiter.ID, nil), "event should not be untracked beforehand")
				require.Nil(t, waiter.Err)

				return []*Waiter{waiter}
			},
			expectedEvents: []EventID{1},
		},
		{
			name: "Register multiple events and remove in order",
			action: func(t *testing.T, r *Registry) []*Waiter {
				w1 := r.Register()
				w2 := r.Register()
				require.True(t, r.Untrack(w1.ID, nil), "event should not be untracked beforehand")
				require.Nil(t, w1.Err)

				require.True(t, r.Untrack(w2.ID, nil), "event should not be untracked beforehand")
				require.Nil(t, w2.Err)

				return []*Waiter{w1, w2}
			},
			expectedEvents: []EventID{1, 2},
		},
		{
			name: "Register multiple events and remove out of order",
			action: func(t *testing.T, r *Registry) []*Waiter {
				w1 := r.Register()
				w2 := r.Register()
				require.True(t, r.Untrack(w2.ID, nil), "event should not be untracked beforehand") // Removing the second one first
				require.Nil(t, w2.Err)

				require.True(t, r.Untrack(w1.ID, nil), "event should not be untracked beforehand") // Then the first one
				require.Nil(t, w1.Err)

				return []*Waiter{w1, w2}
			},
			expectedEvents: []EventID{1, 2},
		},
		{
			name: "Remove non-existent event",
			action: func(t *testing.T, r *Registry) []*Waiter {
				require.False(t, r.Untrack(1234, nil), "event should not be tracked")

				c := make(chan struct{})
				close(c)
				return []*Waiter{{ID: 99999, C: c}} // Non-existent event
			},
			expectedEvents: []EventID{99999},
		},
		{
			name: "Untrack an event with error",
			action: func(t *testing.T, r *Registry) []*Waiter {
				waiter := r.Register()
				require.True(t, r.Untrack(waiter.ID, fmt.Errorf("single error")), "event should not be untracked beforehand")
				require.Equal(t, fmt.Errorf("single error"), waiter.Err)
				return []*Waiter{waiter}
			},
			expectedEvents: []EventID{1},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			registry := NewRegistry()
			waiters := tc.action(t, registry)

			for _, waiter := range waiters {
				select {
				case <-waiter.C:
					// Success, channel was closed
				case <-time.After(10 * time.Second):
					t.Fatalf("Expected channel for event %d to be closed", waiter.ID)
				}
				require.Contains(t, tc.expectedEvents, waiter.ID)
			}
		})
	}
}

func TestRegistry_AssignLSN(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()

	waiter1 := registry.Register()
	waiter2 := registry.Register()

	// Assign LSN to the registered waiters
	registry.AssignLSN(waiter1.ID, 10)
	registry.AssignLSN(waiter2.ID, 20)
	registry.AssignLSN(999, 99)

	// Verify that LSNs are assigned correctly
	require.Equal(t, storage.LSN(10), waiter1.LSN)
	require.Equal(t, storage.LSN(20), waiter2.LSN)
}

func TestRegistry_UntrackSince(t *testing.T) {
	t.Parallel()
	registry := NewRegistry()

	waiter1 := registry.Register()
	waiter2 := registry.Register()
	waiter3 := registry.Register()

	// Assign LSNs
	registry.AssignLSN(waiter1.ID, 10)
	registry.AssignLSN(waiter2.ID, 11)
	registry.AssignLSN(waiter3.ID, 12)

	// Call UntrackSince with threshold LSN
	registry.UntrackSince(11, fmt.Errorf("obsoleted log entry"))

	// Waiters with LSN > 10 should be obsoleted
	select {
	case <-waiter1.C:
		t.Fatalf("Expected channel for event %d to remain open", waiter1.ID)
	default:
		// Waiter1 should not be closed
	}
	select {
	case <-waiter2.C:
		// Expected behavior, channel closed
		require.Equal(t, fmt.Errorf("obsoleted log entry"), waiter2.Err)
	default:
		t.Fatalf("Expected channel for event %d to be closed", waiter2.ID)
	}

	select {
	case <-waiter3.C:
		// Expected behavior, channel closed
		require.Equal(t, fmt.Errorf("obsoleted log entry"), waiter3.Err)
	default:
		t.Fatalf("Expected channel for event %d to be closed", waiter3.ID)
	}

	// Waiter1 should still be tracked
	require.True(t, registry.Untrack(waiter1.ID, nil))
	// Waiter2 and Waiter3 should not be tracked anymore
	require.False(t, registry.Untrack(waiter2.ID, nil))
	require.False(t, registry.Untrack(waiter3.ID, nil))
}

func TestRegistry_UntrackAll(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name   string
		action func(*testing.T, *Registry) []*Waiter
	}{
		{
			name: "untrack empty registry",
			action: func(t *testing.T, r *Registry) []*Waiter {
				r.UntrackAll(nil)
				return nil
			},
		},
		{
			name: "untrack single waiter",
			action: func(t *testing.T, r *Registry) []*Waiter {
				waiter := r.Register()
				r.UntrackAll(nil)
				require.Nil(t, waiter.Err)
				return []*Waiter{waiter}
			},
		},
		{
			name: "untrack multiple waiters",
			action: func(t *testing.T, r *Registry) []*Waiter {
				w1 := r.Register()
				w2 := r.Register()
				w3 := r.Register()

				r.AssignLSN(w1.ID, 10)
				r.AssignLSN(w2.ID, 20)
				r.AssignLSN(w3.ID, 30)

				r.UntrackAll(fmt.Errorf("shutdown"))

				require.Equal(t, fmt.Errorf("shutdown"), w1.Err)
				require.Equal(t, fmt.Errorf("shutdown"), w2.Err)
				require.Equal(t, fmt.Errorf("shutdown"), w3.Err)

				return []*Waiter{w1, w2, w3}
			},
		},
		{
			name: "untrack with LSN assignments",
			action: func(t *testing.T, r *Registry) []*Waiter {
				waiters := []*Waiter{
					r.Register(),
					r.Register(),
					r.Register(),
				}

				r.AssignLSN(waiters[0].ID, 10)
				r.AssignLSN(waiters[1].ID, 20)
				r.AssignLSN(waiters[2].ID, 30)

				r.UntrackAll(nil)
				return waiters
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			registry := NewRegistry()
			waiters := tc.action(t, registry)

			// Verify waiters are closed
			for _, waiter := range waiters {
				select {
				case <-waiter.C:
					// Success, channel was closed
				case <-time.After(10 * time.Second):
					t.Fatalf("Expected channel for event %d to be closed", waiter.ID)
				}
			}

			// Verify registry is empty
			require.Empty(t, registry.waiters, "registry should be empty after UntrackAll")

			// Verify that untracking already untracked waiters returns false
			for _, w := range waiters {
				require.False(t, registry.Untrack(w.ID, nil),
					"untracking already untracked waiter should return false")
			}
		})
	}
}

func TestRegistry_ConcurrentAccess(t *testing.T) {
	t.Parallel()
	const numEvents = 100

	registry := NewRegistry()
	waiters := make(chan EventID, numEvents)
	var producerWg, consumerWg sync.WaitGroup

	// Register events concurrently
	for i := 0; i < 10; i++ {
		producerWg.Add(1)
		go func() {
			defer producerWg.Done()
			for i := 0; i < numEvents; i++ {
				waiters <- registry.Register().ID
			}
		}()
	}

	// Untrack events concurrently
	for i := 0; i < 10; i++ {
		consumerWg.Add(1)
		go func() {
			defer consumerWg.Done()
			for i := range waiters {
				assert.True(t, registry.Untrack(i, nil), "event should not be untracked beforehand")
			}
		}()
	}

	producerWg.Wait()
	close(waiters)
	consumerWg.Wait()

	require.Emptyf(t, registry.waiters, "waiter list must be empty")
}
