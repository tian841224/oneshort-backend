package config_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-server/internal/platform/config"
)

func setEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func TestLoad_LocalDefaults(t *testing.T) {
	setEnv(t, map[string]string{"APP_ENV": "local", "DB_URL": "postgres://x"})

	c, err := config.Load()

	require.NoError(t, err)
	require.Equal(t, ":8080", c.HTTPAddr)
	require.Equal(t, "Asia/Taipei", c.GameLocation().String())
	require.EqualValues(t, 20, c.DBMaxConns)
}

func TestLoad_ProductionRequiresMetricsToken(t *testing.T) {
	setEnv(t, map[string]string{"APP_ENV": "production", "DB_URL": "postgres://x"})

	_, err := config.Load()

	require.ErrorContains(t, err, "METRICS_BEARER_TOKEN")
}

func TestLoad_RejectsBadValues(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":              "prod",
		"DB_URL":               "postgres://x",
		"GAME_TIMEZONE":        "Mars/Base",
		"HTTP_TRUSTED_PROXIES": "not-a-cidr",
		"LOG_LEVEL":            "loud",
	})

	_, err := config.Load()

	require.ErrorContains(t, err, "APP_ENV")
	require.ErrorContains(t, err, "GAME_TIMEZONE")
	require.ErrorContains(t, err, "HTTP_TRUSTED_PROXIES")
	require.ErrorContains(t, err, "LOG_LEVEL")
}

func TestLoad_NormalizesOrigins(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":              "local",
		"DB_URL":               "postgres://x",
		"HTTP_ALLOWED_ORIGINS": " https://a.example/ ,https://b.example",
	})

	c, err := config.Load()

	require.NoError(t, err)
	require.Equal(t, []string{"https://a.example", "https://b.example"}, c.HTTPAllowedOrigins)
}
