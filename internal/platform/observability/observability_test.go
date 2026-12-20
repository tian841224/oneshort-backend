// 用途：Metrics 的單元測試，驗證 HTTP 延遲直方圖略過 WebSocket 長連線，請求次數仍照常記錄。

package observability_test

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/observability"
)

func TestMetrics_ObserveHTTPSkipsWebSocketLatency(t *testing.T) {
	m := observability.NewMetrics("test")
	ws := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/ws", nil)
	api := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/parties", nil)

	m.ObserveHTTP(ws, "GET /ws", http.StatusSwitchingProtocols, 2*time.Hour)
	m.ObserveHTTP(api, "GET /api/v3/parties", http.StatusOK, 20*time.Millisecond)

	rec := httptest.NewRecorder()
	m.Handler("").ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/metrics", nil))
	body, err := io.ReadAll(rec.Body)
	require.NoError(t, err)

	var durationLines, wsCounterLines []string
	for line := range strings.SplitSeq(string(body), "\n") {
		switch {
		case strings.HasPrefix(line, "http_request_duration_seconds"):
			durationLines = append(durationLines, line)
		case strings.HasPrefix(line, "http_requests_total") && strings.Contains(line, `route="GET /ws"`):
			wsCounterLines = append(wsCounterLines, line)
		}
	}
	require.NotEmpty(t, durationLines, "一般 API 仍記錄延遲")
	for _, line := range durationLines {
		require.NotContains(t, line, `route="GET /ws"`, "WebSocket 長連線不記入延遲直方圖")
	}
	require.Len(t, wsCounterLines, 1, "WebSocket 握手仍計入請求次數")
}
