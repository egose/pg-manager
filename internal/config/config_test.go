package config

import (
	"strings"
	"testing"
	"time"
)

func TestLoadDefaults(t *testing.T) {
	t.Setenv("PGMANAGER__ADMIN_USERNAME", "admin")
	t.Setenv("PGMANAGER__ADMIN_PASSWORD", "a-test-password")

	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if cfg.ListenAddress != ":8080" || cfg.PrometheusQuery != "pg_up" {
		t.Fatalf("unexpected defaults: %+v", cfg)
	}
	if cfg.ActionTimeout != 5*time.Minute || cfg.KubeTimeout != 15*time.Second {
		t.Fatalf("unexpected timeouts: action=%s kube=%s", cfg.ActionTimeout, cfg.KubeTimeout)
	}
	if !cfg.EphemeralSecret || len(cfg.SessionSecret) < 32 {
		t.Fatal("expected an ephemeral session secret")
	}
}

func TestLoadRequiresAdminCredentials(t *testing.T) {
	t.Setenv("PGMANAGER__ADMIN_USERNAME", "")
	t.Setenv("PGMANAGER__ADMIN_PASSWORD", "")
	if _, err := Load(); err == nil || !strings.Contains(err.Error(), "ADMIN_USERNAME") {
		t.Fatalf("Load() error = %v", err)
	}
}

func TestLoadMultipleContexts(t *testing.T) {
	t.Setenv("PGMANAGER__ADMIN_USERNAME", "admin")
	t.Setenv("PGMANAGER__ADMIN_PASSWORD", "a-test-password")
	t.Setenv("PGMANAGER__KUBE_CONTEXTS", "gold, golddr")
	cfg, err := Load()
	if err != nil {
		t.Fatalf("Load() error = %v", err)
	}
	if len(cfg.KubeContexts) != 2 || cfg.KubeContexts[0] != "gold" || cfg.KubeContexts[1] != "golddr" {
		t.Fatalf("KubeContexts = %v", cfg.KubeContexts)
	}
}

func TestLoadRejectsSingularAndPluralContexts(t *testing.T) {
	t.Setenv("PGMANAGER__ADMIN_USERNAME", "admin")
	t.Setenv("PGMANAGER__ADMIN_PASSWORD", "a-test-password")
	t.Setenv("PGMANAGER__KUBE_CONTEXT", "gold")
	t.Setenv("PGMANAGER__KUBE_CONTEXTS", "golddr")
	if _, err := Load(); err == nil {
		t.Fatal("expected singular and plural context settings to fail")
	}
}

func TestLoadRejectsDuplicateContexts(t *testing.T) {
	t.Setenv("PGMANAGER__ADMIN_USERNAME", "admin")
	t.Setenv("PGMANAGER__ADMIN_PASSWORD", "a-test-password")
	t.Setenv("PGMANAGER__KUBE_CONTEXTS", "gold,gold")
	if _, err := Load(); err == nil {
		t.Fatal("expected duplicate contexts to fail")
	}
}

func TestLoadRejectsMixedKubernetesConfiguration(t *testing.T) {
	t.Setenv("PGMANAGER__ADMIN_USERNAME", "admin")
	t.Setenv("PGMANAGER__ADMIN_PASSWORD", "a-test-password")
	t.Setenv("PGMANAGER__IN_CLUSTER", "true")
	t.Setenv("PGMANAGER__KUBE_CONTEXT", "gold")
	if _, err := Load(); err == nil {
		t.Fatal("expected mixed Kubernetes configuration to fail")
	}
}
