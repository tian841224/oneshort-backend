package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

// siteDomain is the registrable domain shared by the frontend and the backend
// (docs/framework/10 §5). It is a placeholder until the real domain is decided; the
// reserved .invalid TLD makes sure nothing accidentally works against it.
const siteDomain = "oneshort.invalid"

// Environment holds the settings that differ per APP_ENV but rarely change. It lives in
// the public repository, so it must never contain a secret (docs/framework/09 §1.2).
// Every field needs a value for all three environments.
type Environment struct {
	DB   DBSettings
	HTTP HTTPSettings
	Log  LogSettings
}

// DBSettings configures the PostgreSQL pool.
type DBSettings struct {
	// MaxConns is the pool size per process; the budget is in docs/framework/10 §3.4.
	MaxConns int32
}

// HTTPSettings configures the HTTP edge.
type HTTPSettings struct {
	// AllowedOrigins are the browser origins allowed by CORS and the Origin check.
	AllowedOrigins []string
	// TrustedProxyHops is how many proxies in front of the process append to
	// X-Forwarded-For; 0 means the TCP peer address is the client (docs/framework/10 §5.1).
	TrustedProxyHops int
}

// LogSettings configures slog.
type LogSettings struct {
	Level slog.Level
}

var environments = map[Env]Environment{
	EnvLocal: {
		DB: DBSettings{MaxConns: 20},
		HTTP: HTTPSettings{
			AllowedOrigins:   []string{"http://localhost:3000"},
			TrustedProxyHops: 0,
		},
		Log: LogSettings{Level: slog.LevelDebug},
	},
	EnvDemo: {
		DB: DBSettings{MaxConns: 8},
		HTTP: HTTPSettings{
			AllowedOrigins:   []string{"https://demo." + siteDomain},
			TrustedProxyHops: 1,
		},
		Log: LogSettings{Level: slog.LevelInfo},
	},
	EnvProduction: {
		// Sized for the default Supabase pool size of 15 (docs/framework/10 §3.4); update
		// together with that table when the production plan is chosen.
		DB: DBSettings{MaxConns: 8},
		HTTP: HTTPSettings{
			AllowedOrigins:   []string{"https://app." + siteDomain},
			TrustedProxyHops: 1,
		},
		Log: LogSettings{Level: slog.LevelInfo},
	},
}

// Validate checks one environment entry.
func (e Environment) Validate(name Env) error {
	var errs []error
	if e.DB.MaxConns < 1 {
		errs = append(errs, errors.New("DB.MaxConns must be >= 1"))
	}
	if len(e.HTTP.AllowedOrigins) == 0 {
		errs = append(errs, errors.New("HTTP.AllowedOrigins must not be empty"))
	}
	for _, o := range e.HTTP.AllowedOrigins {
		if err := validateOrigin(o, name); err != nil {
			errs = append(errs, err)
		}
	}
	if e.HTTP.TrustedProxyHops < 0 || e.HTTP.TrustedProxyHops > 3 {
		errs = append(errs, errors.New("HTTP.TrustedProxyHops must be between 0 and 3"))
	}
	if len(errs) > 0 {
		return fmt.Errorf("environment %s: %w", name, errors.Join(errs...))
	}
	return nil
}

// validateOrigin accepts a bare scheme://host[:port] origin; only local may use http.
func validateOrigin(o string, name Env) error {
	u, err := url.Parse(o)
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(o, "/") {
		return fmt.Errorf("HTTP.AllowedOrigins: %q is not a bare origin", o)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && name == EnvLocal:
	default:
		return fmt.Errorf("HTTP.AllowedOrigins: %q must use https", o)
	}
	return nil
}
