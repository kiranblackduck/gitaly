package gossip

import (
	"sync"

	"github.com/hashicorp/memberlist"
	"gitlab.com/gitlab-org/gitaly/v18/internal/log"
)

// EventDelegate handles memberlist events for node join, leave, and updates.
// It implements the memberlist.EventDelegate interface and provides callbacks
// for cluster membership changes.
type EventDelegate struct {
	logger log.Logger

	// Callbacks for handling membership events
	onNodeJoin   func(node *memberlist.Node)
	onNodeLeave  func(node *memberlist.Node)
	onNodeUpdate func(node *memberlist.Node)

	// Mutex to protect callback registration
	mu sync.RWMutex
}

// NewEventDelegate creates a new EventDelegate with the given logger.
func NewEventDelegate(logger log.Logger) *EventDelegate {
	return &EventDelegate{
		logger: logger.WithField("component", "gossip.event_delegate"),
	}
}

// NotifyJoin is called when a node joins the cluster.
// This is invoked on all nodes whenever a new node joins the cluster.
func (d *EventDelegate) NotifyJoin(node *memberlist.Node) {
	d.logger.WithFields(log.Fields{
		"node_name": node.Name,
		"node_addr": node.Address(),
	}).Info("node joined cluster")

	d.mu.RLock()
	callback := d.onNodeJoin
	d.mu.RUnlock()

	if callback != nil {
		callback(node)
	}
}

// NotifyLeave is called when a node leaves the cluster.
// This is invoked on all nodes whenever a node leaves the cluster (gracefully or due to failure).
func (d *EventDelegate) NotifyLeave(node *memberlist.Node) {
	d.logger.WithFields(log.Fields{
		"node_name": node.Name,
		"node_addr": node.Address(),
	}).Warn("node left cluster")

	d.mu.RLock()
	callback := d.onNodeLeave
	d.mu.RUnlock()

	if callback != nil {
		callback(node)
	}
}

// NotifyUpdate is called when a node's metadata is updated.
// This is invoked when the local metadata or node metadata changes.
func (d *EventDelegate) NotifyUpdate(node *memberlist.Node) {
	d.logger.WithFields(log.Fields{
		"node_name": node.Name,
		"node_addr": node.Address(),
	}).Debug("node metadata updated")

	d.mu.RLock()
	callback := d.onNodeUpdate
	d.mu.RUnlock()

	if callback != nil {
		callback(node)
	}
}

// SetOnNodeJoin registers a callback that will be invoked when a node joins the cluster.
func (d *EventDelegate) SetOnNodeJoin(callback func(node *memberlist.Node)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.onNodeJoin = callback
}

// SetOnNodeLeave registers a callback that will be invoked when a node leaves the cluster.
func (d *EventDelegate) SetOnNodeLeave(callback func(node *memberlist.Node)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.onNodeLeave = callback
}

// SetOnNodeUpdate registers a callback that will be invoked when a node's metadata is updated.
func (d *EventDelegate) SetOnNodeUpdate(callback func(node *memberlist.Node)) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.onNodeUpdate = callback
}
