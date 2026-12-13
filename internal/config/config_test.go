package config

import (
	"log/slog"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// clearAppEnv unsets every APP_* environment variable for the duration of
// the test, restoring the prior values via t.Cleanup. Under the
// present-but-empty-is-an-error semantics for the parsed settings, blanking
// with t.Setenv(name, "") would itself be a parse error, so the variables
// must be genuinely unset; tests stay independent even when the developer
// shell exports APP_* variables.
func clearAppEnv(t *testing.T) {
	t.Helper()
	for _, kv := range os.Environ() {
		name, value, ok := strings.Cut(kv, "=")
		if !ok || !strings.HasPrefix(name, "APP_") {
			continue
		}
		t.Cleanup(func() {
			if err := os.Setenv(name, value); err != nil {
				t.Errorf("restoring %s: %v", name, err)
			}
		})
		if err := os.Unsetenv(name); err != nil {
			t.Fatalf("unsetting %s: %v", name, err)
		}
	}
}

func TestLoadDefaults(t *testing.T) {
	clearAppEnv(t)

	cfg, err := Load()
	require.NoError(t, err)

	assert.False(t, cfg.RunOnce)
	assert.Equal(t, 15, cfg.LoopDelaySeconds)
	assert.Equal(t, "", cfg.KubeconfigFile)
	assert.NotNil(t, cfg.LabelsSelector)
	assert.Empty(t, cfg.LabelsSelector)
	assert.Equal(t, "log", cfg.HandleAction)
	assert.Equal(t, "http://prometheus.metrics.svc:9090/api/v1/query", cfg.PromAddress)
	assert.Equal(t, "", cfg.PromQuery)
	assert.Equal(t, 0.8, cfg.PromQueryThreshold)
	assert.NotNil(t, cfg.TrustedQueryOverrides)
	assert.Empty(t, cfg.TrustedQueryOverrides)
	assert.Equal(t, slog.LevelWarn, cfg.LogLevel)
}

func TestLoadRunOnceTruthy(t *testing.T) {
	tests := []struct {
		value    string
		expected bool
	}{
		{"yes", true},
		{"YES", true},
		{"1", true},
		{"true", true},
		{"True", true},
		{"on", true},
		{"no", false},
		{"false", false},
		{"0", false},
		{"", false},
		{"mayber", false},
	}
	for _, tt := range tests {
		t.Run(tt.value, func(t *testing.T) {
			clearAppEnv(t)
			t.Setenv("APP_RUN_ONCE", tt.value)

			cfg, err := Load()
			require.NoError(t, err)
			assert.Equal(t, tt.expected, cfg.RunOnce)
		})
	}
}

func TestLoadLogLevel(t *testing.T) {
	tests := []struct {
		name     string
		verbose  string // "" means APP_LOG_VERBOSE is not set
		debug    string // "" means APP_LOG_DEBUG is not set
		expected slog.Level
	}{
		{"neither set", "", "", slog.LevelWarn},
		{"verbose only", "1", "", slog.LevelInfo},
		{"debug only", "", "1", slog.LevelDebug},
		{"both set", "1", "1", slog.LevelDebug},
		{"verbose zero string", "0", "", slog.LevelInfo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAppEnv(t)
			if tt.verbose != "" {
				t.Setenv("APP_LOG_VERBOSE", tt.verbose)
			}
			if tt.debug != "" {
				t.Setenv("APP_LOG_DEBUG", tt.debug)
			}

			cfg, err := Load()
			require.NoError(t, err)
			assert.Equal(t, tt.expected, cfg.LogLevel)
		})
	}
}

func TestLoadErrors(t *testing.T) {
	tests := []struct {
		name  string
		env   string
		value string
	}{
		{"loop delay not a number", "APP_LOOP_DELAY", "abc"},
		{"loop delay negative", "APP_LOOP_DELAY", "-5"},
		{"threshold not a number", "APP_PROM_QUERY_THRESHOLD", "abc"},
		{"labels selector invalid json", "APP_LABELS_SELECTOR", "{bad"},
		{"labels selector valid json but not an object", "APP_LABELS_SELECTOR", "[1,2]"},
		{"labels selector json null", "APP_LABELS_SELECTOR", "null"},
		{"trusted query overrides invalid json", "APP_TRUSTED_QUERY_OVERRIDES", "notjson"},
		// Review M-1: present-but-empty is a parse error for the four parsed
		// settings — the Python original's int()/float()/json.loads() crashed
		// on an empty string, and the spec mandates a fatal exit.
		{"loop delay empty", "APP_LOOP_DELAY", ""},
		{"threshold empty", "APP_PROM_QUERY_THRESHOLD", ""},
		{"labels selector empty", "APP_LABELS_SELECTOR", ""},
		{"trusted query overrides empty", "APP_TRUSTED_QUERY_OVERRIDES", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearAppEnv(t)
			t.Setenv(tt.env, tt.value)

			_, err := Load()
			require.Error(t, err)
			// Every error names the offending variable, per the file's
			// wrapping convention.
			assert.Contains(t, err.Error(), tt.env)
		})
	}
}

func TestLoadLenientValues(t *testing.T) {
	t.Run("labels selector accepts non-string values", func(t *testing.T) {
		clearAppEnv(t)
		t.Setenv("APP_LABELS_SELECTOR", `{"app":1}`)

		cfg, err := Load()
		require.NoError(t, err)
		require.Contains(t, cfg.LabelsSelector, "app")
		assert.Equal(t, float64(1), cfg.LabelsSelector["app"])
	})

	t.Run("trusted query overrides accepts non-string elements", func(t *testing.T) {
		clearAppEnv(t)
		t.Setenv("APP_TRUSTED_QUERY_OVERRIDES", `["a/b",42]`)

		cfg, err := Load()
		require.NoError(t, err)
		require.Len(t, cfg.TrustedQueryOverrides, 2)
		assert.Equal(t, float64(42), cfg.TrustedQueryOverrides[1])
	})
}

func TestLoadPassThrough(t *testing.T) {
	clearAppEnv(t)
	t.Setenv("APP_HANDLE_ACTION", "evict")
	t.Setenv("APP_PROM_ADDRESS", "http://prom.test:9090/api/v1/query")
	t.Setenv("APP_PROM_QUERY", `sum(usage{{pod="{name}"}})`)
	t.Setenv("APP_KUBECONFIG_FILE", "/home/user/.kube/config")
	t.Setenv("APP_LOOP_DELAY", "7")

	cfg, err := Load()
	require.NoError(t, err)

	assert.Equal(t, "evict", cfg.HandleAction)
	assert.Equal(t, "http://prom.test:9090/api/v1/query", cfg.PromAddress)
	assert.Equal(t, `sum(usage{{pod="{name}"}})`, cfg.PromQuery)
	assert.Equal(t, "/home/user/.kube/config", cfg.KubeconfigFile)
	assert.Equal(t, 7, cfg.LoopDelaySeconds)
}
