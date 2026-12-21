// Package config 負責在程式啟動時讀取並驗證所有設定。
//
// 用途：本檔案定義設定結構、從環境變數載入與驗證。依子指令載入不同範圍：
// 只操作資料庫的指令用 LoadDB（DBConfig），長時間執行的服務用 Load（Config）。
// 設定值來自三個地方：
//   - 環境變數：只放 APP_ENV、連線字串、機密與本機憑證路徑；
//   - environments.go 的各環境設定表：依 APP_ENV 選擇，不能用環境變數覆寫；
//   - 程式常數：各環境都一樣的值。
package config

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"

	"github.com/caarlos0/env/v11"

	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
)

// HTTPAddr 是所有程序監聽的位址。
const HTTPAddr = ":8080"

// Env 是部署環境（local、demo、production），也是每一筆 log 與監控指標的 `env` 標籤。
type Env string

// 三種部署環境。
const (
	EnvLocal      Env = "local"
	EnvDemo       Env = "demo"
	EnvProduction Env = "production"
)

// IsLocal 回報是否可以啟用只給開發者用的功能（/dev/* 端點）。
func (e Env) IsLocal() bool { return e == EnvLocal }

// UsesHTTPS 回報部署環境是否強制 HTTPS 並加上 Strict-Transport-Security。本機可切換協定，不加此標頭。
func (e Env) UsesHTTPS() bool { return e != EnvLocal }

// AllowsSeed 回報是否允許執行 `oneshort seed`（寫入示範資料）。
func (e Env) AllowsSeed() bool { return e == EnvLocal || e == EnvDemo }

// DBConfig 是只操作資料庫的子指令（migrate、seed-catalog）需要的設定：
// 不要求 REDIS_URL 或監控 token，維運指令不必填寫用不到的連線字串與機密。
type DBConfig struct {
	AppEnv Env    `env:"APP_ENV,required"`
	DBURL  string `env:"DB_URL,required"`

	// Environment 是依 APP_ENV 從設定表（environments.go）選出的那一組設定。
	Environment Environment `env:"-"`
}

// SeedConfig 是 `oneshort seed` 需要的設定：只要求 APP_ENV（local 或 demo）、DB_URL 與 PIN_PEPPER，
// 不要求 REDIS_URL、Discord 憑證或監控 token。
type SeedConfig struct {
	DBConfig

	PINPepper string `env:"PIN_PEPPER,required"`
}

// Config 是長時間執行的服務（api、worker、all）驗證過的完整設定。
type Config struct {
	DBConfig

	// LocalTLS 僅供本機伺服器使用，nil 表示以 HTTP 監聽。
	LocalTLS *tls.Config `env:"-" json:"-"`

	// 連線字串與機密。
	RedisURL  string `env:"REDIS_URL,required"`
	PINPepper string `env:"PIN_PEPPER,required"`
	// PartyPasswordKeys 是隊伍密碼的 AES-GCM 金鑰環，格式 `<keyId>:<base64>` 以逗號分隔，第一把用於加密。
	PartyPasswordKeys     string `env:"PARTY_PASSWORD_KEYS,required"`
	DiscordClientID       string `env:"DISCORD_CLIENT_ID,required"`
	DiscordClientSecret   string `env:"DISCORD_CLIENT_SECRET,required"`
	MetricsBearerToken    string `env:"METRICS_BEARER_TOKEN"`
	OTLPEndpoint          string `env:"OTEL_EXPORTER_OTLP_ENDPOINT"`
	OTLPHeaders           string `env:"OTEL_EXPORTER_OTLP_HEADERS"`
	TelegramBotToken      string `env:"TELEGRAM_BOT_TOKEN"`
	TelegramBotUsername   string `env:"TELEGRAM_BOT_USERNAME"`
	TelegramWebhookSecret string `env:"TELEGRAM_WEBHOOK_SECRET"`
	TelegramAdminUserID   string `env:"TELEGRAM_ADMIN_USER_ID"`
}

// LoadDB 讀取並驗證只操作資料庫的子指令需要的設定。
func LoadDB() (DBConfig, error) {
	var c DBConfig
	if err := env.Parse(&c); err != nil {
		return DBConfig{}, fmt.Errorf("config: %w", err)
	}
	if err := c.resolve(); err != nil {
		return DBConfig{}, err
	}
	if err := c.Validate(); err != nil {
		return DBConfig{}, err
	}
	return c, nil
}

// LoadSeed 讀取並驗證 `oneshort seed` 需要的設定。
func LoadSeed() (SeedConfig, error) {
	var c SeedConfig
	if err := env.Parse(&c); err != nil {
		return SeedConfig{}, fmt.Errorf("config: %w", err)
	}
	if err := c.resolve(); err != nil {
		return SeedConfig{}, err
	}
	if err := c.Validate(); err != nil {
		return SeedConfig{}, err
	}
	return c, nil
}

