package main

type Credentials struct {
	Username string `toml:"username" example:"minimal"`
	Password string `toml:"password" example:"minimal"`
}

type SubConfig struct {
	Enabled  bool `toml:"enabled"`
	Keywords []string
}

type Cfg struct {
	// Primitive types
	Name    string  `toml:"name" example:"minimal"`
	Port    int     `toml:"cfg_port"`
	Timeout float64 `toml:"timeout"`
	Debug   bool

	// Pointers to primitives
	Host *string `toml:"host"`

	// Slices and arrays
	Tags        []string `toml:"tags" example:"minimal"`
	RetryDelays [3]int

	// Maps
	Metadata map[string]string `toml:"metadata"`

	// Struct
	Creds Credentials `toml:"credentials" example:"minimal"`

	// Pointer to struct
	Advanced *SubConfig `toml:"advanced" example:"minimal"`

	// Anonymous struct field (embedded)
	SubConfig
}

func getFakeData() Cfg {
	host := "localhost"
	return Cfg{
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
	}
}
