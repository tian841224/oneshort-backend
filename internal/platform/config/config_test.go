// 用途：config 的單元測試，驗證各環境載入、必要欄位檢查，以及機密不會被印出來。

package config_test

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const localDBURL = "postgres://oneshort:s3cret@localhost:54329/oneshort?sslmode=disable"

const localRedisURL = "redis://:r3dispass@localhost:6379/0"

// testPartyPasswordKeys 是一把 32 位元組全為 'a' 的測試用金鑰。
const testPartyPasswordKeys = "k1:YWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWFhYWE="

// setEnv 先清空相關環境變數，再設定這次測試要用的值（測試結束自動還原）。
func setEnv(t *testing.T, kv map[string]string) {
	t.Helper()
	for _, k := range []string{
		"APP_ENV", "DB_URL", "REDIS_URL", "PIN_PEPPER", "PARTY_PASSWORD_KEYS",
		"DISCORD_CLIENT_ID", "DISCORD_CLIENT_SECRET", "METRICS_BEARER_TOKEN",
		"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_HEADERS",
		"ONESHORT_LOCAL_TLS_CERT_FILE", "ONESHORT_LOCAL_TLS_KEY_FILE",
		"TELEGRAM_BOT_TOKEN", "TELEGRAM_WEBHOOK_SECRET", "TELEGRAM_BOT_USERNAME", "TELEGRAM_ADMIN_USER_ID",
	} {
		t.Setenv(k, "")
	}
	// 多數測試不關心隊伍密碼金鑰，先放一組合法的預設值；要測缺少或錯誤時在 kv 明確覆蓋。
	t.Setenv("PARTY_PASSWORD_KEYS", testPartyPasswordKeys)
	for k, v := range kv {
		t.Setenv(k, v)
	}
}

func TestLoad_LocalUsesLocalEnvironment(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":               "local",
		"DB_URL":                localDBURL,
		"REDIS_URL":             localRedisURL,
		"PIN_PEPPER":            "local-pepper",
		"DISCORD_CLIENT_ID":     "discord-client-id",
		"DISCORD_CLIENT_SECRET": "discord-client-secret",
	})

	c, err := config.Load()

	require.NoError(t, err)
	require.EqualValues(t, 20, c.Environment.DB.MaxConns)
	require.Equal(t, []string{"http://localhost:3000"}, c.Environment.HTTP.AllowedOrigins)
	require.Equal(t, "http://localhost:3000/auth/discord/callback", c.Environment.Discord.RedirectURL)
	require.Zero(t, c.Environment.HTTP.TrustedProxyHops)
	require.Equal(t, slog.LevelDebug, c.SlogLevel())
	require.True(t, c.AppEnv.IsLocal())
	require.False(t, c.AppEnv.UsesHTTPS())
}

func TestLoad_LocalTLSUsesOnlyHTTPSOrigin(t *testing.T) {
	testkit.SetLocalTLSEnv(t)
	dir := filepath.Dir(os.Getenv("ONESHORT_LOCAL_TLS_CERT_FILE"))

	c, err := config.Load()
	require.NoError(t, err)
	require.NotNil(t, c.LocalTLS)
	require.Equal(t, []string{"https://localhost:3000"}, c.Environment.HTTP.AllowedOrigins)
	require.Equal(t, "https://localhost:3000/auth/discord/callback", c.Environment.Discord.RedirectURL)
	require.Zero(t, c.Environment.HTTP.TrustedProxyHops)
	require.NotContains(t, c.String(), dir)

	t.Setenv("ONESHORT_LOCAL_TLS_CERT_FILE", "")
	t.Setenv("ONESHORT_LOCAL_TLS_KEY_FILE", "")
	plain, err := config.Load()
	require.NoError(t, err)
	require.Nil(t, plain.LocalTLS)
	require.Equal(t, []string{"http://localhost:3000"}, plain.Environment.HTTP.AllowedOrigins)
	require.Equal(t, "http://localhost:3000/auth/discord/callback", plain.Environment.Discord.RedirectURL)
}