// Load 讀取服務需要的完整設定、選出對應環境的設定並驗證。
// 只要有任何錯誤，程式就必須在啟動時停止。
func Load() (Config, error) {
	var c struct {
		Config
		CertFile string `env:"ONESHORT_LOCAL_TLS_CERT_FILE"`
		KeyFile  string `env:"ONESHORT_LOCAL_TLS_KEY_FILE"`
	}
	if err := env.Parse(&c); err != nil {
		return Config{}, fmt.Errorf("config: %w", err)
	}
	if err := c.resolve(); err != nil {
		return Config{}, err
	}
	if c.CertFile != "" || c.KeyFile != "" {
		if !c.AppEnv.IsLocal() {
			return Config{}, errors.New("config: 本機 TLS 只允許在 APP_ENV=local 使用")
		}
		if c.CertFile == "" || c.KeyFile == "" {
			return Config{}, errors.New("config: ONESHORT_LOCAL_TLS_CERT_FILE 與 ONESHORT_LOCAL_TLS_KEY_FILE 必須成對設定")
		}
		cert, err := tls.LoadX509KeyPair(c.CertFile, c.KeyFile)
		if err != nil {
			return Config{}, errors.New("config: 本機 TLS 憑證或私鑰無法讀取、格式錯誤或不相符")
		}
		c.LocalTLS = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{cert}}
		c.Environment.HTTP.AllowedOrigins = []string{localHTTPSOrigin}
		c.Environment.Discord.RedirectURL = localHTTPSOrigin + "/auth/discord/callback"
	}
	if err := c.Validate(); err != nil {
		return Config{}, err
	}
	return c.Config, nil
}

// resolve 依 APP_ENV 填入環境設定表的內容。
func (c *DBConfig) resolve() error {
	e, ok := environments[c.AppEnv]
	if !ok {
		return fmt.Errorf("config: APP_ENV 必須為 local、demo 或 production，實際值為 %q", c.AppEnv)
	}
	c.Environment = e
	return nil
}

// Validate 檢查資料庫設定；有任何錯誤時啟動必須失敗。
func (c DBConfig) Validate() error {
	if errs := c.problems(); len(errs) > 0 {
		return fmt.Errorf("config: %w", errors.Join(errs...))
	}
	return nil
}

// Validate 檢查示範資料設定；只允許 local 與 demo 環境且必須提供 PIN_PEPPER。
func (c SeedConfig) Validate() error {
	errs := c.problems()
	if _, ok := environments[c.AppEnv]; ok && !c.AppEnv.AllowsSeed() {
		errs = append(errs, errors.New("oneshort seed 只允許在 local 或 demo 環境執行"))
	}
	if c.PINPepper == "" {
		errs = append(errs, errors.New("缺少必填環境變數 PIN_PEPPER"))
	}
	if len(errs) > 0 {
		return fmt.Errorf("config: %w", errors.Join(errs...))
	}
	return nil
}

// problems 回傳資料庫設定的所有錯誤，Config.Validate 也會沿用。
func (c DBConfig) problems() []error {
	var errs []error
	if _, ok := environments[c.AppEnv]; !ok {
		errs = append(errs, fmt.Errorf("APP_ENV 必須為 local、demo 或 production，實際值為 %q", c.AppEnv))
	}
	if err := validateDBURL(c.DBURL); err != nil {
		errs = append(errs, err)
	}
	if err := c.Environment.Validate(c.AppEnv); err != nil {
		errs = append(errs, err)
	}
	return errs
}

// Validate 檢查完整設定的每個欄位；有任何錯誤時啟動必須失敗。
func (c Config) Validate() error {
	errs := c.problems()
	if err := validateRedisURL(c.RedisURL); err != nil {
		errs = append(errs, err)
	}
	if c.PINPepper == "" {
		errs = append(errs, errors.New("缺少必填環境變數 PIN_PEPPER"))
	}
	if c.PartyPasswordKeys == "" {
		errs = append(errs, errors.New("缺少必填環境變數 PARTY_PASSWORD_KEYS"))
	} else if _, err := crypto.ParseKeyring(c.PartyPasswordKeys); err != nil {
		// 不把解析錯誤接進訊息：錯誤是由設定值衍生的，一律只回報固定的說明，避免金鑰內容經由錯誤進到 log。
		errs = append(errs, errors.New("PARTY_PASSWORD_KEYS 格式不正確：必須是 <keyId>:<base64 的 32 位元組>，多把以逗號分隔"))
	}
	if c.DiscordClientID == "" {
		errs = append(errs, errors.New("缺少必填環境變數 DISCORD_CLIENT_ID"))
	}
	if c.DiscordClientSecret == "" {
		errs = append(errs, errors.New("缺少必填環境變數 DISCORD_CLIENT_SECRET"))
	}
	if !c.AppEnv.IsLocal() && c.MetricsBearerToken == "" {
		errs = append(errs, errors.New("非 local 環境必須設定 METRICS_BEARER_TOKEN"))
	}
	if _, err := c.OTLPAuthorization(); err != nil {
		errs = append(errs, err)
	}
	if _, err := c.TelegramAdminID(); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return fmt.Errorf("config: %w", errors.Join(errs...))
	}
	return nil
}

