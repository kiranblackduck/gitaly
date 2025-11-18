package main

import (
	"testing"

	"github.com/stretchr/testify/require"
)

type Credentials struct {
	Username string `example:"minimal" toml:"username"`
	Password string `example:"minimal" toml:"password"`
}

type SubConfig struct {
	Enabled  bool `toml:"enabled"`
	Keywords []string
}

type Cfg struct {
	// Primitive types
	Name    string `example:"minimal" toml:"name"`
	Debug   bool
	Port    int     `toml:"cfg_port"`
	Timeout float64 `toml:"timeout"`

	// Slices and arrays
	Tags []string `example:"minimal" toml:"tags"`
	// Pointers to primitives
	Host *string `toml:"host"`

	RetryDelays [3]int

	// Maps
	Metadata map[string]string `toml:"metadata"`

	// Struct
	Creds Credentials `example:"minimal" toml:"credentials"`

	// Pointer to struct
	Advanced *SubConfig `example:"minimal" toml:"advanced"`

	// Anonymous struct field (embedded)
	SubConfig
}

func TestCfgExtractor(t *testing.T) {
	host := "localhost"
	testCases := []struct {
		name      string
		cfg       Cfg
		isMinimal bool
		expected  map[string]any
	}{
		{
			name:      "complete extraction with empty config",
			cfg:       Cfg{},
			isMinimal: false,
			expected: map[string]any{
				"name":        "",
				"cfg_port":    0,
				"timeout":     0.0,
				"Debug":       false,
				"host":        nil,
				"tags":        []any{},
				"RetryDelays": []any{0, 0, 0},
				"metadata":    map[string]any{},
				"credentials": map[string]any{
					"username": "",
					"password": "",
				},
				"advanced": nil,
				"SubConfig": map[string]any{
					"enabled":  false,
					"Keywords": []any{},
				},
			},
		},
		{
			name: "complete extraction with default values",
			cfg: Cfg{
				Name:        "my-app",
				Port:        8080,
				Timeout:     15.5,
				Debug:       true,
				Host:        &host,
				Tags:        []string{"alpha", "beta", "release"},
				RetryDelays: [3]int{1, 3, 5},
				Metadata: map[string]string{
					"env":     "production",
					"version": "1.2.3",
				},
				Creds: Credentials{
					Username: "admin",
					Password: "s3cr3t",
				},
				Advanced: &SubConfig{
					Enabled:  true,
					Keywords: []string{"performance", "secure", "scalable"},
				},
				SubConfig: SubConfig{
					Enabled:  false,
					Keywords: []string{"legacy", "deprecated"},
				},
			},
			isMinimal: false,
			expected: map[string]any{
				"name":        "my-app",
				"cfg_port":    8080,
				"timeout":     15.5,
				"Debug":       true,
				"host":        host,
				"tags":        []any{"alpha", "beta", "release"},
				"RetryDelays": []any{1, 3, 5},
				"metadata": map[string]any{
					"env":     "production",
					"version": "1.2.3",
				},
				"credentials": map[string]any{
					"username": "admin",
					"password": "s3cr3t",
				},
				"advanced": map[string]any{
					"enabled":  true,
					"Keywords": []any{"performance", "secure", "scalable"},
				},
				"SubConfig": map[string]any{
					"enabled":  false,
					"Keywords": []any{"legacy", "deprecated"},
				},
			},
		},
		{
			name: "minimal extraction with default values",
			cfg: Cfg{
				Name:        "my-app",
				Port:        8080,
				Timeout:     15.5,
				Debug:       true,
				Host:        &host,
				Tags:        []string{"alpha", "beta", "release"},
				RetryDelays: [3]int{1, 3, 5},
				Metadata: map[string]string{
					"env":     "production",
					"version": "1.2.3",
				},
				Creds: Credentials{
					Username: "admin",
					Password: "s3cr3t",
				},
				Advanced: &SubConfig{
					Enabled:  true,
					Keywords: []string{"performance", "secure", "scalable"},
				},
				SubConfig: SubConfig{
					Enabled:  false,
					Keywords: []string{"legacy", "deprecated"},
				},
			},
			isMinimal: true,
			expected: map[string]any{
				"name": "my-app",
				"tags": []any{"alpha", "beta", "release"},
				"credentials": map[string]any{
					"username": "admin",
					"password": "s3cr3t",
				},
				"advanced": map[string]any{},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			output, err := NewCfgExtractor(tc.cfg, tc.isMinimal).Run()
			require.NoError(t, err)
			require.Equal(t, tc.expected, output)
		})
	}
}

func TestCfgExtractor_Errors(t *testing.T) {
	tests := []struct {
		name        string
		cfg         any
		isMinimal   bool
		expectedErr string
	}{
		{
			name: "invalid example tag",
			cfg: struct {
				Name string `example:"invalid"`
			}{Name: "test"},
			isMinimal:   true,
			expectedErr: `example tag must be "minimal", got "invalid"`,
		},
		{
			name: "unsupported map key type",
			cfg: struct {
				Data map[int]string `toml:"data"`
			}{Data: map[int]string{1: "value"}},
			isMinimal:   false,
			expectedErr: "unsupported map key type int: only string keys are supported",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewCfgExtractor(tt.cfg, tt.isMinimal).Run()
			require.Error(t, err)
			require.Contains(t, err.Error(), tt.expectedErr)
		})
	}
}

func TestCfgExtractor_EdgeCases(t *testing.T) {
	t.Run("nil pointer to struct", func(t *testing.T) {
		cfg := struct {
			p *struct {
				name string
			}
		}{
			p: nil,
		}

		output, err := NewCfgExtractor(cfg, false).Run()
		require.NoError(t, err)

		require.NotNil(t, output)
		require.Equal(t, map[string]any{"p": nil}, output)
	})

	t.Run("minimal extraction with nil pointer to struct", func(t *testing.T) {
		cfg := struct {
			p *struct {
				name string `example:"minimal"`
			} `example:"minimal"`
		}{
			p: nil,
		}

		output, err := NewCfgExtractor(cfg, true).Run()
		require.NoError(t, err)

		require.NotNil(t, output)
		require.Equal(t, map[string]any{"p": nil}, output)
	})
}