func TestLoad_RejectsMismatchedLocalTLSKey(t *testing.T) {
	testkit.SetLocalTLSEnv(t)
	_, err := config.Load()
	require.NoError(t, err)

	other, err := rsa.GenerateKey(rand.Reader, 2048)
	require.NoError(t, err)
	key, err := x509.MarshalPKCS8PrivateKey(other)
	require.NoError(t, err)
	keyFile := filepath.Join(t.TempDir(), "other-key.pem")
	require.NoError(t, os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: key}), 0o600))
	t.Setenv("ONESHORT_LOCAL_TLS_KEY_FILE", keyFile)

	_, err = config.Load()
	require.EqualError(t, err, "config: 本機 TLS 憑證或私鑰無法讀取、格式錯誤或不相符")
}

func TestLoad_RejectsInvalidLocalTLS(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "invalid.pem")
	missing := filepath.Join(dir, "missing.pem")
	require.NoError(t, os.WriteFile(bad, []byte("invalid-tls-material"), 0o600))

	for name, tc := range map[string]struct {
		env, cert, key, want string
	}{
		"no cert":      {"local", "", bad, "ONESHORT_LOCAL_TLS_CERT_FILE"},
		"no key":       {"local", bad, "", "ONESHORT_LOCAL_TLS_KEY_FILE"},
		"missing file": {"local", bad, missing, "TLS"},
		"invalid PEM":  {"local", bad, bad, "TLS"},
		"demo":         {"demo", bad, bad, "APP_ENV=local"},
		"production":   {"production", bad, bad, "APP_ENV=local"},
	} {
		t.Run(name, func(t *testing.T) {
			setEnv(t, map[string]string{
				"APP_ENV":                      tc.env,
				"DB_URL":                       localDBURL,
				"REDIS_URL":                    localRedisURL,
				"PIN_PEPPER":                   "pepper",
				"DISCORD_CLIENT_ID":            "discord-client-id",
				"DISCORD_CLIENT_SECRET":        "discord-client-secret",
				"METRICS_BEARER_TOKEN":         "token",
				"ONESHORT_LOCAL_TLS_CERT_FILE": tc.cert,
				"ONESHORT_LOCAL_TLS_KEY_FILE":  tc.key,
			})

			_, err := config.Load()
			require.ErrorContains(t, err, tc.want)
			require.NotContains(t, err.Error(), dir)
			require.NotContains(t, err.Error(), "invalid-tls-material")
		})
	}
}

func TestLoad_EveryEnvironmentIsValid(t *testing.T) {
	for _, name := range []string{"local", "demo", "production"} {
		t.Run(name, func(t *testing.T) {
			setEnv(t, map[string]string{
				"APP_ENV":               name,
				"DB_URL":                localDBURL,
				"REDIS_URL":             localRedisURL,
				"PIN_PEPPER":            "pepper",
				"DISCORD_CLIENT_ID":     "discord-client-id",
				"DISCORD_CLIENT_SECRET": "discord-client-secret",
				"METRICS_BEARER_TOKEN":  "token",
			})

			c, err := config.Load()

			require.NoError(t, err)
			require.Equal(t, config.Env(name), c.AppEnv)
			require.Contains(t, c.String(), "otlp_enabled=false")
			require.Equal(t, name == "demo", c.Environment.OTel.LogsOTLP)
			auth, err := c.OTLPAuthorization()
			require.NoError(t, err)
			require.Empty(t, auth)

			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "https://collector.example:4318/edge/otlp")
			t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "authorization=Basic%20dTp+Pw==")
			c, err = config.Load()
			require.NoError(t, err)
			require.Equal(t, "https://collector.example:4318/edge/otlp", c.OTLPEndpoint)
			auth, err = c.OTLPAuthorization()
			require.NoError(t, err)
			if name == "local" {
				require.Empty(t, auth)
				require.Contains(t, c.String(), "otlp_enabled=false")
			} else {
				require.Equal(t, "Basic dTp+Pw==", auth)
				require.Contains(t, c.String(), "otlp_enabled=true")
			}
		})
	}
}

