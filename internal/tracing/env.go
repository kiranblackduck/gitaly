package tracing

import (
	"context"

	"go.opentelemetry.io/otel"
)

// EnvInjector is a function that takes a context and environment variables
// and returns environment variables with trace context injected.
type EnvInjector func(ctx context.Context, env []string) []string

// NewEnvInjector creates a function that injects trace context into environment variables.
// This replaces labkit's tracing.NewEnvInjector().
func NewEnvInjector() EnvInjector {
	return func(ctx context.Context, env []string) []string {
		// Convert the environment variables to a carrier
		carrier := envToCarrier(env)

		// Inject trace context into the carrier
		otel.GetTextMapPropagator().Inject(ctx, carrier)

		// Convert the carrier back to environment variables
		return carrier.toEnv()
	}
}

// envCarrier implements propagation.TextMapCarrier for environment variables
type envCarrier struct {
	envMap map[string]string
}

// Get retrieves a value from the carrier
func (c envCarrier) Get(key string) string {
	return c.envMap[key]
}

// Set stores a value in the carrier
func (c envCarrier) Set(key, value string) {
	c.envMap[key] = value
}

// Keys returns the keys in the carrier
func (c envCarrier) Keys() []string {
	keys := make([]string, 0, len(c.envMap))
	for k := range c.envMap {
		keys = append(keys, k)
	}
	return keys
}

// toEnv converts the carrier back to environment variables
func (c envCarrier) toEnv() []string {
	env := make([]string, 0, len(c.envMap))
	for k, v := range c.envMap {
		env = append(env, k+"="+v)
	}
	return env
}

// envToCarrier converts environment variables to a carrier
func envToCarrier(env []string) envCarrier {
	envMap := make(map[string]string)
	
	// Parse environment variables into a map
	for _, e := range env {
		for i := 0; i < len(e); i++ {
			if e[i] == '=' {
				key := e[:i]
				value := e[i+1:]
				envMap[key] = value
				break
			}
		}
	}
	
	return envCarrier{envMap: envMap}
}

// ExtractFromEnv extracts trace context from environment variables
func ExtractFromEnv(env []string) context.Context {
	// Convert environment variables to a carrier
	carrier := envToCarrier(env)
	
	// Extract trace context from the carrier
	ctx := context.Background()
	return otel.GetTextMapPropagator().Extract(ctx, carrier)
}
