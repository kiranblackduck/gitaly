package gossip

import (
	"context"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/hashicorp/memberlist"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"gitlab.com/gitlab-org/gitaly/v18/internal/testhelper"
)

func TestNewMemberlistManager(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)

	t.Run("with valid config", func(t *testing.T) {
		cfg := DefaultConfig(&Config{
			BindPort: 17946, // Use non-standard port for testing
		})

		manager, err := NewMemberlistManager(cfg, logger)
		require.NoError(t, err)
		require.NotNil(t, manager)
		assert.Equal(t, cfg, manager.config)
		assert.NotNil(t, manager.eventDelegate)
		assert.False(t, manager.IsAlive())
	})

	t.Run("with nil config", func(t *testing.T) {
		manager, err := NewMemberlistManager(nil, logger)
		require.Error(t, err)
		require.Nil(t, manager)
		assert.Contains(t, err.Error(), "gossip config cannot be nil")
	})

	t.Run("with invalid config", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "",
			BindPort:      0,
			AdvertiseAddr: "",
			AdvertisePort: 0,
		}

		manager, err := NewMemberlistManager(cfg, logger)
		require.Error(t, err)
		require.Nil(t, manager)
		assert.Contains(t, err.Error(), "invalid gossip config")
	})
}

func TestMemberlistManager_StartAndShutdown(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	ctx := context.Background()

	t.Run("successful start and shutdown", func(t *testing.T) {
		port := findAvailablePort(t)
		cfg := DefaultConfig(&Config{
			BindPort: port,
		})

		manager, err := NewMemberlistManager(cfg, logger)
		require.NoError(t, err)

		// Start the manager
		err = manager.Start(ctx)
		require.NoError(t, err)
		assert.True(t, manager.IsAlive())
		assert.NotNil(t, manager.GetLocalNode())

		// Verify we can get members
		members := manager.GetMembers()
		assert.NotNil(t, members)
		assert.GreaterOrEqual(t, len(members), 1, "should have at least the local node")

		// Verify initial cluster size is 1 (only local node)
		assert.Equal(t, 1, manager.NumMembers())

		// Verify health score
		healthScore := manager.GetHealthScore()
		assert.GreaterOrEqual(t, healthScore, 0, "health score should be non-negative")

		// Shutdown the manager
		err = manager.Shutdown(ctx)
		require.NoError(t, err)
		assert.False(t, manager.IsAlive())
	})

	t.Run("start already started manager", func(t *testing.T) {
		port := findAvailablePort(t)
		cfg := DefaultConfig(&Config{
			BindPort: port,
		})

		manager, err := NewMemberlistManager(cfg, logger)
		require.NoError(t, err)

		// Start once
		err = manager.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = manager.Shutdown(ctx)
		})

		// Try to start again
		err = manager.Start(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already started")
	})

	t.Run("shutdown before start", func(t *testing.T) {
		port := findAvailablePort(t)
		cfg := DefaultConfig(&Config{
			BindPort: port,
		})

		manager, err := NewMemberlistManager(cfg, logger)
		require.NoError(t, err)

		// Shutdown without starting
		err = manager.Shutdown(ctx)
		require.NoError(t, err)
		assert.False(t, manager.IsAlive())
	})

	t.Run("multiple shutdowns", func(t *testing.T) {
		port := findAvailablePort(t)
		cfg := DefaultConfig(&Config{
			BindPort: port,
		})

		manager, err := NewMemberlistManager(cfg, logger)
		require.NoError(t, err)

		err = manager.Start(ctx)
		require.NoError(t, err)

		// First shutdown
		err = manager.Shutdown(ctx)
		require.NoError(t, err)

		// Second shutdown should not error
		err = manager.Shutdown(ctx)
		require.NoError(t, err)
	})

	t.Run("start after shutdown", func(t *testing.T) {
		port := findAvailablePort(t)
		cfg := DefaultConfig(&Config{
			BindPort: port,
		})

		manager, err := NewMemberlistManager(cfg, logger)
		require.NoError(t, err)

		err = manager.Start(ctx)
		require.NoError(t, err)

		err = manager.Shutdown(ctx)
		require.NoError(t, err)

		// Try to start after shutdown
		err = manager.Start(ctx)
		require.Error(t, err)
		assert.Contains(t, err.Error(), "has been shut down")
	})
}

func TestMemberlistManager_JoinCluster(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	ctx := context.Background()

	t.Run("join with no seeds", func(t *testing.T) {
		port := findAvailablePort(t)
		cfg := DefaultConfig(&Config{
			BindPort: port,
			Seeds:    []string{}, // No seeds
		})

		manager, err := NewMemberlistManager(cfg, logger)
		require.NoError(t, err)

		// Should start successfully even without seeds
		err = manager.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = manager.Shutdown(ctx)
		})

		assert.True(t, manager.IsAlive())
		assert.Equal(t, 1, manager.NumMembers(), "should only have local node")
	})

	t.Run("join with invalid seeds", func(t *testing.T) {
		port := findAvailablePort(t)
		cfg := DefaultConfig(&Config{
			BindPort: port,
			Seeds:    []string{"invalid-host:9999"}, // Non-existent seed
		})

		manager, err := NewMemberlistManager(cfg, logger)
		require.NoError(t, err)

		// Should start successfully but log warning about failed join
		err = manager.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = manager.Shutdown(ctx)
		})

		assert.True(t, manager.IsAlive())
		// Should still work standalone
		assert.Equal(t, 1, manager.NumMembers())
	})

	t.Run("two nodes joining cluster", func(t *testing.T) {
		port1 := findAvailablePort(t)
		port2 := findAvailablePort(t)

		// Start first node
		cfg1 := DefaultConfig(&Config{
			BindPort: port1,
			Seeds:    []string{},
		})

		manager1, err := NewMemberlistManager(cfg1, logger)
		require.NoError(t, err)

		err = manager1.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = manager1.Shutdown(ctx)
		})

		// Start second node with first node as seed
		cfg2 := DefaultConfig(&Config{
			BindPort: port2,
			Seeds:    []string{fmt.Sprintf("127.0.0.1:%d", port1)},
		})

		manager2, err := NewMemberlistManager(cfg2, logger)
		require.NoError(t, err)

		err = manager2.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = manager2.Shutdown(ctx)
		})

		// Wait for gossip to propagate
		require.Eventually(t, func() bool {
			return manager1.NumMembers() == 2 && manager2.NumMembers() == 2
		}, 5*time.Second, 100*time.Millisecond, "both nodes should see each other")
	})
}

