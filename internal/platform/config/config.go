// Package config builds the process configuration (docs/framework/09 §1).
//
// Settings come from three places:
//   - environment variables: APP_ENV, connection strings and secrets only (Config fields
//     tagged `env`);
//   - the per-environment table in environments.go, selected by APP_ENV and never
//     overridable from the environment;
//   - code constants for everything that does not change between environments.
//
// Fields and variables are added in the roadmap phase that first reads them.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/caarlos0/env/v11"
)

// HTTPAddr is the listen address of every process (a constant, docs/framework/09 §1.3).
const HTTPAddr = ":8080"

// Env is the deployment environment. It is also the `env` label of every log line and
// metric (docs/framework/11 §2).
type Env string

const (
	EnvLocal      Env = "local"
	EnvDemo       Env = "demo"
	EnvProduction Env = "production"
)

// IsLocal reports whether developer-only features (/dev/* endpoints) may be enabled.
func (e Env) IsLocal() bool { return e == EnvLocal }

// UsesHTTPS reports whether the public endpoint is served over HTTPS, which enables
// Strict-Transport-Security (docs/framework/07 §5.1).
func (e Env) UsesHTTPS() bool { return e != EnvLocal }

// AllowsSeed reports whether `oneshort seed` (demo data) may run (docs/framework/09 §1).
func (e Env) AllowsSeed() bool { return e == EnvLocal || e == EnvDemo }

// Config is the validated configuration of one process.
type Config struct {
	AppEnv Env `env:"APP_ENV,required"`

	// Connection strings and secrets (docs/framework/09 §1.1).
	DBURL              string `env:"DB_URL,required"`
	MetricsBearerToken string `env:"METRICS_BEARER_TOKEN"`

	// Environment is the per-APP_ENV table entry (environments.go).
	Environment Environment `env:"-"`
}

// Load reads the environment variables, selects the environment table entry and
// validates the result. Any error must stop the process at startup.
func Load() (Config, error) {
	var c Config
	if err := env.Parse(&c); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	if err := c.resolve(); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (c *Config) resolve() error {
	e, ok := environments[c.AppEnv]
	if !ok {
		return fmt.Errorf("config: APP_ENV must be one of local|demo|production, got %q", c.AppEnv)
	}
	c.Environment = e
	return c.Validate()
}

// Validate checks every field. Startup must fail on any error.
func (c Config) Validate() error {
	var errs []error
	if _, ok := environments[c.AppEnv]; !ok {
		errs = append(errs, fmt.Errorf("APP_ENV must be one of local|demo|production, got %q", c.AppEnv))
	}
	if err := validateDBURL(c.DBURL); err != nil {
		errs = append(errs, err)
	}
	if !c.AppEnv.IsLocal() && c.MetricsBearerToken == "" {
		errs = append(errs, errors.New("METRICS_BEARER_TOKEN is required outside local"))
	}
	if err := c.Environment.Validate(c.AppEnv); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return fmt.Errorf("config: %w", errors.Join(errs...))
	}
	return nil
}

func validateDBURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		// Never echo the URL: it contains the password.
		return errors.New("DB_URL must be a postgres:// URL with a host")
	}
	return nil
}

// SlogLevel is the configured log level.
func (c Config) SlogLevel() slog.Level { return c.Environment.Log.Level }

// LogValue redacts every secret when the config is logged (docs/framework/07 §7).
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("app_env", string(c.AppEnv)),
		slog.String("db_url", "[redacted]"),
		slog.Bool("metrics_token_set", c.MetricsBearerToken != ""),
		slog.Int("db_max_conns", int(c.Environment.DB.MaxConns)),
		slog.String("http_allowed_origins", strings.Join(c.Environment.HTTP.AllowedOrigins, ",")),
		slog.Int("http_trusted_proxy_hops", c.Environment.HTTP.TrustedProxyHops),
		slog.String("log_level", c.Environment.Log.Level.String()),
	)
}

// String keeps fmt from printing secrets.
func (c Config) String() string { return c.LogValue().String() }

// GoString keeps %#v from printing secrets.
func (c Config) GoString() string { return c.String() }