func TestLoad_RejectsUnknownAppEnv(t *testing.T) {
	for _, name := range []string{"", "staging", "test", "Production"} {
		t.Run(name, func(t *testing.T) {
			setEnv(t, map[string]string{
				"APP_ENV":               name,
				"DB_URL":                localDBURL,
				"REDIS_URL":             localRedisURL,
				"PIN_PEPPER":            "pepper",
				"DISCORD_CLIENT_ID":     "discord-client-id",
				"DISCORD_CLIENT_SECRET": "discord-client-secret",
			})

			_, err := config.Load()

			require.Error(t, err)
		})
	}
}

func TestLoad_RequiresDBURL(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":               "local",
		"REDIS_URL":             localRedisURL,
		"PIN_PEPPER":            "pepper",
		"DISCORD_CLIENT_ID":     "discord-client-id",
		"DISCORD_CLIENT_SECRET": "discord-client-secret",
	})

	_, err := config.Load()

	require.Error(t, err)
}

func TestLoad_RejectsMalformedDBURLWithoutEchoingIt(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":               "local",
		"DB_URL":                "mysql://user:hunter2@db/x",
		"REDIS_URL":             localRedisURL,
		"PIN_PEPPER":            "pepper",
		"DISCORD_CLIENT_ID":     "discord-client-id",
		"DISCORD_CLIENT_SECRET": "discord-client-secret",
	})

	_, err := config.Load()

	require.Error(t, err)
	require.NotContains(t, err.Error(), "hunter2")
}

func TestLoad_RequiresRedisURL(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":               "local",
		"DB_URL":                localDBURL,
		"PIN_PEPPER":            "pepper",
		"DISCORD_CLIENT_ID":     "discord-client-id",
		"DISCORD_CLIENT_SECRET": "discord-client-secret",
	})

	_, err := config.Load()

	require.ErrorContains(t, err, "REDIS_URL")
}

func TestLoad_RejectsMalformedRedisURLWithoutEchoingIt(t *testing.T) {
	for _, raw := range []string{"http://:hunter2@cache:6379", "redis://:hunter2@", "hunter2"} {
		t.Run(raw, func(t *testing.T) {
			setEnv(t, map[string]string{
				"APP_ENV":               "local",
				"DB_URL":                localDBURL,
				"REDIS_URL":             raw,
				"PIN_PEPPER":            "pepper",
				"DISCORD_CLIENT_ID":     "discord-client-id",
				"DISCORD_CLIENT_SECRET": "discord-client-secret",
			})

			_, err := config.Load()

			require.ErrorContains(t, err, "REDIS_URL")
			require.NotContains(t, err.Error(), "hunter2")
		})
	}
}

func TestLoad_RequiresPINPepper(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":               "local",
		"DB_URL":                localDBURL,
		"REDIS_URL":             localRedisURL,
		"DISCORD_CLIENT_ID":     "discord-client-id",
		"DISCORD_CLIENT_SECRET": "discord-client-secret",
	})

	_, err := config.Load()

	require.ErrorContains(t, err, "PIN_PEPPER")
}

func TestLoad_RequiresDiscordCredentials(t *testing.T) {
	t.Run("missing client id", func(t *testing.T) {
		setEnv(t, map[string]string{
			"APP_ENV":               "local",
			"DB_URL":                localDBURL,
			"REDIS_URL":             localRedisURL,
			"PIN_PEPPER":            "pepper",
			"DISCORD_CLIENT_SECRET": "discord-client-secret",
		})

		_, err := config.Load()

		require.ErrorContains(t, err, "DISCORD_CLIENT_ID")
	})

	t.Run("missing client secret", func(t *testing.T) {
		setEnv(t, map[string]string{
			"APP_ENV":           "local",
			"DB_URL":            localDBURL,
			"REDIS_URL":         localRedisURL,
			"PIN_PEPPER":        "pepper",
			"DISCORD_CLIENT_ID": "discord-client-id",
		})

		_, err := config.Load()

		require.ErrorContains(t, err, "DISCORD_CLIENT_SECRET")
	})
}

