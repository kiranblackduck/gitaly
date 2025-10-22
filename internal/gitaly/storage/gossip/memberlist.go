package gossip

import (
	"context"
	"fmt"
	stdlog "log"
	"sync"
	"time"

	"github.com/hashicorp/memberlist"
	"github.com/prometheus/client_golang/prometheus"
	"gitlab.com/gitlab-org/gitaly/v18/internal/log"
)

// MemberlistManager manages the lifecycle of a memberlist instance for gossip protocol.
// It handles initialization, node joining, graceful shutdown, and provides event callbacks
// for cluster membership changes.
type MemberlistManager struct {
	config        *Config
	logger        log.Logger
	memberlist    *memberlist.Memberlist
	eventDelegate *EventDelegate

	// Lifecycle management
	mu       sync.RWMutex
	started  bool
	shutdown bool
	cancel   context.CancelFunc

	// Metrics
	metrics *memberlistMetrics
}

// memberlistMetrics holds Prometheus metrics for memberlist health.
type memberlistMetrics struct {
	clusterSize    prometheus.Gauge
	nodeJoinTotal  prometheus.Counter
	nodeLeaveTotal prometheus.Counter
	healthScore    prometheus.Gauge
}

// MemberlistManagerOption is a functional option for configuring MemberlistManager.
type MemberlistManagerOption func(*MemberlistManager)

// WithMetrics enables Prometheus metrics for the MemberlistManager.
func WithMetrics(metrics *memberlistMetrics) MemberlistManagerOption {
	return func(m *MemberlistManager) {
		m.metrics = metrics
	}
}

// NewMemberlistManager creates a new MemberlistManager with the given configuration.
// The manager is not started until Start() is called.
func NewMemberlistManager(cfg *Config, logger log.Logger, opts ...MemberlistManagerOption) (*MemberlistManager, error) {
	if cfg == nil {
		return nil, fmt.Errorf("gossip config cannot be nil")
	}

	// Validate the configuration
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("invalid gossip config: %w", err)
	}

	manager := &MemberlistManager{
		config:        cfg,
		logger:        logger.WithField("component", "gossip.memberlist_manager"),
		eventDelegate: NewEventDelegate(logger),
	}

	// Apply options
	for _, opt := range opts {
		opt(manager)
	}

	return manager, nil
}

// Start initializes the memberlist and attempts to join the cluster using configured seeds.
// This method is idempotent and will return an error if called multiple times.
func (m *MemberlistManager) Start(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.shutdown {
		return fmt.Errorf("memberlist manager has been shut down")
	}

	if m.started {
		return fmt.Errorf("memberlist manager already started")
	}

	// Create memberlist configuration
	mlConfig := memberlist.DefaultLANConfig()
	mlConfig.Name = m.config.GetAdvertiseAddress()
	mlConfig.BindAddr = m.config.BindAddr
	mlConfig.BindPort = m.config.BindPort
	mlConfig.AdvertiseAddr = m.config.AdvertiseAddr
	mlConfig.AdvertisePort = m.config.AdvertisePort
	mlConfig.Events = m.eventDelegate
	mlConfig.Logger = newMemberlistLogger(m.logger)

	m.logger.WithFields(log.Fields{
		"bind_address":      m.config.GetBindAddress(),
		"advertise_address": m.config.GetAdvertiseAddress(),
		"seeds":             m.config.Seeds,
	}).Info("starting memberlist manager")

	// Create the memberlist
	ml, err := memberlist.Create(mlConfig)
	if err != nil {
		return fmt.Errorf("failed to create memberlist: %w", err)
	}

	m.memberlist = ml
	m.started = true

	// Set up event callbacks for metrics
	if m.metrics != nil {
		m.setupMetricsCallbacks()
		// Initialize cluster size metric with the local node (1 node initially)
		if m.metrics.clusterSize != nil {
			m.metrics.clusterSize.Set(1)
		}
	}

	// Attempt to join cluster using seeds
	if err := m.joinCluster(ctx); err != nil {
		// Log warning but don't fail - node can operate standalone
		m.logger.WithError(err).Warn("failed to join cluster, operating as standalone node")
	}

	// Start periodic health updates with a cancellable context
	healthCtx, cancel := context.WithCancel(ctx)
	m.cancel = cancel
	go m.periodicHealthUpdate(healthCtx)

	return nil
}

// joinCluster attempts to join the cluster using the configured seed nodes.
// If no seeds are configured or all seeds fail, the node will operate standalone.
func (m *MemberlistManager) joinCluster(ctx context.Context) error {
	seeds := m.config.ParseSeedAddresses()

	if len(seeds) == 0 {
		m.logger.Info("no seed nodes configured, operating as first node in cluster")
		return nil
	}

	m.logger.WithField("seeds", seeds).Info("attempting to join cluster")

	// Try to join with timeout
	joinCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	// Create a channel to signal completion
	done := make(chan error, 1)

	go func() {
		numJoined, err := m.memberlist.Join(seeds)
		if err != nil {
			done <- fmt.Errorf("failed to join any seed nodes: %w", err)
			return
		}

		if numJoined == 0 {
			done <- fmt.Errorf("successfully contacted seeds but joined 0 nodes")
			return
		}

		m.logger.WithField("nodes_joined", numJoined).Info("successfully joined cluster")
		done <- nil
	}()

	select {
	case <-joinCtx.Done():
		return fmt.Errorf("timeout joining cluster: %w", joinCtx.Err())
	case err := <-done:
		return err
	}
}

