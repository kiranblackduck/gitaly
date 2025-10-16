package gossip

// Config holds the configuration for the gossip protocol used to propagate
// routing table updates across the Gitaly cluster.
type Config struct {
	// BindAddr is the address to bind the gossip listener to.
	// Default: "0.0.0.0" (all interfaces)
	BindAddr string `json:"bind_addr" toml:"bind_addr,omitempty"`

	// BindPort is the port to bind the gossip listener to.
	// Default: 7946 (standard memberlist port)
	BindPort int `json:"bind_port" toml:"bind_port,omitempty"`

	// AdvertiseAddr is the address to advertise to other nodes in the cluster.
	// This is the address other nodes will use to contact this node.
	// Default: Auto-detected from hostname or network interfaces
	AdvertiseAddr string `json:"advertise_addr" toml:"advertise_addr,omitempty"`

	// AdvertisePort is the port to advertise to other nodes in the cluster.
	// Default: Same as BindPort
	AdvertisePort int `json:"advertise_port" toml:"advertise_port,omitempty"`

	// Seeds is a list of seed nodes to bootstrap the gossip cluster.
	// Format: ["host1:port1", "host2:port2"]
	// Default: Empty (must be manually configured for multi-node clusters)
	Seeds []string `json:"seeds" toml:"seeds,omitempty"`
}

const (
	// DefaultGossipBindAddr is the default bind address for the gossip protocol.
	// Binds to all available network interfaces.
	DefaultGossipBindAddr = "0.0.0.0"

	// DefaultGossipPort is the default port for the gossip protocol.
	// This is the standard port used by the memberlist library.
	DefaultGossipPort = 7946
)
