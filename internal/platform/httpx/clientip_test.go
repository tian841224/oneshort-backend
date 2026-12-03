// 用途：ClientIP 與 ClientKey 的單元測試，確認不會被偽造的 X-Forwarded-For 騙到。

package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

func TestClientIP_UsesTrustedHops(t *testing.T) {
	cases := map[string]struct {
		hops int
		xff  []string
		want string
	}{
		"no proxy ignores the header":         {0, []string{"203.0.113.9"}, "10.0.0.1"},
		"one hop takes the rightmost address": {1, []string{"198.51.100.7, 203.0.113.9"}, "203.0.113.9"},
		"forged prefix is ignored":            {1, []string{"1.1.1.1, 2.2.2.2, 203.0.113.9"}, "203.0.113.9"},
		"two hops":                            {2, []string{"198.51.100.7, 203.0.113.9, 10.1.1.1"}, "203.0.113.9"},
		"repeated headers are concatenated":   {1, []string{"198.51.100.7", "203.0.113.9"}, "203.0.113.9"},
		"too few addresses falls back":        {2, []string{"203.0.113.9"}, "10.0.0.1"},
		"missing header falls back":           {1, nil, "10.0.0.1"},
		"garbage falls back":                  {1, []string{"not-an-ip"}, "10.0.0.1"},
		"ipv4-mapped ipv6 is unmapped":        {1, []string{"::ffff:203.0.113.9"}, "203.0.113.9"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			r := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/", nil)
			r.RemoteAddr = "10.0.0.1:5555"
			for _, v := range tc.xff {
				r.Header.Add("X-Forwarded-For", v)
			}

			got := httpx.ClientIP(r, tc.hops)

			require.Equal(t, tc.want, got.String())
		})
	}
}

func TestClientKey_GroupsIPv6By64(t *testing.T) {
	require.Equal(t, "203.0.113.9", httpx.ClientKey(netip.MustParseAddr("203.0.113.9")))
	require.Equal(t, "2001:db8:1:2::/64", httpx.ClientKey(netip.MustParseAddr("2001:db8:1:2:aaaa:bbbb:cccc:dddd")))
	require.Equal(t, httpx.ClientKey(netip.MustParseAddr("2001:db8:1:2::1")), httpx.ClientKey(netip.MustParseAddr("2001:db8:1:2::2")))
	require.Equal(t, "unknown", httpx.ClientKey(netip.Addr{}))
}
