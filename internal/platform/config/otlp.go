// 用途：驗證 OTLP 基底網址與唯一的驗證標頭，避免在錯誤訊息中帶出連線資料。

package config

import (
	"encoding/base64"
	"errors"
	"net/url"
	"regexp"
	"strconv"
	"strings"
)

var otlpCredential = regexp.MustCompile(`^[a-zA-Z0-9._~+/-]+=*$`)

// OTLPAuthorization 回傳送到 OTLP 端點的 Authorization 值。未設定或在本機執行時回傳空字串。
func (c Config) OTLPAuthorization() (string, error) {
	if c.OTLPEndpoint == "" && c.OTLPHeaders == "" {
		return "", nil
	}
	if !validOTLPEndpoint(c.OTLPEndpoint) {
		return "", errors.New("OTEL_EXPORTER_OTLP_ENDPOINT 必須為 HTTPS 基底網址，不含帳密、查詢參數、片段或訊號路徑")
	}
	auth := parseOTLPAuthorization(c.OTLPHeaders)
	if auth == "" {
		return "", errors.New("OTEL_EXPORTER_OTLP_HEADERS 必須提供單一有效的 Basic 或 Bearer 驗證標頭")
	}
	if c.AppEnv.IsLocal() {
		return "", nil
	}
	return auth, nil
}

func validOTLPEndpoint(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, " ?#\\") || strings.HasSuffix(u.Host, ":") {
		return false
	}
	path := strings.TrimRight(u.Path, "/")
	if strings.HasSuffix(path, "/v1/traces") || strings.HasSuffix(path, "/v1/logs") || strings.HasSuffix(path, "/v1/metrics") {
		return false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		return err == nil && n > 0
	}
	return true
}

func parseOTLPAuthorization(raw string) string {
	key, value, ok := strings.Cut(raw, "=")
	if !ok || !strings.EqualFold(strings.Trim(key, " "), "Authorization") {
		return ""
	}
	// 只解開百分比編碼，保留 Base64 裡的加號。
	value, err := url.PathUnescape(value)
	if err != nil {
		return ""
	}
	scheme, credential, _ := strings.Cut(strings.Trim(value, " "), " ")
	credential = strings.TrimLeft(credential, " ")
	if !otlpCredential.MatchString(credential) {
		return ""
	}
	switch {
	case strings.EqualFold(scheme, "Basic"):
		decoded, err := base64.StdEncoding.DecodeString(credential)
		user, password, _ := strings.Cut(string(decoded), ":")
		if err == nil && user != "" && password != "" {
			return "Basic " + credential
		}
	case strings.EqualFold(scheme, "Bearer"):
		return "Bearer " + credential
	}
	return ""
}