func TestLoad_RequiresMetricsTokenOutsideLocal(t *testing.T) {
	for _, name := range []string{"demo", "production"} {
		t.Run(name, func(t *testing.T) {
			setEnv(t, map[string]string{
				"APP_ENV":               name,
				"DB_URL":                localDBURL,
				"REDIS_URL":             localRedisURL,
				"PIN_PEPPER":            "pepper",
				"DISCORD_CLIENT_ID":     "discord-client-id",
				"DISCORD_CLIENT_SECRET": "discord-client-secret",
			})

			_, err := config.Load()

			require.ErrorContains(t, err, "METRICS_BEARER_TOKEN")
		})
	}
}

func TestLoad_RejectsInvalidOTLPWithoutEchoingIt(t *testing.T) {
	const endpoint = "https://collector.example/otlp"
	const header = "Authorization=Bearer%20sample-value"
	setEnv(t, map[string]string{
		"APP_ENV": "demo", "DB_URL": localDBURL, "REDIS_URL": localRedisURL, "PIN_PEPPER": "test",
		"DISCORD_CLIENT_ID": "id", "DISCORD_CLIENT_SECRET": "secret", "METRICS_BEARER_TOKEN": "token",
		"OTEL_EXPORTER_OTLP_ENDPOINT": endpoint, "OTEL_EXPORTER_OTLP_HEADERS": header,
	})
	for _, tc := range []struct{ key, value string }{
		{"ENDPOINT", ""},
		{"ENDPOINT", "http://collector.example"},
		{"ENDPOINT", "https://:443"},
		{"ENDPOINT", "https://collector.example:abc"},
		{"ENDPOINT", "https://collector.example:65536"},
		{"ENDPOINT", "https://sample-value@collector.example"},
		{"ENDPOINT", endpoint + "?key=sample-value"},
		{"ENDPOINT", endpoint + "#sample-value"},
		{"ENDPOINT", endpoint + "/v1/traces"},
		{"ENDPOINT", endpoint + "/v1/logs/"},
		{"ENDPOINT", endpoint + "/v1/metrics"},
		{"HEADERS", ""},
		{"HEADERS", "Authorization=Bearer%20"},
		{"HEADERS", "Authorization=Basic%20invalid"},
		{"HEADERS", "X-Other=sample-value"},
		{"HEADERS", header + "," + header},
		{"HEADERS", header + "%2CX-Other=sample-value"},
		{"HEADERS", header + "%0D%0A"},
		{"HEADERS", header + "%ZZ"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			key := "OTEL_EXPORTER_OTLP_" + tc.key
			t.Setenv(key, tc.value)
			_, err := config.Load()
			require.ErrorContains(t, err, key)
			require.NotContains(t, err.Error(), "collector.example")
			require.NotContains(t, err.Error(), "sample-value")
		})
	}
	t.Setenv("APP_ENV", "local")
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "")
	_, err := config.Load()
	require.ErrorContains(t, err, "OTEL_EXPORTER_OTLP_HEADERS")
	_, err = config.LoadDB()
	require.NoError(t, err)
	_, err = config.LoadSeed()
	require.NoError(t, err)
}