func TestMemberlistManager_WithMetrics(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	ctx := context.Background()

	t.Run("metrics are updated on events", func(t *testing.T) {
		port := findAvailablePort(t)

		// Create metrics
		metrics := &memberlistMetrics{
			clusterSize: prometheus.NewGauge(prometheus.GaugeOpts{
				Name: "test_cluster_size",
			}),
			nodeJoinTotal: prometheus.NewCounter(prometheus.CounterOpts{
				Name: "test_node_join_total",
			}),
			nodeLeaveTotal: prometheus.NewCounter(prometheus.CounterOpts{
				Name: "test_node_leave_total",
			}),
			healthScore: prometheus.NewGauge(prometheus.GaugeOpts{
				Name: "test_health_score",
			}),
		}

		cfg := DefaultConfig(&Config{
			BindPort: port,
		})

		manager, err := NewMemberlistManager(cfg, logger, WithMetrics(metrics))
		require.NoError(t, err)

		err = manager.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = manager.Shutdown(ctx)
		})

		// Wait for metrics to be initialized
		require.Eventually(t, func() bool {
			return testutil.ToFloat64(metrics.clusterSize) == 1
		}, 1*time.Second, 10*time.Millisecond)

		// Verify initial cluster size metric
		assert.Equal(t, float64(1), testutil.ToFloat64(metrics.clusterSize))

		// Verify health score is set (should be 0 for healthy node)
		healthScore := testutil.ToFloat64(metrics.healthScore)
		assert.GreaterOrEqual(t, healthScore, float64(0))
	})
}

func TestMemberlistManager_EventCallbacks(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	ctx := context.Background()

	t.Run("callbacks are invoked on join", func(t *testing.T) {
		port1 := findAvailablePort(t)
		port2 := findAvailablePort(t)

		// Start first node
		cfg1 := DefaultConfig(&Config{
			BindPort: port1,
		})

		manager1, err := NewMemberlistManager(cfg1, logger)
		require.NoError(t, err)

		// Register join callback
		joinCalled := make(chan string, 1)
		manager1.EventDelegate().SetOnNodeJoin(func(node *memberlist.Node) {
			select {
			case joinCalled <- node.Name:
			default:
			}
		})

		err = manager1.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = manager1.Shutdown(ctx)
		})

		// Start second node
		cfg2 := DefaultConfig(&Config{
			BindPort: port2,
			Seeds:    []string{fmt.Sprintf("127.0.0.1:%d", port1)},
		})

		manager2, err := NewMemberlistManager(cfg2, logger)
		require.NoError(t, err)

		err = manager2.Start(ctx)
		require.NoError(t, err)
		t.Cleanup(func() {
			_ = manager2.Shutdown(ctx)
		})

		// Wait for join callback
		select {
		case nodeName := <-joinCalled:
			assert.NotEmpty(t, nodeName, "join callback should receive node name")
		case <-time.After(5 * time.Second):
			t.Fatal("join callback was not invoked within timeout")
		}
	})
}

func TestMemberlistManager_GetMethods(t *testing.T) {
	t.Parallel()

	logger := testhelper.NewLogger(t)
	ctx := context.Background()

	port := findAvailablePort(t)
	cfg := DefaultConfig(&Config{
		BindPort: port,
	})

	manager, err := NewMemberlistManager(cfg, logger)
	require.NoError(t, err)

	// Before start
	assert.Nil(t, manager.GetLocalNode())
	assert.Nil(t, manager.GetMembers())
	assert.Equal(t, 0, manager.NumMembers())
	assert.Equal(t, -1, manager.GetHealthScore())

	// After start
	err = manager.Start(ctx)
	require.NoError(t, err)
	t.Cleanup(func() {
		_ = manager.Shutdown(ctx)
	})

	assert.NotNil(t, manager.GetLocalNode())
	assert.NotNil(t, manager.GetMembers())
	assert.Equal(t, 1, manager.NumMembers())
	assert.GreaterOrEqual(t, manager.GetHealthScore(), 0)
}

// findAvailablePort finds an available port for testing.
func findAvailablePort(t *testing.T) int {
	t.Helper()

	listener, err := net.Listen("tcp", "127.0.0.1:0")
	require.NoError(t, err)
	defer func() {
		_ = listener.Close()
	}()

	addr := listener.Addr().(*net.TCPAddr)
	return addr.Port
}
