package gossip

import (
	"net"
	"sync"
	"testing"

	"github.com/hashicorp/memberlist"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
)

func TestEventDelegate_NotifyJoin(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	delegate := NewEventDelegate(logger)

	// Create a test node
	node := &memberlist.Node{
		Name: "test-node",
		Addr: net.ParseIP("192.168.1.1"),
		Port: 7946,
	}

	// Test without callback
	require.NotPanics(t, func() {
		delegate.NotifyJoin(node)
	})

	// Test with callback
	var called bool
	var calledNode *memberlist.Node
	var mu sync.Mutex

	delegate.SetOnNodeJoin(func(n *memberlist.Node) {
		mu.Lock()
		defer mu.Unlock()
		called = true
		calledNode = n
	})

	delegate.NotifyJoin(node)

	mu.Lock()
	defer mu.Unlock()
	assert.True(t, called, "callback should have been invoked")
	assert.Equal(t, node, calledNode, "callback should receive the correct node")
}

func TestEventDelegate_NotifyLeave(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	delegate := NewEventDelegate(logger)

	node := &memberlist.Node{
		Name: "leaving-node",
		Addr: net.ParseIP("192.168.1.2"),
		Port: 7946,
	}

	// Test without callback
	require.NotPanics(t, func() {
		delegate.NotifyLeave(node)
	})

	// Test with callback
	var called bool
	var calledNode *memberlist.Node
	var mu sync.Mutex

	delegate.SetOnNodeLeave(func(n *memberlist.Node) {
		mu.Lock()
		defer mu.Unlock()
		called = true
		calledNode = n
	})

	delegate.NotifyLeave(node)

	mu.Lock()
	defer mu.Unlock()
	assert.True(t, called, "callback should have been invoked")
	assert.Equal(t, node, calledNode, "callback should receive the correct node")
}

func TestEventDelegate_NotifyUpdate(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	delegate := NewEventDelegate(logger)

	node := &memberlist.Node{
		Name: "updated-node",
		Addr: net.ParseIP("192.168.1.3"),
		Port: 7946,
		Meta: []byte("new-metadata"),
	}

	// Test without callback
	require.NotPanics(t, func() {
		delegate.NotifyUpdate(node)
	})

	// Test with callback
	var called bool
	var calledNode *memberlist.Node
	var mu sync.Mutex

	delegate.SetOnNodeUpdate(func(n *memberlist.Node) {
		mu.Lock()
		defer mu.Unlock()
		called = true
		calledNode = n
	})

	delegate.NotifyUpdate(node)

	mu.Lock()
	defer mu.Unlock()
	assert.True(t, called, "callback should have been invoked")
	assert.Equal(t, node, calledNode, "callback should receive the correct node")
}

func TestEventDelegate_ConcurrentCallbacks(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	delegate := NewEventDelegate(logger)

	node := &memberlist.Node{
		Name: "concurrent-node",
		Addr: net.ParseIP("192.168.1.4"),
		Port: 7946,
	}

	// Test concurrent callback registration and invocation
	var wg sync.WaitGroup
	iterations := 100

	wg.Add(iterations * 3) // 3 types of events

	// Concurrently set and call join callbacks
	for i := 0; i < iterations; i++ {
		go func() {
			defer wg.Done()
			delegate.SetOnNodeJoin(func(n *memberlist.Node) {})
			delegate.NotifyJoin(node)
		}()
	}

	// Concurrently set and call leave callbacks
	for i := 0; i < iterations; i++ {
		go func() {
			defer wg.Done()
			delegate.SetOnNodeLeave(func(n *memberlist.Node) {})
			delegate.NotifyLeave(node)
		}()
	}

	// Concurrently set and call update callbacks
	for i := 0; i < iterations; i++ {
		go func() {
			defer wg.Done()
			delegate.SetOnNodeUpdate(func(n *memberlist.Node) {})
			delegate.NotifyUpdate(node)
		}()
	}

	wg.Wait()
}

func TestEventDelegate_CallbackReplacement(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	delegate := NewEventDelegate(logger)

	node := &memberlist.Node{
		Name: "test-node",
		Addr: net.ParseIP("192.168.1.5"),
		Port: 7946,
	}

	// Set initial callback
	firstCalled := false
	delegate.SetOnNodeJoin(func(n *memberlist.Node) {
		firstCalled = true
	})

	// Replace with second callback
	secondCalled := false
	delegate.SetOnNodeJoin(func(n *memberlist.Node) {
		secondCalled = true
	})

	// Only the second callback should be called
	delegate.NotifyJoin(node)

	assert.False(t, firstCalled, "first callback should not be called after replacement")
	assert.True(t, secondCalled, "second callback should be called")
}

func TestEventDelegate_NilCallbacks(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	delegate := NewEventDelegate(logger)

	node := &memberlist.Node{
		Name: "test-node",
		Addr: net.ParseIP("192.168.1.6"),
		Port: 7946,
	}

	// Set callback then clear it
	called := false
	delegate.SetOnNodeJoin(func(n *memberlist.Node) {
		called = true
	})
	delegate.SetOnNodeJoin(nil)

	// Should not panic with nil callback
	require.NotPanics(t, func() {
		delegate.NotifyJoin(node)
	})

	assert.False(t, called, "cleared callback should not be invoked")
}
