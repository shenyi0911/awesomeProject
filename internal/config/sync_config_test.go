package config_test

import (
	"strings"
	"testing"
	"time"

	"algorithm-platform/internal/config"
)

func baseSyncConfig(extra string) string {
	return `
repository:
  sql:
    dsn: "postgres://localhost/test"
fileStorage:
  s3:
    accessKey: ak
    secretKey: sk
auth:
  token: t
` + extra
}

func TestDeployModeDefaultsToCentral(t *testing.T) {
	cfg, err := config.Load(writeConfig(t, baseSyncConfig("")))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Deploy.Mode != "central" {
		t.Fatalf("Deploy.Mode = %q, want central", cfg.Deploy.Mode)
	}
	if cfg.Sync.Timeout.D() != 8*time.Minute {
		t.Fatalf("Sync.Timeout = %v, want 8m", cfg.Sync.Timeout.D())
	}
	if cfg.Sync.Concurrency != 4 {
		t.Fatalf("Sync.Concurrency = %d, want 4", cfg.Sync.Concurrency)
	}
}

func TestOfflineModeRequiresCentralURL(t *testing.T) {
	_, err := config.Load(writeConfig(t, baseSyncConfig("deploy:\n  mode: offline\n")))
	if err == nil || !strings.Contains(err.Error(), "sync.centralURL is required") {
		t.Fatalf("Load error = %v, want missing centralURL", err)
	}
}

func TestOfflineModeRejectsNonHTTPCentralURL(t *testing.T) {
	_, err := config.Load(writeConfig(t, baseSyncConfig(`
deploy:
  mode: offline
sync:
  centralURL: ftp://central.example.com
`)))
	if err == nil || !strings.Contains(err.Error(), "absolute http(s) URL") {
		t.Fatalf("Load error = %v, want invalid URL scheme", err)
	}
}

func TestOfflineModeAcceptsCentralURL(t *testing.T) {
	cfg, err := config.Load(writeConfig(t, baseSyncConfig(`
deploy:
  mode: offline
sync:
  centralURL: https://central.example.com
  token: sync-secret
  timeout: 3m
  concurrency: 2
`)))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Deploy.Mode != "offline" {
		t.Fatalf("Deploy.Mode = %q, want offline", cfg.Deploy.Mode)
	}
	if cfg.Sync.CentralURL != "https://central.example.com" || cfg.Sync.Token != "sync-secret" {
		t.Fatalf("Sync = %+v", cfg.Sync)
	}
	if cfg.Sync.Timeout.D() != 3*time.Minute || cfg.Sync.Concurrency != 2 {
		t.Fatalf("Sync timeout/concurrency = %v/%d", cfg.Sync.Timeout.D(), cfg.Sync.Concurrency)
	}
}

func TestInvalidDeployModeRejected(t *testing.T) {
	_, err := config.Load(writeConfig(t, baseSyncConfig("deploy:\n  mode: edge\n")))
	if err == nil || !strings.Contains(err.Error(), "invalid deploy.mode") {
		t.Fatalf("Load error = %v, want invalid deploy.mode", err)
	}
}

func TestCentralModeRequiresAuthToken(t *testing.T) {
	raw := strings.Replace(baseSyncConfig(""), "  token: t\n", "", 1)
	_, err := config.Load(writeConfig(t, raw))
	if err == nil || !strings.Contains(err.Error(), "auth.token is required in central mode") {
		t.Fatalf("Load error = %v, want missing auth.token in central mode", err)
	}
}

func TestCentralModeAllowsUnauthenticatedOptOut(t *testing.T) {
	raw := strings.Replace(baseSyncConfig(""), "  token: t\n", "  token: \"\"\n", 1)
	raw += "sync:\n  allowUnauthenticated: true\n"
	cfg, err := config.Load(writeConfig(t, raw))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Deploy.Mode != "central" || !cfg.Sync.AllowUnauthenticated {
		t.Fatalf("Deploy/Sync = %q/%v", cfg.Deploy.Mode, cfg.Sync.AllowUnauthenticated)
	}
}
