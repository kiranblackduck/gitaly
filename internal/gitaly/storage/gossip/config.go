package gossip

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"

	"gitlab.com/gitlab-org/gitaly/v18/internal/errors/cfgerror"
)

// DefaultConfig returns a Config with sensible defaults filled in.
// If the user has provided a partial config, it applies those overrides on top of the defaults.
func DefaultConfig(userConfig *Config) *Config {
	cfg := &Config{
		BindAddr: DefaultGossipBindAddr,
		BindPort: DefaultGossipPort,
		Seeds:    []string{},
	}

	// Auto-detect advertise address if not provided
	cfg.AdvertiseAddr = detectAdvertiseAddr("")
	// Default AdvertisePort to BindPort
	cfg.AdvertisePort = cfg.BindPort

	// Apply user overrides if provided
	if userConfig != nil {
		if userConfig.BindAddr != "" {
			cfg.BindAddr = userConfig.BindAddr
		}
		if userConfig.BindPort != 0 {
			cfg.BindPort = userConfig.BindPort
		}
		if userConfig.AdvertiseAddr != "" {
			cfg.AdvertiseAddr = userConfig.AdvertiseAddr
		}
		if userConfig.AdvertisePort != 0 {
			cfg.AdvertisePort = userConfig.AdvertisePort
		} else {
			// Update AdvertisePort to match custom BindPort when not explicitly set
			cfg.AdvertisePort = cfg.BindPort
		}
		if len(userConfig.Seeds) > 0 {
			cfg.Seeds = userConfig.Seeds
		}
	}

	return cfg
}

// detectAdvertiseAddr attempts to auto-detect a suitable advertise address.
// It tries the following strategies in order:
// 1. Use the provided listenAddr if it's a valid non-0.0.0.0 address
// 2. Resolve the system hostname to its first IP address
// 3. Fall back to 127.0.0.1
//
// Note: Returns IP addresses rather than hostnames for memberlist compatibility.
func detectAdvertiseAddr(listenAddr string) string {
	// If listenAddr is provided and not 0.0.0.0, use it
	if listenAddr != "" && listenAddr != "0.0.0.0" && listenAddr != "[::]" {
		// Extract just the host part if it includes a port
		host, _, err := net.SplitHostPort(listenAddr)
		if err == nil {
			return host
		}
		return listenAddr
	}

	// Try to get the hostname and resolve it to an IP address
	hostname, err := os.Hostname()
	if err == nil && hostname != "" {
		// Verify the hostname is resolvable and return the first IP address
		if addrs, err := net.LookupHost(hostname); err == nil && len(addrs) > 0 {
			// Return the first resolved IP address instead of the hostname
			// This ensures memberlist receives a valid IP address
			return addrs[0]
		}
	}

	// Fall back to localhost
	return "127.0.0.1"
}

// Validate validates the gossip configuration and returns any validation errors.
func (cfg *Config) Validate() error {
	if cfg == nil {
		return nil
	}

	errs := cfgerror.New()

	// Validate BindAddr
	if cfg.BindAddr == "" {
		errs = errs.Append(cfgerror.ErrNotSet, "bind_addr")
	}

	// Validate BindPort
	if err := validatePort(cfg.BindPort); err != nil {
		errs = errs.Append(err, "bind_port")
	}

	// Validate AdvertiseAddr
	if cfg.AdvertiseAddr == "" {
		errs = errs.Append(cfgerror.ErrNotSet, "advertise_addr")
	}

	// Validate AdvertisePort
	if err := validatePort(cfg.AdvertisePort); err != nil {
		errs = errs.Append(err, "advertise_port")
	}

	// Validate Seeds
	for i, seed := range cfg.Seeds {
		if err := validateSeedAddress(seed); err != nil {
			errs = errs.Append(err, "seeds", fmt.Sprintf("[%d]", i))
		}
	}

	return errs.AsError()
}

// validatePort validates that a port number is in the valid range (1-65535).
func validatePort(port int) error {
	if port < 1 || port > 65535 {
		return fmt.Errorf("port must be between 1 and 65535, got %d", port)
	}
	return nil
}

// validateSeedAddress validates that a seed address is well-formed (host:port).
func validateSeedAddress(seed string) error {
	if seed == "" {
		return cfgerror.ErrNotSet
	}

	host, portStr, err := net.SplitHostPort(seed)
	if err != nil {
		return fmt.Errorf("invalid seed address format (expected host:port): %w", err)
	}

	if host == "" {
		return fmt.Errorf("seed address missing host")
	}

	port, err := strconv.Atoi(portStr)
	if err != nil {
		return fmt.Errorf("invalid port in seed address: %w", err)
	}

	if err := validatePort(port); err != nil {
		return err
	}

	return nil
}

// GetAdvertiseAddress returns the full advertise address in host:port format.
func (cfg *Config) GetAdvertiseAddress() string {
	if cfg == nil {
		return ""
	}
	return fmt.Sprintf("%s:%d", cfg.AdvertiseAddr, cfg.AdvertisePort)
}

// GetBindAddress returns the full bind address in host:port format.
func (cfg *Config) GetBindAddress() string {
	if cfg == nil {
		return ""
	}
	return fmt.Sprintf("%s:%d", cfg.BindAddr, cfg.BindPort)
}

// ParseSeedAddresses returns a list of seed addresses, filtering out empty entries
// and the node's own advertise address to prevent self-connection.
func (cfg *Config) ParseSeedAddresses() []string {
	if cfg == nil {
		return nil
	}

	ownAddr := cfg.GetAdvertiseAddress()
	seeds := make([]string, 0, len(cfg.Seeds))

	for _, seed := range cfg.Seeds {
		seed = strings.TrimSpace(seed)
		if seed == "" {
			continue
		}
		// Don't include our own address as a seed
		if seed == ownAddr {
			continue
		}
		seeds = append(seeds, seed)
	}

	return seeds
}