// validateDBURL 檢查 DB_URL 是否為有主機名稱的 postgres:// 網址，並拒絕 Supabase 的 Transaction pooler：
// 它每個交易可能換一條後端連線，排程選主的 session 層級 advisory lock 與 outbox 的 LISTEN 都會失效。
func validateDBURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		// 錯誤訊息不能帶出網址本身，因為裡面有密碼。
		return errors.New("DB_URL 必須為包含主機名稱的 postgres:// 網址")
	}
	if strings.HasSuffix(strings.ToLower(u.Hostname()), ".pooler.supabase.com") && u.Port() == "6543" {
		return errors.New("DB_URL 不可使用 Supabase Transaction pooler（port 6543），請改用 Session pooler（port 5432）或直接連線")
	}
	return nil
}

// validateRedisURL 檢查 REDIS_URL 是否為有主機名稱的 redis:// 或 rediss://（TLS）網址。
func validateRedisURL(raw string) error {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "redis" && u.Scheme != "rediss") || u.Host == "" {
		// 錯誤訊息不能帶出網址本身，因為裡面可能有密碼。
		return errors.New("REDIS_URL 必須為包含主機名稱的 redis:// 或 rediss:// 網址")
	}
	return nil
}

// SlogLevel 回傳設定的 log 等級。
func (c DBConfig) SlogLevel() slog.Level { return c.Environment.Log.Level }

// LogValue 讓資料庫設定被寫進 log 時遮蔽連線字串。
func (c DBConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("app_env", string(c.AppEnv)),
		slog.String("db_url", "[redacted]"),
		slog.Int("db_max_conns", int(c.Environment.DB.MaxConns)),
		slog.String("log_level", c.Environment.Log.Level.String()),
	)
}

// String 避免 fmt 印出連線字串。
func (c DBConfig) String() string { return c.LogValue().String() }

// GoString 避免 %#v 印出連線字串。
func (c DBConfig) GoString() string { return c.String() }

// LogValue 讓示範資料設定被寫進 log 時遮蔽連線字串與 PIN_PEPPER。
func (c SeedConfig) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("app_env", string(c.AppEnv)),
		slog.String("db_url", "[redacted]"),
		slog.Bool("pin_pepper_set", c.PINPepper != ""),
		slog.Int("db_max_conns", int(c.Environment.DB.MaxConns)),
		slog.String("log_level", c.Environment.Log.Level.String()),
	)
}

// String 避免 fmt 印出機密。
func (c SeedConfig) String() string { return c.LogValue().String() }

// GoString 避免 %#v 印出機密。
func (c SeedConfig) GoString() string { return c.String() }

// LogValue 讓設定被寫進 log 時遮蔽所有機密。
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("app_env", string(c.AppEnv)),
		slog.String("db_url", "[redacted]"),
		slog.String("redis_url", "[redacted]"),
		slog.Bool("pin_pepper_set", c.PINPepper != ""),
		slog.Bool("party_password_keys_set", c.PartyPasswordKeys != ""),
		slog.String("discord_client_id", c.DiscordClientID),
		slog.Bool("discord_client_secret_set", c.DiscordClientSecret != ""),
		slog.String("discord_redirect_url", c.Environment.Discord.RedirectURL),
		slog.Bool("metrics_token_set", c.MetricsBearerToken != ""),
		slog.Bool("otlp_enabled", !c.AppEnv.IsLocal() && c.OTLPEndpoint != "" && c.OTLPHeaders != ""),
		slog.Bool("telegram_enabled", c.TelegramBotToken != ""),
		slog.Int("db_max_conns", int(c.Environment.DB.MaxConns)),
		slog.String("http_allowed_origins", strings.Join(c.Environment.HTTP.AllowedOrigins, ",")),
		slog.Int("http_trusted_proxy_hops", c.Environment.HTTP.TrustedProxyHops),
		slog.String("log_level", c.Environment.Log.Level.String()),
	)
}

// String 避免 fmt 印出機密。
func (c Config) String() string { return c.LogValue().String() }

// GoString 避免 %#v 印出機密。
func (c Config) GoString() string { return c.String() }
