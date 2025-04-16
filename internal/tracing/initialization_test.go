package tracing

import (
	"os"
	"strings"
	"testing"
)

func TestParseConnectionString(t *testing.T) {
	tests := []struct {
		name           string
		connStr        string
		wantProtocol   string
		wantEndpoint   string
		wantOptions    map[string]string
		wantErrContain string
	}{
		{
			name:         "valid grpc connection string",
			connStr:      "otlp-grpc://localhost:4317?service_name=my-service&insecure=true",
			wantProtocol: "otlp-grpc",
			wantEndpoint: "localhost:4317",
			wantOptions: map[string]string{
				"service_name": "my-service",
				"insecure":     "true",
			},
		},
		{
			name:         "valid http connection string",
			connStr:      "otlp-http://collector:4318",
			wantProtocol: "otlp-http",
			wantEndpoint: "collector:4318",
			wantOptions:  map[string]string{},
		},
		{
			name:           "empty connection string",
			connStr:        "",
			wantErrContain: "empty connection string",
		},
		{
			name:           "invalid connection string",
			connStr:        "://bad",
			wantErrContain: "failed to parse connection string",
		},
		{
			name:           "missing endpoint",
			connStr:        "otlp-grpc://",
			wantErrContain: "no endpoint specified in connection string",
		},
		// GITLAB_TRACING format tests
		{
			name:         "opentracing jaeger",
			connStr:      "opentracing://jaeger?udp_endpoint=localhost:6831",
			wantProtocol: "otlp-grpc",
			wantEndpoint: "localhost:4317",
			wantOptions: map[string]string{
				"udp_endpoint":      "localhost:6831",
				"original_provider": "jaeger",
			},
		},
		{
			name:         "opentracing datadog",
			connStr:      "opentracing://datadog",
			wantProtocol: "otlp-http",
			wantEndpoint: "localhost:4318",
			wantOptions: map[string]string{
				"datadog":           "true",
				"original_provider": "datadog",
			},
		},
		{
			name:         "opentracing lightstep",
			connStr:      "opentracing://lightstep?host=ingest.lightstep.com:443",
			wantProtocol: "otlp-grpc",
			wantEndpoint: "ingest.lightstep.com:443",
			wantOptions: map[string]string{
				"host":              "ingest.lightstep.com:443",
				"original_provider": "lightstep",
			},
		},
		{
			name:         "opentracing stackdriver",
			connStr:      "opentracing://stackdriver?sampler_probability=0.001&project_id=gitlab-pre",
			wantProtocol: "otlp-grpc",
			wantEndpoint: "monitoring.googleapis.com:443",
			wantOptions: map[string]string{
				"sampler_probability": "0.001",
				"project_id":          "gitlab-pre",
				"original_provider":   "stackdriver",
			},
		},
		{
			name:           "opentracing missing provider",
			connStr:        "opentracing://",
			wantErrContain: "no provider specified in opentracing connection string",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			protocol, endpoint, options, err := parseConnectionString(tt.connStr)

			// Check error expectations
			if tt.wantErrContain != "" {
				if err == nil {
					t.Fatalf("expected error containing %q, got nil", tt.wantErrContain)
				}
				if !strings.Contains(err.Error(), tt.wantErrContain) {
					t.Fatalf("expected error containing %q, got %q", tt.wantErrContain, err.Error())
				}
				return
			}

			// Should not have error if not expected
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}

			// Check protocol
			if protocol != tt.wantProtocol {
				t.Errorf("protocol = %q, want %q", protocol, tt.wantProtocol)
			}

			// Check endpoint
			if endpoint != tt.wantEndpoint {
				t.Errorf("endpoint = %q, want %q", endpoint, tt.wantEndpoint)
			}

			// Check options
			if len(options) != len(tt.wantOptions) {
				t.Errorf("options count = %d, want %d", len(options), len(tt.wantOptions))
			}
			for k, wantV := range tt.wantOptions {
				if gotV, ok := options[k]; !ok || gotV != wantV {
					t.Errorf("options[%q] = %q, want %q", k, gotV, wantV)
				}
			}
		})
	}
}

func TestInitialize(t *testing.T) {
	// Test with no connection string
	closer := Initialize()
	if _, ok := closer.(*NoopCloser); !ok {
		t.Errorf("expected NoopCloser, got %T", closer)
	}

	// Test with connection string but using the NoopCloser to avoid actually connecting
	// This is more of a smoke test to ensure no panics
	closer = Initialize(
		WithConnectionString("otlp-grpc://localhost:4317"),
		WithServiceName("test-service"),
		WithSamplingRatio(0.5),
	)
	
	// Close it to ensure no panics
	if err := closer.Close(); err != nil {
		t.Errorf("unexpected error closing: %v", err)
	}
	
	// Test with GITLAB_TRACING environment variable
	// Save original env var to restore later
	origEnv := os.Getenv("GITLAB_TRACING")
	defer func() {
		os.Setenv("GITLAB_TRACING", origEnv)
	}()
	
	// Set GITLAB_TRACING and initialize
	os.Setenv("GITLAB_TRACING", "opentracing://jaeger?udp_endpoint=localhost:6831")
	closer = Initialize(WithServiceName("env-var-test"))
	
	// Should not be a NoopCloser since we provided a connection string via env var
	if _, ok := closer.(*NoopCloser); ok {
		t.Errorf("expected TracerCloser, got NoopCloser")
	}
	
	// Close it to ensure no panics
	if err := closer.Close(); err != nil {
		t.Errorf("unexpected error closing: %v", err)
	}
	
	// Test that direct options override environment variable
	os.Setenv("GITLAB_TRACING", "opentracing://jaeger?udp_endpoint=localhost:6831")
	closer = Initialize(
		WithConnectionString("otlp-grpc://override-env:4317"),
		WithServiceName("option-override-test"),
	)
	
	// Should still not be a NoopCloser
	if _, ok := closer.(*NoopCloser); ok {
		t.Errorf("expected TracerCloser, got NoopCloser")
	}
	
	// Close it to ensure no panics
	if err := closer.Close(); err != nil {
		t.Errorf("unexpected error closing: %v", err)
	}
}
