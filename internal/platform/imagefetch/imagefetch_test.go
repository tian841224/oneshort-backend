// 用途：驗證外部圖片讀取只連公開位址、限制容量與格式，並在重新導向時重新檢查。

package imagefetch

import (
	"bytes"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPublicAddr(t *testing.T) {
	for addr, want := range map[string]bool{
		"8.8.8.8": true, "1.1.1.1": true, "2001:4860:4860::8888": true,
		"127.0.0.1": false, "10.1.2.3": false, "172.16.0.1": false, "192.168.1.1": false,
		"169.254.169.254": false, "100.64.0.1": false, "0.0.0.0": false, "0.1.2.3": false,
		"255.255.255.255": false, "224.0.0.1": false, "198.18.0.1": false, "192.0.2.1": false, "240.0.0.1": false,
		"::1": false, "::": false, "fc00::1": false, "fe80::1": false, "ff02::1": false,
		"::ffff:127.0.0.1": false, "::ffff:10.0.0.1": false, "64:ff9b::a00:1": false, "2001:db8::1": false,
		// 6to4 內嵌的 IPv4（127.0.0.1、10.0.0.1）、Teredo、已廢止的 site-local 與丟棄用前綴。
		"2002:7f00:1::1": false, "2002:a00:1::1": false, "2001::1": false, "2001:0:4136:e378::1": false,
		"fec0::1": false, "feff::1": false, "100::1": false, "100::ffff:ffff:ffff:ffff": false,
		"2001:200::1": true, "2003::1": true,
	} {
		require.Equal(t, want, publicAddr(netip.MustParseAddr(addr)), addr)
	}
}

func TestCheckURL(t *testing.T) {
	require.NoError(t, CheckURL("https://cdn.example.com/a.png?size=128"))
	for _, raw := range []string{
		"", "http://cdn.example.com/a.png", "ftp://cdn.example.com/a.png", "https://", "https:///a.png",
		"https://user:pass@cdn.example.com/a.png", "https://cdn.example.com/a b.png", " https://cdn.example.com/a.png",
		"https://cdn.example.com/\x00.png", "https://cdn.example.com/" + strings.Repeat("a", MaxURLLen),
	} {
		require.ErrorIs(t, CheckURL(raw), ErrUnreadable, raw)
	}
	require.NoError(t, CheckURL("https://cdn.example.com/"+strings.Repeat("a", MaxURLLen-len("https://cdn.example.com/"))))
}

func encodePNG(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.NRGBA{R: 255, A: 255})
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

// padded 在合法圖片後補零到指定長度；檔頭解析不受尾端資料影響。
func padded(t *testing.T, data []byte, size int) []byte {
	t.Helper()
	require.LessOrEqual(t, len(data), size)
	return append(data, make([]byte, size-len(data))...)
}

// 1×1 的無失真 WebP。
const tinyWebP = "UklGRhoAAABXRUJQVlA4TA0AAAAvAAAAEAcQERGIiP4HAA=="

type served struct {
	body          []byte
	status        int
	noLength      bool
	gotUserAgent  string
	gotCookie     string
	gotForwarded  string
	gotAuthHeader string
}

// testFetcher 連到本機的 TLS 測試伺服器；位址檢查改為全部允許，其餘設定與正式版相同。
func testFetcher(t *testing.T, srv *httptest.Server) *httpFetcher {
	t.Helper()
	pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	return newHTTPFetcher(func(netip.Addr) bool { return true }, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
}

func imageServer(t *testing.T, s *served) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.gotUserAgent, s.gotCookie = r.UserAgent(), r.Header.Get("Cookie")
		s.gotForwarded, s.gotAuthHeader = r.Header.Get("X-Forwarded-For"), r.Header.Get("Authorization")
		if s.status != 0 {
			w.WriteHeader(s.status)
			return
		}
		if s.noLength {
			w.(http.Flusher).Flush()
		} else {
			w.Header().Set("Content-Length", fmt.Sprint(len(s.body)))
		}
		_, _ = w.Write(s.body)
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestFetch_AcceptsSupportedFormats(t *testing.T) {
	webp, err := base64.StdEncoding.DecodeString(tinyWebP)
	require.NoError(t, err)
	var jpg, gf bytes.Buffer
	require.NoError(t, jpeg.Encode(&jpg, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil))
	require.NoError(t, gif.Encode(&gf, image.NewPaletted(image.Rect(0, 0, 8, 8), []color.Color{color.Black, color.White}), nil))
	for want, body := range map[string][]byte{
		"image/png": encodePNG(t, 100, 100), "image/jpeg": jpg.Bytes(), "image/gif": gf.Bytes(), "image/webp": webp,
	} {
		s := &served{body: body}
		srv := imageServer(t, s)
		img, err := testFetcher(t, srv).Fetch(t.Context(), srv.URL+"/a")
		require.NoError(t, err, want)
		require.Equal(t, want, img.ContentType)
		require.Equal(t, body, img.Data)
		require.Equal(t, userAgent, s.gotUserAgent)
		require.Empty(t, s.gotCookie)
		require.Empty(t, s.gotForwarded)
		require.Empty(t, s.gotAuthHeader)
	}
}

func TestFetch_SizeLimit(t *testing.T) {
	small := encodePNG(t, 100, 100)
	for _, noLength := range []bool{false, true} {
		s := &served{body: padded(t, small, MaxBytes), noLength: noLength}
		srv := imageServer(t, s)
		img, err := testFetcher(t, srv).Fetch(t.Context(), srv.URL+"/a")
		require.NoError(t, err, "剛好 524,288 位元組可以接受（noLength=%v）", noLength)
		require.Len(t, img.Data, MaxBytes)

		s.body = padded(t, small, MaxBytes+1)
		_, err = testFetcher(t, srv).Fetch(t.Context(), srv.URL+"/a")
		require.ErrorIs(t, err, ErrTooLarge, "多 1 位元組就拒絕，即使只有 100×100（noLength=%v）", noLength)
	}
}

func TestFetch_RejectsUnreadable(t *testing.T) {
	for name, s := range map[string]*served{
		"不是圖片":   {body: []byte("<html>hello</html>")},
		"不支援的格式": {body: append([]byte("BM"), make([]byte, 64)...)},
		"超過長寬上限": {body: encodePNG(t, MaxDimension+1, 1)},
		"非 200":  {status: http.StatusNotFound},
		"空內容":    {body: []byte{}},
	} {
		srv := imageServer(t, s)
		_, err := testFetcher(t, srv).Fetch(t.Context(), srv.URL+"/a")
		require.ErrorIs(t, err, ErrUnreadable, name)
	}
	s := &served{body: encodePNG(t, MaxDimension, MaxDimension)}
	srv := imageServer(t, s)
	_, err := testFetcher(t, srv).Fetch(t.Context(), srv.URL+"/a")
	require.NoError(t, err, "長寬剛好等於上限可以接受")
}

func TestFetch_Redirects(t *testing.T) {
	body := encodePNG(t, 10, 10)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var hops int
		_, _ = fmt.Sscanf(r.URL.Path, "/hop/%d", &hops)
		switch {
		case r.URL.Path == "/insecure":
			http.Redirect(w, r, strings.Replace(srv.URL, "https://", "http://", 1)+"/hop/0", http.StatusFound)
		case hops > 0:
			http.Redirect(w, r, fmt.Sprintf("%s/hop/%d", srv.URL, hops-1), http.StatusFound)
		default:
			_, _ = w.Write(body)
		}
	}))
	t.Cleanup(srv.Close)
	f := testFetcher(t, srv)
	_, err := f.Fetch(t.Context(), fmt.Sprintf("%s/hop/%d", srv.URL, maxRedirects))
	require.NoError(t, err, "最多 3 次重新導向")
	_, err = f.Fetch(t.Context(), fmt.Sprintf("%s/hop/%d", srv.URL, maxRedirects+1))
	require.ErrorIs(t, err, ErrUnreadable, "超過 3 次重新導向")
	_, err = f.Fetch(t.Context(), srv.URL+"/insecure")
	require.ErrorIs(t, err, ErrUnreadable, "重新導向到 HTTP")
}

// 正式的位址檢查在撥號時生效：連到本機的測試伺服器會被擋下。
func TestFetch_BlocksNonPublicAddressAtDial(t *testing.T) {
	srv := imageServer(t, &served{body: encodePNG(t, 10, 10)})
	pool := srv.Client().Transport.(*http.Transport).TLSClientConfig.RootCAs
	f := newHTTPFetcher(publicAddr, &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	_, err := f.Fetch(t.Context(), srv.URL+"/a")
	require.ErrorIs(t, err, ErrUnreadable)
	require.True(t, errors.Is(err, errBlockedAddress), "原因是位址被擋：%v", err)
	require.Nil(t, f.client.Transport.(*http.Transport).Proxy, "不使用環境變數設定的代理")
}

func TestFetch_RejectsInvalidURLWithoutConnecting(t *testing.T) {
	_, err := New().Fetch(t.Context(), "http://cdn.example.com/a.png")
	require.ErrorIs(t, err, ErrUnreadable)
}
