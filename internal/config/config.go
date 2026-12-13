// Package config loads kube-viktor runtime settings from APP_* environment
// variables. Errors returned by Load are fatal for the application.
package config

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"strconv"
	"strings"
)

// Config holds all runtime settings of kube-viktor.
type Config struct {
	RunOnce               bool
	LoopDelaySeconds      int
	KubeconfigFile        string
	LabelsSelector        map[string]any
	HandleAction          string
	PromAddress           string
	PromQuery             string
	PromQueryThreshold    float64
	TrustedQueryOverrides []any
	LogLevel              slog.Level
}

// Load reads the configuration from the environment (os.Getenv) and applies
// defaults for unset variables.
func Load() (*Config, error) {
	cfg := &Config{}

	cfg.RunOnce = isTruthy(os.Getenv("APP_RUN_ONCE"))

	cfg.LoopDelaySeconds = 15
	if v := os.Getenv("APP_LOOP_DELAY"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil {
			return nil, fmt.Errorf("APP_LOOP_DELAY: %w", err)
		}
		if n < 0 {
			return nil, fmt.Errorf("APP_LOOP_DELAY: must not be negative, got %d", n)
		}
		cfg.LoopDelaySeconds = n
	}

	cfg.KubeconfigFile = os.Getenv("APP_KUBECONFIG_FILE")

	cfg.LabelsSelector = map[string]any{}
	if v := os.Getenv("APP_LABELS_SELECTOR"); v != "" {
		if err := json.Unmarshal([]byte(v), &cfg.LabelsSelector); err != nil {
			return nil, fmt.Errorf("APP_LABELS_SELECTOR: %w", err)
		}
		// json.Unmarshal of "null" succeeds but leaves the map nil; the spec
		// mandates a fatal error for any valid JSON that is not an object.
		if cfg.LabelsSelector == nil {
			return nil, fmt.Errorf("APP_LABELS_SELECTOR: must be a JSON object, got null")
		}
	}

	cfg.HandleAction = os.Getenv("APP_HANDLE_ACTION")
	if cfg.HandleAction == "" {
		cfg.HandleAction = "log"
	}

	cfg.PromAddress = os.Getenv("APP_PROM_ADDRESS")
	if cfg.PromAddress == "" {
		cfg.PromAddress = "http://prometheus.metrics.svc:9090/api/v1/query"
	}

	cfg.PromQuery = os.Getenv("APP_PROM_QUERY")

	cfg.PromQueryThreshold = 0.8
	if v := os.Getenv("APP_PROM_QUERY_THRESHOLD"); v != "" {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return nil, fmt.Errorf("APP_PROM_QUERY_THRESHOLD: %w", err)
		}
		cfg.PromQueryThreshold = f
	}

	cfg.TrustedQueryOverrides = []any{}
	if v := os.Getenv("APP_TRUSTED_QUERY_OVERRIDES"); v != "" {
		if err := json.Unmarshal([]byte(v), &cfg.TrustedQueryOverrides); err != nil {
			return nil, fmt.Errorf("APP_TRUSTED_QUERY_OVERRIDES: %w", err)
		}
		if cfg.TrustedQueryOverrides == nil {
			cfg.TrustedQueryOverrides = []any{}
		}
	}

	switch {
	case os.Getenv("APP_LOG_DEBUG") != "":
		cfg.LogLevel = slog.LevelDebug
	case os.Getenv("APP_LOG_VERBOSE") != "":
		cfg.LogLevel = slog.LevelInfo
	default:
		cfg.LogLevel = slog.LevelWarn
	}

	return cfg, nil
}

// isTruthy reports whether v is one of the accepted truthy strings
// (case-insensitive): "1", "yes", "true", "on".
func isTruthy(v string) bool {
	switch strings.ToLower(v) {
	case "1", "yes", "true", "on":
		return true
	default:
		return false
	}
}
