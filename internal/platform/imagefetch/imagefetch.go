// Package imagefetch 讀取使用者提供的外部圖片連結，確認內容是容量與長寬都在上限內的 PNG、JPEG、GIF 或 WebP。
// 只連公開位址：撥號時檢查實際連線的 IP，每次重新導向都重新驗證，不使用環境變數的代理，也不帶 cookie 與使用者資訊。
package imagefetch

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"image"
	_ "image/gif"  // 註冊 GIF 解碼器
	_ "image/jpeg" // 註冊 JPEG 解碼器
	_ "image/png"  // 註冊 PNG 解碼器
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"syscall"
	"time"
	"unicode"
	"unicode/utf8"

	_ "golang.org/x/image/webp" // 註冊 WebP 解碼器
)

const (
	// MaxBytes 是原始圖片檔的容量上限（位元組）。
	MaxBytes = 524288
	// MaxURLLen 是圖片連結的字數上限。
	MaxURLLen = 512
	// MaxDimension 是圖片長與寬各自的上限（px），避免解壓後佔用過多記憶體。
	MaxDimension = 4096

	maxRedirects = 3
	fetchTimeout = 5 * time.Second
	userAgent    = "OneShort-ImageFetcher"
)

// contentTypes 是接受的格式與回傳時使用的 Content-Type，鍵是 image.DecodeConfig 回報的格式名稱。
var contentTypes = map[string]string{
	"png": "image/png", "jpeg": "image/jpeg", "gif": "image/gif", "webp": "image/webp",
}

// Image 是驗證通過的圖片內容；ContentType 依實際解析出的格式決定，不採用來源的回應標頭。
type Image struct {
	Data        []byte
	ContentType string
}

// Fetcher 讀取並驗證圖片連結。連結格式不合、讀不到或不是支援的圖片時回 ErrUnreadable，超過容量時回 ErrTooLarge。
type Fetcher interface {
	Fetch(ctx context.Context, rawURL string) (Image, error)
}

var errBlockedAddress = errors.New("imagefetch: 拒絕連到非公開位址")

// Unavailable 回傳一律回 ErrUnreadable 的 Fetcher，給沒有注入讀取元件的部分組裝使用。
func Unavailable() Fetcher { return unavailable{} }

type unavailable struct{}

func (unavailable) Fetch(context.Context, string) (Image, error) { return Image{}, ErrUnreadable }

type httpFetcher struct {
	client *http.Client
}

// New 回傳正式使用的 Fetcher。
func New() Fetcher {
	return newHTTPFetcher(publicAddr, nil)
}

// newHTTPFetcher 讓測試換掉位址檢查與 TLS 根憑證，連到本機的測試伺服器；正式環境只透過 New 建立。
func newHTTPFetcher(allow func(netip.Addr) bool, tlsConfig *tls.Config) *httpFetcher {
	dialer := &net.Dialer{
		Timeout: fetchTimeout,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, _, err := net.SplitHostPort(address)
			if err != nil {
				return errBlockedAddress
			}
			addr, err := netip.ParseAddr(host)
			if err != nil || !allow(addr.Unmap()) {
				return errBlockedAddress
			}
			return nil
		},
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		TLSClientConfig:       tlsConfig,
		TLSHandshakeTimeout:   fetchTimeout,
		ResponseHeaderTimeout: fetchTimeout,
		// 不要求壓縮，讀到的位元組數就是原始圖片檔的大小。
		DisableCompression: true,
		MaxIdleConns:       16,
		IdleConnTimeout:    30 * time.Second,
		ForceAttemptHTTP2:  true,
	}
	return &httpFetcher{client: &http.Client{
		Transport: transport,
		Timeout:   fetchTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) > maxRedirects {
				return errors.New("imagefetch: 重新導向次數過多")
			}
			return CheckURL(req.URL.String())
		},
	}}
}

func (f *httpFetcher) Fetch(ctx context.Context, rawURL string) (Image, error) {
	if err := CheckURL(rawURL); err != nil {
		return Image{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return Image{}, unreadable(err)
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Accept", "image/png, image/jpeg, image/gif, image/webp")
	resp, err := f.client.Do(req)
	if err != nil {
		return Image{}, unreadable(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return Image{}, unreadable(fmt.Errorf("imagefetch: 來源回應 %d", resp.StatusCode))
	}
	if resp.ContentLength > MaxBytes {
		return Image{}, ErrTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, MaxBytes+1))
	if err != nil {
		return Image{}, unreadable(err)
	}
	if len(data) > MaxBytes {
		return Image{}, ErrTooLarge
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return Image{}, unreadable(err)
	}
	ct, ok := contentTypes[format]
	if !ok || cfg.Width < 1 || cfg.Height < 1 || cfg.Width > MaxDimension || cfg.Height > MaxDimension {
		return Image{}, unreadable(fmt.Errorf("imagefetch: 格式 %s、長寬 %d×%d 不在接受範圍", format, cfg.Width, cfg.Height))
	}
	return Image{Data: data, ContentType: ct}, nil
}

// CheckURL 檢查連結格式：HTTPS、有主機、不含帳密、空白與控制字元，最多 MaxURLLen 字。不連線。
func CheckURL(raw string) error {
	if raw == "" || utf8.RuneCountInString(raw) > MaxURLLen || !utf8.ValidString(raw) ||
		strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0 {
		return ErrUnreadable
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil {
		return ErrUnreadable
	}
	return nil
}

// unreadable 保留原因供 log 與 errors.Is 判斷，對外一律是 ErrUnreadable。
func unreadable(cause error) error {
	return fmt.Errorf("%w: %w", ErrUnreadable, cause)
}
