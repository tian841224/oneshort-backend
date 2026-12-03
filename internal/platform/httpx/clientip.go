// 用途：取得發出請求的使用者 IP（考慮反向代理），以及把 IP 轉成限流用的 key。

package httpx

import (
	"net"
	"net/http"
	"net/netip"
	"strings"
)

// ClientIP 回傳發出請求 r 的使用者 IP（docs/framework/07 §6）。
//
// trustedProxyHops 是程式前面有幾層代理會在 X-Forwarded-For 加上位址（環境設定
// HTTP.TrustedProxyHops）。0 時直接用 TCP 連線位址，忽略 X-Forwarded-For。
// N > 0 時取右邊數來第 N 個位址：它左邊的內容是使用者自己寫的，可以偽造。
// 標頭裡的位址少於 N 個，代表請求沒有經過預期的代理，改用 TCP 連線位址。
//
// 整個專案只有這裡可以讀 X-Forwarded-For。
func ClientIP(r *http.Request, trustedProxyHops int) netip.Addr {
	peer := remoteAddr(r)
	if trustedProxyHops <= 0 {
		return peer
	}
	var hops []string
	for _, v := range r.Header.Values("X-Forwarded-For") {
		for part := range strings.SplitSeq(v, ",") {
			hops = append(hops, strings.TrimSpace(part))
		}
	}
	if len(hops) < trustedProxyHops {
		return peer
	}
	addr, err := netip.ParseAddr(hops[len(hops)-trustedProxyHops])
	if err != nil {
		return peer
	}
	return addr.Unmap()
}

// ClientKey 把使用者 IP 轉成限流用的 key：IPv4 直接用，IPv6 用前 64 位元（/64），
// 因為同一個使用者通常擁有整個 /64 網段，換位址就能繞過限流（docs/framework/07 §6）。
func ClientKey(addr netip.Addr) string {
	if !addr.IsValid() {
		return "unknown"
	}
	if addr.Is4() {
		return addr.String()
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return addr.String()
	}
	return p.String()
}

// remoteAddr 取得 TCP 連線另一端的 IP。
func remoteAddr(r *http.Request) netip.Addr {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return netip.Addr{}
	}
	return addr.Unmap()
}