func TestLoad_Telegram(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV": "local", "DB_URL": localDBURL, "REDIS_URL": localRedisURL, "PIN_PEPPER": "test",
		"DISCORD_CLIENT_ID": "id", "DISCORD_CLIENT_SECRET": "secret",
		"TELEGRAM_BOT_TOKEN": "31415:local_example", "TELEGRAM_WEBHOOK_SECRET": "test-secret_7",
		"TELEGRAM_BOT_USERNAME": "Sample_Bot", "TELEGRAM_ADMIN_USER_ID": "4503599627370495",
	})
	cfg, err := config.Load()
	require.NoError(t, err)
	for _, out := range []string{cfg.LogValue().String(), cfg.String(), fmt.Sprintf("%v %+v %#v", cfg, cfg, cfg)} {
		for _, raw := range []string{"local_example", "test-secret_7", "4503599627370495", "Sample_Bot"} {
			require.NotContains(t, out, raw)
		}
	}
	for _, tc := range []struct{ key, value string }{
		{"TELEGRAM_BOT_TOKEN", "test/invalid"},
		{"TELEGRAM_WEBHOOK_SECRET", ""},
		{"TELEGRAM_WEBHOOK_SECRET", "test-secret_7."},
		{"TELEGRAM_WEBHOOK_SECRET", strings.Repeat("s", 257)},
		{"TELEGRAM_BOT_USERNAME", ""},
		{"TELEGRAM_BOT_USERNAME", "@Sample_Bot"},
		{"TELEGRAM_ADMIN_USER_ID", ""},
		{"TELEGRAM_ADMIN_USER_ID", "-321"},
		{"TELEGRAM_ADMIN_USER_ID", "0"},
		{"TELEGRAM_ADMIN_USER_ID", "4503599627370496"},
		{"TELEGRAM_ADMIN_USER_ID", "1234,5678"},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Setenv(tc.key, tc.value)
			_, err := config.Load()
			require.ErrorContains(t, err, tc.key)
			if tc.value != "" {
				require.NotContains(t, err.Error(), tc.value)
			}
		})
	}
	t.Setenv("TELEGRAM_WEBHOOK_SECRET", strings.Repeat("s", 256))
	_, err = config.Load()
	require.NoError(t, err)
	t.Setenv("TELEGRAM_BOT_TOKEN", "")
	t.Setenv("TELEGRAM_ADMIN_USER_ID", "")
	_, err = config.Load()
	require.NoError(t, err)
}

func TestEnv_SeedOnlyInLocalAndDemo(t *testing.T) {
	require.True(t, config.EnvLocal.AllowsSeed())
	require.True(t, config.EnvDemo.AllowsSeed())
	require.False(t, config.EnvProduction.AllowsSeed())
}

func TestConfig_LogValueRedactsSecrets(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":                     "demo",
		"DB_URL":                      localDBURL,
		"REDIS_URL":                   localRedisURL,
		"PIN_PEPPER":                  "pepper-secret",
		"DISCORD_CLIENT_ID":           "discord-client-id",
		"DISCORD_CLIENT_SECRET":       "discord-secret-value",
		"METRICS_BEARER_TOKEN":        "metrics-secret",
		"OTEL_EXPORTER_OTLP_ENDPOINT": "https://collector.example/otlp",
		"OTEL_EXPORTER_OTLP_HEADERS":  "Authorization=Bearer sample-value",
	})
	c, err := config.Load()
	require.NoError(t, err)
	auth, err := c.OTLPAuthorization()
	require.NoError(t, err)
	require.Equal(t, "Bearer sample-value", auth)

	for _, out := range []string{c.LogValue().String(), c.String(), fmt.Sprintf("%v %+v %#v", c, c, c)} {
		require.NotContains(t, out, "s3cret")
		require.NotContains(t, out, "r3dispass")
		require.NotContains(t, out, "pepper-secret")
		require.NotContains(t, out, "discord-secret-value")
		require.NotContains(t, out, "metrics-secret")
		require.NotContains(t, out, "collector.example")
		require.NotContains(t, out, "sample-value")
	}
}

func TestEnvironment_ValidateRejectsBadOrigins(t *testing.T) {
	cases := map[string]struct {
		env    config.Env
		origin string
	}{
		"trailing slash":     {config.EnvLocal, "http://localhost:3000/"},
		"path":               {config.EnvDemo, "https://demo.example.com/app"},
		"plain http in demo": {config.EnvDemo, "http://demo.example.com"},
		"not a url":          {config.EnvProduction, "app.example.com"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := config.Environment{
				DB:      config.DBSettings{MaxConns: 1},
				HTTP:    config.HTTPSettings{AllowedOrigins: []string{tc.origin}},
				Discord: config.DiscordSettings{RedirectURL: "https://example.com/auth/discord/callback"},
			}

			require.Error(t, e.Validate(tc.env))
		})
	}
}

