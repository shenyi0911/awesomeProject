package config_test

import (
	"strings"
	"testing"

	"algorithm-platform/internal/config"
)

func TestLoadRejectsReleaseWithoutToken(t *testing.T) {
	path := writeConfig(t, `
server:
  mode: release
repository:
  sql:
    dsn: "postgres://localhost/test"
fileStorage:
  s3:
    accessKey: "ak"
    secretKey: "sk"
`)

	_, err := config.Load(path)
	if err == nil {
		t.Fatal("Load with release mode and empty auth.token = nil error, want error")
	}
	if !strings.Contains(err.Error(), "auth.token") {
		t.Fatalf("error = %v, want mention of auth.token", err)
	}
}

func TestLoadAllowsDebugWithoutToken(t *testing.T) {
	path := writeConfig(t, `
server:
  mode: debug
repository:
  sql:
    dsn: "postgres://localhost/test"
fileStorage:
  s3:
    accessKey: "ak"
    secretKey: "sk"
`)

	if _, err := config.Load(path); err != nil {
		t.Fatalf("Load in debug without token: %v", err)
	}
}
