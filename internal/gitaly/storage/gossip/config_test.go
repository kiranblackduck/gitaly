package gossip

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDefaultConfig(t *testing.T) {
	t.Parallel()

	t.Run("with nil user config", func(t *testing.T) {
		cfg := DefaultConfig(nil)

		assert.Equal(t, DefaultGossipBindAddr, cfg.BindAddr)
		assert.Equal(t, DefaultGossipPort, cfg.BindPort)
		assert.Equal(t, DefaultGossipPort, cfg.AdvertisePort)
		assert.NotEmpty(t, cfg.AdvertiseAddr, "advertise address should be auto-detected")
		assert.Empty(t, cfg.Seeds)
	})

	t.Run("with empty user config", func(t *testing.T) {
		cfg := DefaultConfig(&Config{})

		assert.Equal(t, DefaultGossipBindAddr, cfg.BindAddr)
		assert.Equal(t, DefaultGossipPort, cfg.BindPort)
		assert.Equal(t, DefaultGossipPort, cfg.AdvertisePort)
		assert.NotEmpty(t, cfg.AdvertiseAddr)
		assert.Empty(t, cfg.Seeds)
	})

	t.Run("with partial overrides", func(t *testing.T) {
		userCfg := &Config{
			BindPort: 8000,
			Seeds:    []string{"node1:7946", "node2:7946"},
		}

		cfg := DefaultConfig(userCfg)

		assert.Equal(t, DefaultGossipBindAddr, cfg.BindAddr, "should use default bind addr")
		assert.Equal(t, 8000, cfg.BindPort, "should use custom bind port")
		assert.Equal(t, 8000, cfg.AdvertisePort, "should default advertise port to custom bind port")
		assert.NotEmpty(t, cfg.AdvertiseAddr)
		assert.Len(t, cfg.Seeds, 2)
	})

	t.Run("with all overrides", func(t *testing.T) {
		userCfg := &Config{
			BindAddr:      "192.168.1.1",
			BindPort:      8000,
			AdvertiseAddr: "10.0.1.5",
			AdvertisePort: 9000,
			Seeds:         []string{"node1:7946"},
		}

		cfg := DefaultConfig(userCfg)

		assert.Equal(t, "192.168.1.1", cfg.BindAddr)
		assert.Equal(t, 8000, cfg.BindPort)
		assert.Equal(t, "10.0.1.5", cfg.AdvertiseAddr)
		assert.Equal(t, 9000, cfg.AdvertisePort)
		assert.Len(t, cfg.Seeds, 1)
	})
}

func TestDetectAdvertiseAddr(t *testing.T) {
	t.Parallel()

	t.Run("with empty listen address", func(t *testing.T) {
		addr := detectAdvertiseAddr("")
		assert.NotEmpty(t, addr)
		// Should be either hostname or 127.0.0.1
		assert.True(t, addr == "127.0.0.1" || !strings.Contains(addr, "0.0.0.0"))
	})

	t.Run("with 0.0.0.0 listen address", func(t *testing.T) {
		addr := detectAdvertiseAddr("0.0.0.0")
		assert.NotEqual(t, "0.0.0.0", addr, "should not use 0.0.0.0 as advertise address")
	})

	t.Run("with specific IP address", func(t *testing.T) {
		addr := detectAdvertiseAddr("192.168.1.100")
		assert.Equal(t, "192.168.1.100", addr)
	})

	t.Run("with host:port format", func(t *testing.T) {
		addr := detectAdvertiseAddr("192.168.1.100:50051")
		assert.Equal(t, "192.168.1.100", addr, "should extract host from host:port")
	})
}

func TestConfig_Validate(t *testing.T) {
	t.Parallel()

	t.Run("valid config", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "0.0.0.0",
			BindPort:      7946,
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
			Seeds:         []string{"node1:7946", "node2:8000"},
		}

		err := cfg.Validate()
		assert.NoError(t, err)
	})

	t.Run("nil config", func(t *testing.T) {
		var cfg *Config
		err := cfg.Validate()
		assert.NoError(t, err)
	})

	t.Run("missing bind_addr", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "",
			BindPort:      7946,
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
		}

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bind_addr")
	})

	t.Run("missing advertise_addr", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "0.0.0.0",
			BindPort:      7946,
			AdvertiseAddr: "",
			AdvertisePort: 7946,
		}

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "advertise_addr")
	})

	t.Run("invalid bind_port (too low)", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "0.0.0.0",
			BindPort:      0,
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
		}

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bind_port")
	})

	t.Run("invalid bind_port (too high)", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "0.0.0.0",
			BindPort:      70000,
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
		}

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "bind_port")
	})

	t.Run("invalid advertise_port", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "0.0.0.0",
			BindPort:      7946,
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: -1,
		}

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "advertise_port")
	})

	t.Run("invalid seed format (missing port)", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "0.0.0.0",
			BindPort:      7946,
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
			Seeds:         []string{"node1"},
		}

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "seeds")
	})

	t.Run("invalid seed format (invalid port)", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "0.0.0.0",
			BindPort:      7946,
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
			Seeds:         []string{"node1:abc"},
		}

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "seeds")
	})

	t.Run("invalid seed port (out of range)", func(t *testing.T) {
		cfg := &Config{
			BindAddr:      "0.0.0.0",
			BindPort:      7946,
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
			Seeds:         []string{"node1:99999"},
		}

		err := cfg.Validate()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "seeds")
	})
}

func TestConfig_GetAdvertiseAddress(t *testing.T) {
	t.Parallel()

	t.Run("returns formatted address", func(t *testing.T) {
		cfg := &Config{
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
		}

		assert.Equal(t, "192.168.1.100:7946", cfg.GetAdvertiseAddress())
	})

	t.Run("with nil config", func(t *testing.T) {
		var cfg *Config
		assert.Empty(t, cfg.GetAdvertiseAddress())
	})
}

func TestConfig_GetBindAddress(t *testing.T) {
	t.Parallel()

	t.Run("returns formatted address", func(t *testing.T) {
		cfg := &Config{
			BindAddr: "0.0.0.0",
			BindPort: 7946,
		}

		assert.Equal(t, "0.0.0.0:7946", cfg.GetBindAddress())
	})

	t.Run("with nil config", func(t *testing.T) {
		var cfg *Config
		assert.Empty(t, cfg.GetBindAddress())
	})
}

func TestConfig_ParseSeedAddresses(t *testing.T) {
	t.Parallel()

	t.Run("filters empty entries", func(t *testing.T) {
		cfg := &Config{
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
			Seeds:         []string{"node1:7946", "", "  ", "node2:7946"},
		}

		seeds := cfg.ParseSeedAddresses()
		assert.Len(t, seeds, 2)
		assert.Contains(t, seeds, "node1:7946")
		assert.Contains(t, seeds, "node2:7946")
	})

	t.Run("filters own address", func(t *testing.T) {
		cfg := &Config{
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
			Seeds:         []string{"node1:7946", "192.168.1.100:7946", "node2:7946"},
		}

		seeds := cfg.ParseSeedAddresses()
		assert.Len(t, seeds, 2)
		assert.NotContains(t, seeds, "192.168.1.100:7946", "should not include own address")
	})

	t.Run("with nil config", func(t *testing.T) {
		var cfg *Config
		assert.Nil(t, cfg.ParseSeedAddresses())
	})

	t.Run("with no seeds", func(t *testing.T) {
		cfg := &Config{
			AdvertiseAddr: "192.168.1.100",
			AdvertisePort: 7946,
			Seeds:         []string{},
		}

		seeds := cfg.ParseSeedAddresses()
		assert.Empty(t, seeds)
	})
}