func TestEnvironment_ValidateRejectsBadDiscordRedirectURLs(t *testing.T) {
	cases := map[string]struct {
		env         config.Env
		redirectURL string
	}{
		"empty":              {config.EnvLocal, ""},
		"missing path":       {config.EnvLocal, "http://localhost:3000"},
		"root path":          {config.EnvLocal, "http://localhost:3000/"},
		"with query":         {config.EnvDemo, "https://demo.example.com/auth/discord/callback?a=1"},
		"with fragment":      {config.EnvDemo, "https://demo.example.com/auth/discord/callback#frag"},
		"plain http in demo": {config.EnvDemo, "http://demo.example.com/auth/discord/callback"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			e := config.Environment{
				DB:      config.DBSettings{MaxConns: 1},
				HTTP:    config.HTTPSettings{AllowedOrigins: []string{"https://example.com"}},
				Discord: config.DiscordSettings{RedirectURL: tc.redirectURL},
			}

			require.Error(t, e.Validate(tc.env))
		})
	}
}

func TestLoadDB_RequiresOnlyAppEnvAndDBURL(t *testing.T) {
	for _, name := range []string{"local", "demo", "production"} {
		t.Run(name, func(t *testing.T) {
			setEnv(t, map[string]string{"APP_ENV": name, "DB_URL": localDBURL})

			c, err := config.LoadDB()

			require.NoError(t, err, "migrate 與 seed-catalog 不需要 REDIS_URL 與 METRICS_BEARER_TOKEN")
			require.Equal(t, config.Env(name), c.AppEnv)
			require.Positive(t, c.Environment.DB.MaxConns)
		})
	}
}

func TestLoadDB_RejectsMissingOrMalformedDBURLWithoutEchoingIt(t *testing.T) {
	setEnv(t, map[string]string{"APP_ENV": "local"})
	_, err := config.LoadDB()
	require.Error(t, err)

	setEnv(t, map[string]string{"APP_ENV": "local", "DB_URL": "mysql://user:hunter2@db/x"})
	_, err = config.LoadDB()
	require.ErrorContains(t, err, "DB_URL")
	require.NotContains(t, err.Error(), "hunter2")

	setEnv(t, map[string]string{"APP_ENV": "staging", "DB_URL": localDBURL})
	_, err = config.LoadDB()
	require.ErrorContains(t, err, "APP_ENV")
}

func TestLoadDB_RejectsSupabaseTransactionPoolerWithoutEchoingIt(t *testing.T) {
	const pooler = "postgres://postgres.abcd:hunter2@aws-0-ap-northeast-1.pooler.supabase.com"
	for _, raw := range []string{
		pooler + ":6543/postgres?sslmode=require",
		"postgresql://postgres.abcd:hunter2@AWS-0-AP-NORTHEAST-1.POOLER.SUPABASE.COM:6543/postgres",
	} {
		setEnv(t, map[string]string{"APP_ENV": "local", "DB_URL": raw})
		_, err := config.LoadDB()
		require.ErrorContains(t, err, "DB_URL", raw)
		require.ErrorContains(t, err, "Session pooler", raw)
		require.NotContains(t, err.Error(), "hunter2")
		require.NotContains(t, err.Error(), "abcd")
	}

	// 同一主機的 Session pooler（5432）與其他主機的 6543 都允許。
	for _, raw := range []string{
		pooler + ":5432/postgres?sslmode=require",
		"postgres://oneshort:s3cret@db.example.com:6543/oneshort",
		"postgres://oneshort:s3cret@pooler.supabase.com.example.net:6543/oneshort",
	} {
		setEnv(t, map[string]string{"APP_ENV": "local", "DB_URL": raw})
		_, err := config.LoadDB()
		require.NoError(t, err, raw)
	}
}

