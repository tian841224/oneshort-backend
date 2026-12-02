// Package config loads deployment settings from environment variables.
//
// Only deployment concerns belong here (addresses, connection strings, secrets,
// external services, cookie SameSite, logging). Business and security parameters
// are code constants in their owning package (docs/framework/09 §1).
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/caarlos0/env/v11"
)

// Env is the deployment environment.
type Env string

const (
	EnvLocal      Env = "local"
	EnvTest       Env = "test"
	EnvStaging    Env = "staging"
	EnvProduction Env = "production"
)

// IsDevelopment reports whether developer-only features may be enabled.
func (e Env) IsDevelopment() bool { return e == EnvLocal || e == EnvTest }

// Config holds every environment-provided setting. Add fields here (and to
// .env.example and docs/framework/09 §1) in the phase that first needs them.
type Config struct {
	AppEnv       Env    `env:"APP_ENV,required"`
	HTTPAddr     string `env:"HTTP_ADDR" envDefault:":8080"`
	GameTimezone string `env:"GAME_TIMEZONE" envDefault:"Asia/Taipei"`

	HTTPAllowedOrigins []string `env:"HTTP_ALLOWED_ORIGINS" envSeparator:","`
	HTTPTrustedProxies []string `env:"HTTP_TRUSTED_PROXIES" envSeparator:","`

	DBURL      string `env:"DB_URL,required"`
	DBMaxConns int32  `env:"DB_MAX_CONNS" envDefault:"20"`

	LogLevel           string `env:"LOG_LEVEL" envDefault:"info"`
	MetricsBearerToken string `env:"METRICS_BEARER_TOKEN"`

	// Derived by Validate.
	gameLocation   *time.Location
	trustedProxies []netip.Prefix
	logLevel       slog.Level
}

// Load parses the environment and validates the result.
func Load() (Config, error) {
	var c Config
	if err := env.Parse(&c); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// Validate checks values and computes derived fields. Startup must fail on any error.
func (c *Config) Validate() error {
	var errs []error
	switch c.AppEnv {
	case EnvLocal, EnvTest, EnvStaging, EnvProduction:
	default:
		errs = append(errs, fmt.Errorf("APP_ENV must be local|test|staging|production, got %q", c.AppEnv))
	}
	loc, err := time.LoadLocation(c.GameTimezone)
	if err != nil {
		errs = append(errs, fmt.Errorf("GAME_TIMEZONE: %w", err))
	}
	c.gameLocation = loc
	c.trustedProxies = nil
	for _, raw := range c.HTTPTrustedProxies {
		raw = strings.TrimSpace(raw)
		if raw == "" {
			continue
		}
		p, err := netip.ParsePrefix(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("HTTP_TRUSTED_PROXIES: %w", err))
			continue
		}
		c.trustedProxies = append(c.trustedProxies, p)
	}
	for i, o := range c.HTTPAllowedOrigins {
		c.HTTPAllowedOrigins[i] = strings.TrimRight(strings.TrimSpace(o), "/")
	}
	if c.DBMaxConns < 1 {
		errs = append(errs, errors.New("DB_MAX_CONNS must be >= 1"))
	}
	if err := c.logLevel.UnmarshalText([]byte(c.LogLevel)); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if !c.AppEnv.IsDevelopment() && c.MetricsBearerToken == "" {
		errs = append(errs, errors.New("METRICS_BEARER_TOKEN is required outside local/test"))
	}
	return errors.Join(errs...)
}

// GameLocation is the time zone for every daily/weekly computation.
func (c Config) GameLocation() *time.Location { return c.gameLocation }

// TrustedProxies are the CIDRs whose X-Forwarded-For header is trusted.
func (c Config) TrustedProxies() []netip.Prefix { return c.trustedProxies }

// SlogLevel is the parsed LOG_LEVEL.
func (c Config) SlogLevel() slog.Level { return c.logLevel }

// LogValue redacts secrets when the config is logged.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("app_env", string(c.AppEnv)),
		slog.String("http_addr", c.HTTPAddr),
		slog.String("game_timezone", c.GameTimezone),
		slog.Any("http_allowed_origins", c.HTTPAllowedOrigins),
		slog.Int("db_max_conns", int(c.DBMaxConns)),
		slog.String("db_url", "[redacted]"),
		slog.Bool("metrics_token_set", c.MetricsBearerToken != ""),
	)
}