// Shutdown gracefully shuts down the memberlist manager.
// It notifies other nodes of the departure and cleans up resources.
// This method is idempotent and safe to call multiple times.
func (m *MemberlistManager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if m.shutdown {
		return nil // Already shut down
	}

	if !m.started {
		m.shutdown = true
		return nil // Never started
	}

	m.logger.Info("shutting down memberlist manager")

	// Cancel background goroutines
	if m.cancel != nil {
		m.cancel()
	}

	// Create timeout for graceful shutdown
	shutdownCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()

	// Channel to signal leave completion
	done := make(chan error, 1)

	go func() {
		// First leave the cluster gracefully
		if err := m.memberlist.Leave(500 * time.Millisecond); err != nil {
			m.logger.WithError(err).Warn("error during graceful leave")
		}

		// Then shutdown the memberlist
		if err := m.memberlist.Shutdown(); err != nil {
			done <- fmt.Errorf("error during shutdown: %w", err)
			return
		}

		done <- nil
	}()

	select {
	case <-shutdownCtx.Done():
		// Timeout - force shutdown
		m.logger.Warn("graceful shutdown timeout, forcing shutdown")
		if err := m.memberlist.Shutdown(); err != nil {
			return fmt.Errorf("error during forced shutdown: %w", err)
		}
	case err := <-done:
		if err != nil {
			m.logger.WithError(err).Warn("error during shutdown")
		}
	}

	m.shutdown = true
	m.logger.Info("memberlist manager shut down successfully")

	return nil
}

// GetMembers returns the current list of members in the cluster.
func (m *MemberlistManager) GetMembers() []*memberlist.Node {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.memberlist == nil {
		return nil
	}

	return m.memberlist.Members()
}

// GetLocalNode returns the local node information.
func (m *MemberlistManager) GetLocalNode() *memberlist.Node {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.memberlist == nil {
		return nil
	}

	return m.memberlist.LocalNode()
}

// NumMembers returns the number of members in the cluster.
func (m *MemberlistManager) NumMembers() int {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.memberlist == nil {
		return 0
	}

	return m.memberlist.NumMembers()
}

// GetHealthScore returns the health score of the local node.
// Lower scores indicate better health. A score of 0 is perfect health.
func (m *MemberlistManager) GetHealthScore() int {
	m.mu.RLock()
	defer m.mu.RUnlock()

	if m.memberlist == nil {
		return -1
	}

	return m.memberlist.GetHealthScore()
}

// IsAlive returns true if the memberlist is started and not shut down.
func (m *MemberlistManager) IsAlive() bool {
	m.mu.RLock()
	defer m.mu.RUnlock()

	return m.started && !m.shutdown
}

// EventDelegate returns the event delegate for registering callbacks.
func (m *MemberlistManager) EventDelegate() *EventDelegate {
	return m.eventDelegate
}

// setupMetricsCallbacks registers callbacks to update Prometheus metrics on membership events.
func (m *MemberlistManager) setupMetricsCallbacks() {
	m.eventDelegate.SetOnNodeJoin(func(node *memberlist.Node) {
		if m.metrics.nodeJoinTotal != nil {
			m.metrics.nodeJoinTotal.Inc()
		}
		// Note: cluster size is updated periodically in periodicHealthUpdate
		// rather than synchronously here to avoid deadlocks when callbacks
		// are invoked from within memberlist operations that hold locks.
	})

	m.eventDelegate.SetOnNodeLeave(func(node *memberlist.Node) {
		if m.metrics.nodeLeaveTotal != nil {
			m.metrics.nodeLeaveTotal.Inc()
		}
		// Note: cluster size is updated periodically in periodicHealthUpdate
		// rather than synchronously here to avoid deadlocks when callbacks
		// are invoked from within memberlist operations that hold locks.
	})
}

// periodicHealthUpdate periodically updates health metrics.
func (m *MemberlistManager) periodicHealthUpdate(ctx context.Context) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if m.metrics != nil && m.metrics.healthScore != nil {
				score := m.GetHealthScore()
				if score >= 0 {
					m.metrics.healthScore.Set(float64(score))
				}
			}

			if m.metrics != nil && m.metrics.clusterSize != nil {
				m.metrics.clusterSize.Set(float64(m.NumMembers()))
			}
		}
	}
}

// newMemberlistLogger adapts Gitaly's logger to memberlist's standard logger.
func newMemberlistLogger(logger log.Logger) *stdlog.Logger {
	// Get the underlying logrus entry to access the writer
	if logrusLogger, ok := logger.(log.LogrusLogger); ok {
		return stdlog.New(logrusLogger.Output(), "[memberlist] ", 0)
	}
	// Fallback to stderr for defensive programming in case of unexpected logger types.
	// This should not be reached in practice since all Gitaly loggers are LogrusLogger instances,
	// but provides a safe default rather than panicking.
	return stdlog.New(stdlog.Writer(), "[memberlist] ", 0)
}