func TestDBConfig_LogValueRedactsDBURL(t *testing.T) {
	setEnv(t, map[string]string{"APP_ENV": "demo", "DB_URL": localDBURL})
	c, err := config.LoadDB()
	require.NoError(t, err)

	for _, out := range []string{c.LogValue().String(), c.String(), fmt.Sprintf("%v %+v %#v", c, c, c)} {
		require.NotContains(t, out, "s3cret")
	}
}

func TestLoadSeed_AllowsLocalAndDemoWithoutRedisOrDiscord(t *testing.T) {
	for _, name := range []string{"local", "demo"} {
		t.Run(name, func(t *testing.T) {
			setEnv(t, map[string]string{
				"APP_ENV":    name,
				"DB_URL":     localDBURL,
				"PIN_PEPPER": "seed-pepper",
			})

			c, err := config.LoadSeed()

			require.NoError(t, err)
			require.Equal(t, config.Env(name), c.AppEnv)
			require.Equal(t, "seed-pepper", c.PINPepper)
			require.Positive(t, c.Environment.DB.MaxConns)
		})
	}
}

func TestLoadSeed_RejectsProductionAndMissingPINPepper(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":    "production",
		"DB_URL":     localDBURL,
		"PIN_PEPPER": "seed-pepper",
	})
	_, err := config.LoadSeed()
	require.ErrorContains(t, err, "local")

	setEnv(t, map[string]string{
		"APP_ENV": "local",
		"DB_URL":  localDBURL,
	})
	_, err = config.LoadSeed()
	require.ErrorContains(t, err, "PIN_PEPPER")
}

func TestSeedConfig_LogValueRedactsSecrets(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":    "demo",
		"DB_URL":     localDBURL,
		"PIN_PEPPER": "seed-pepper-secret",
	})
	c, err := config.LoadSeed()
	require.NoError(t, err)

	for _, out := range []string{c.LogValue().String(), c.String(), fmt.Sprintf("%v %+v %#v", c, c, c)} {
		require.NotContains(t, out, "s3cret")
		require.NotContains(t, out, "seed-pepper-secret")
	}
}

func TestLoad_RequiresValidPartyPasswordKeys(t *testing.T) {
	base := map[string]string{
		"APP_ENV":               "local",
		"DB_URL":                localDBURL,
		"REDIS_URL":             localRedisURL,
		"PIN_PEPPER":            "pepper",
		"DISCORD_CLIENT_ID":     "discord-client-id",
		"DISCORD_CLIENT_SECRET": "discord-client-secret",
	}
	for name, value := range map[string]string{"missing": "", "malformed": "not-a-keyring-secret-value"} {
		t.Run(name, func(t *testing.T) {
			kv := map[string]string{"PARTY_PASSWORD_KEYS": value}
			for k, v := range base {
				kv[k] = v
			}
			setEnv(t, kv)

			_, err := config.Load()

			require.ErrorContains(t, err, "PARTY_PASSWORD_KEYS")
			if value != "" {
				require.NotContains(t, err.Error(), value)
			}
		})
	}
}

func TestConfig_LogValueDoesNotExposePartyPasswordKeys(t *testing.T) {
	setEnv(t, map[string]string{
		"APP_ENV":               "local",
		"DB_URL":                localDBURL,
		"REDIS_URL":             localRedisURL,
		"PIN_PEPPER":            "pepper",
		"DISCORD_CLIENT_ID":     "discord-client-id",
		"DISCORD_CLIENT_SECRET": "discord-client-secret",
	})
	c, err := config.Load()
	require.NoError(t, err)

	for _, out := range []string{c.LogValue().String(), c.String(), fmt.Sprintf("%v %+v %#v", c, c, c)} {
		require.NotContains(t, out, "YWFhYWFh")
	}
}
