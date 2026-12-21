// 用途：各環境（local、demo、production）的設定表，例如資料庫連線數、允許的前端網址、
// 信任幾層代理、log 等級。要調整某個環境的設定就改這裡，不用改環境變數。

package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"strings"
)

// siteDomain 是前後端共用的網域。
// 各環境的子網域都以 oneshort- 開頭：Demo 前端 oneshort-demo、正式前端 oneshort。
const siteDomain = "tian1224.com"

// localHTTPSOrigin 是直接啟用本機 TLS 時唯一允許的前端來源。
const localHTTPSOrigin = "https://localhost:3000"

// Environment 是依環境不同、但很少變動的設定。它放在公開的 repo 裡，
// 所以絕不能放機密。每個欄位在三個環境都要有值。
type Environment struct {
	DB      DBSettings
	HTTP    HTTPSettings
	Discord DiscordSettings
	Log     LogSettings
	OTel    OTelSettings
}

// DBSettings 是 PostgreSQL 連線池的設定。
type DBSettings struct {
	// MaxConns 是每個程序的連線池大小。
	MaxConns int32
}

// HTTPSettings 是 HTTP 對外入口的設定。
type HTTPSettings struct {
	// AllowedOrigins 是 CORS 與 Origin 檢查允許的前端網址（瀏覽器來源）。
	AllowedOrigins []string
	// TrustedProxyHops 是程式前面有幾層代理會在 X-Forwarded-For 加上位址；
	// 0 代表直接連進來的 TCP 位址就是使用者。用來正確取得使用者 IP。
	TrustedProxyHops int
}

// LogSettings 是 log（slog）的設定。
type LogSettings struct {
	Level slog.Level
}

// OTelSettings 決定是否在送出追蹤時一併送出日誌。
type OTelSettings struct {
	LogsOTLP bool
}

// DiscordSettings 是 Discord OAuth 的設定（不含機密）。
type DiscordSettings struct {
	RedirectURL string
}

// environments 是各環境的設定表。
var environments = map[Env]Environment{
	EnvLocal: {
		DB: DBSettings{MaxConns: 20},
		HTTP: HTTPSettings{
			AllowedOrigins:   []string{"http://localhost:3000"},
			TrustedProxyHops: 0,
		},
		Discord: DiscordSettings{
			RedirectURL: "http://localhost:3000/auth/discord/callback",
		},
		Log:  LogSettings{Level: slog.LevelDebug},
		OTel: OTelSettings{LogsOTLP: false},
	},
	EnvDemo: {
		DB: DBSettings{MaxConns: 8},
		HTTP: HTTPSettings{
			AllowedOrigins:   []string{"https://oneshort-demo." + siteDomain},
			TrustedProxyHops: 1,
		},
		Discord: DiscordSettings{
			RedirectURL: "https://oneshort-demo." + siteDomain + "/auth/discord/callback",
		},
		Log:  LogSettings{Level: slog.LevelInfo},
		OTel: OTelSettings{LogsOTLP: true},
	},
	EnvProduction: {
		// 依 Supabase 預設連線池大小 15 估算；調整正式環境方案時一併更新。
		DB: DBSettings{MaxConns: 8},
		HTTP: HTTPSettings{
			AllowedOrigins:   []string{"https://oneshort." + siteDomain},
			TrustedProxyHops: 1,
		},
		Discord: DiscordSettings{
			RedirectURL: "https://oneshort." + siteDomain + "/auth/discord/callback",
		},
		Log:  LogSettings{Level: slog.LevelInfo},
		OTel: OTelSettings{LogsOTLP: false},
	},
}

// Validate 檢查一組環境設定是否合理。
func (e Environment) Validate(name Env) error {
	var errs []error
	if e.DB.MaxConns < 1 {
		errs = append(errs, errors.New("DB.MaxConns 必須大於等於 1"))
	}
	if len(e.HTTP.AllowedOrigins) == 0 {
		errs = append(errs, errors.New("HTTP.AllowedOrigins 不能為空"))
	}
	for _, o := range e.HTTP.AllowedOrigins {
		if err := validateOrigin(o, name); err != nil {
			errs = append(errs, err)
		}
	}
	if e.HTTP.TrustedProxyHops < 0 || e.HTTP.TrustedProxyHops > 3 {
		errs = append(errs, errors.New("HTTP.TrustedProxyHops 必須介於 0 到 3 之間"))
	}
	if err := validateRedirectURL(e.Discord.RedirectURL, name); err != nil {
		errs = append(errs, err)
	}
	if len(errs) > 0 {
		return fmt.Errorf("環境 %s 設定無效: %w", name, errors.Join(errs...))
	}
	return nil
}

// validateOrigin 只接受 scheme://host[:port] 形式的來源（不能帶路徑或結尾斜線）；只有 local 可以用 http。
func validateOrigin(o string, name Env) error {
	u, err := url.Parse(o)
	if err != nil || u.Host == "" || u.Path != "" || u.RawQuery != "" || u.Fragment != "" || strings.HasSuffix(o, "/") {
		return fmt.Errorf("HTTP.AllowedOrigins: %q 必須是純來源網址（不能包含路徑、查詢參數或結尾斜線）", o)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && name == EnvLocal:
	default:
		return fmt.Errorf("HTTP.AllowedOrigins: %q 必須使用 https", o)
	}
	return nil
}

// validateRedirectURL 檢查 Discord.RedirectURL 是否為合法的回呼網址（含路徑、不含 query 或 fragment）；非 local 必須用 https。
func validateRedirectURL(raw string, name Env) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Path == "" || u.Path == "/" || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("Discord.RedirectURL: %q 必須是包含路徑的完整回呼網址", raw)
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && name == EnvLocal:
	default:
		return fmt.Errorf("Discord.RedirectURL: %q 必須使用 https", raw)
	}
	return nil
}
