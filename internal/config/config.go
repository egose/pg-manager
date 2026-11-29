// Package config loads pg-manager's environment-based configuration.
package config

import (
	"crypto/rand"
	"encoding/base64"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

const envPrefix = "PGMANAGER__"

// Config is the complete process configuration.
type Config struct {
	ListenAddress          string
	AdminUsername          string
	AdminPassword          string
	SessionSecret          string
	EphemeralSecret        bool
	SecureCookies          bool
	Kubeconfig             string
	KubeContext            string
	KubeContexts           []string
	InCluster              bool
	PrometheusURL          string
	PrometheusQuery        string
	PrometheusClusterQuery string
	KubeTimeout            time.Duration
	ActionTimeout          time.Duration
	JobStorePath           string
}

// Load reads and validates configuration from the process environment.
func Load() (Config, error) {
	cfg := Config{
		ListenAddress:          value("LISTEN_ADDRESS", ":8080"),
		AdminUsername:          strings.TrimSpace(os.Getenv(envPrefix + "ADMIN_USERNAME")),
		AdminPassword:          os.Getenv(envPrefix + "ADMIN_PASSWORD"),
		SessionSecret:          strings.TrimSpace(os.Getenv(envPrefix + "SESSION_SECRET")),
		Kubeconfig:             strings.TrimSpace(os.Getenv(envPrefix + "KUBECONFIG")),
		KubeContext:            strings.TrimSpace(os.Getenv(envPrefix + "KUBE_CONTEXT")),
		PrometheusURL:          strings.TrimRight(strings.TrimSpace(os.Getenv(envPrefix+"PROMETHEUS_URL")), "/"),
		PrometheusQuery:        value("PROMETHEUS_QUERY", "pg_up"),
		PrometheusClusterQuery: strings.TrimSpace(os.Getenv(envPrefix + "PROMETHEUS_CLUSTER_QUERY")),
		JobStorePath:           strings.TrimSpace(os.Getenv(envPrefix + "JOB_STORE_PATH")),
	}

	var err error
	if cfg.KubeContexts, err = contextList(); err != nil {
		return Config{}, err
	}
	if cfg.SecureCookies, err = boolean("SECURE_COOKIES", false); err != nil {
		return Config{}, err
	}
	if cfg.InCluster, err = boolean("IN_CLUSTER", false); err != nil {
		return Config{}, err
	}
	if cfg.KubeTimeout, err = duration("KUBE_TIMEOUT", 15*time.Second); err != nil {
		return Config{}, err
	}
	if cfg.ActionTimeout, err = duration("ACTION_TIMEOUT", 5*time.Minute); err != nil {
		return Config{}, err
	}
	if cfg.AdminUsername == "" {
		return Config{}, fmt.Errorf("%sADMIN_USERNAME is required", envPrefix)
	}
	if cfg.AdminPassword == "" {
		return Config{}, fmt.Errorf("%sADMIN_PASSWORD is required", envPrefix)
	}
	if cfg.KubeContext != "" && len(cfg.KubeContexts) > 0 {
		return Config{}, fmt.Errorf("%sKUBE_CONTEXT cannot be combined with KUBE_CONTEXTS", envPrefix)
	}
	if cfg.InCluster && (cfg.Kubeconfig != "" || cfg.KubeContext != "" || len(cfg.KubeContexts) > 0) {
		return Config{}, fmt.Errorf("%sIN_CLUSTER cannot be combined with KUBECONFIG, KUBE_CONTEXT, or KUBE_CONTEXTS", envPrefix)
	}
	if cfg.SessionSecret == "" {
		secret, err := randomSecret()
		if err != nil {
			return Config{}, fmt.Errorf("generate session secret: %w", err)
		}
		cfg.SessionSecret = secret
		cfg.EphemeralSecret = true
	} else if len(cfg.SessionSecret) < 32 {
		return Config{}, fmt.Errorf("%sSESSION_SECRET must contain at least 32 characters", envPrefix)
	}

	return cfg, nil
}

func contextList() ([]string, error) {
	raw := strings.TrimSpace(os.Getenv(envPrefix + "KUBE_CONTEXTS"))
	if raw == "" {
		return nil, nil
	}
	seen := make(map[string]struct{})
	var result []string
	for _, item := range strings.Split(raw, ",") {
		contextName := strings.TrimSpace(item)
		if contextName == "" {
			return nil, fmt.Errorf("%sKUBE_CONTEXTS contains an empty context name", envPrefix)
		}
		if _, exists := seen[contextName]; exists {
			return nil, fmt.Errorf("%sKUBE_CONTEXTS contains duplicate context %q", envPrefix, contextName)
		}
		seen[contextName] = struct{}{}
		result = append(result, contextName)
	}
	return result, nil
}

func value(key, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(envPrefix + key)); value != "" {
		return value
	}
	return fallback
}

func boolean(key string, fallback bool) (bool, error) {
	raw := strings.TrimSpace(os.Getenv(envPrefix + key))
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		return false, fmt.Errorf("%s%s must be a boolean: %w", envPrefix, key, err)
	}
	return value, nil
}

func duration(key string, fallback time.Duration) (time.Duration, error) {
	raw := strings.TrimSpace(os.Getenv(envPrefix + key))
	if raw == "" {
		return fallback, nil
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		return 0, fmt.Errorf("%s%s must be a positive duration", envPrefix, key)
	}
	return value, nil
}

func randomSecret() (string, error) {
	buffer := make([]byte, 32)
	if _, err := rand.Read(buffer); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(buffer), nil
}
