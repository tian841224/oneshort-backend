// 用途：以假 API 驗證送出的請求、錯誤處理與輸出內容。

package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

const testKey = "test-key-value"

// inputs 在暫存目錄建立差異檔與規範檔。
func inputs(t *testing.T, diff string) (string, string) {
	t.Helper()
	dir := t.TempDir()
	diffPath := filepath.Join(dir, "pr.diff")
	rulesPath := filepath.Join(dir, "AGENTS.md")
	require.NoError(t, os.WriteFile(diffPath, []byte(diff), 0o600))
	require.NoError(t, os.WriteFile(rulesPath, []byte("專案規範內容"), 0o600))
	return diffPath, rulesPath
}

func fakeAPI(t *testing.T, status int, body string, calls *int) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		*calls++
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(server.Close)
	return server
}

func TestRunSendsDiffWithoutToolsAndPrintsOnlyText(t *testing.T) {
	var header http.Header
	var request map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header = r.Header.Clone()
		require.NoError(t, json.NewDecoder(r.Body).Decode(&request))
		_, _ = io.WriteString(w, `{"model":"claude-fallback-model","stop_reason":"end_turn","content":[{"type":"thinking","thinking":"內部推理"},{"type":"text","text":"審查結果"}]}`)
	}))
	defer server.Close()
	diffPath, rulesPath := inputs(t, "+新增的一行")

	var out strings.Builder
	require.NoError(t, run(context.Background(), server.URL, testKey, diffPath, rulesPath, &out))

	require.Equal(t, testKey, header.Get("x-api-key"))
	require.Equal(t, "2026-10-21", header.Get("anthropic-version"))
	require.Equal(t, "server-side-fallback-2026-07-01", header.Get("anthropic-beta"))
	require.Equal(t, "claude-sonnet-5-5", request["model"])
	require.Equal(t, "default", request["fallbacks"])
	require.Equal(t, map[string]any{"effort": "high"}, request["output_config"])
	require.NotContains(t, request, "tools")
	require.Contains(t, request["system"], "專案規範內容")
	require.Contains(t, request["system"], "P1")
	require.Contains(t, request["system"], "P2")
	require.Contains(t, request["system"], "P3")
	require.Contains(t, request["system"], "Suggestion")
	messages, err := json.Marshal(request["messages"])
	require.NoError(t, err)
	require.Contains(t, string(messages), "+新增的一行")
	require.Contains(t, out.String(), "審查結果")
	require.NotContains(t, out.String(), "內部推理")
	require.Contains(t, out.String(), "模型：claude-fallback-model。")
}

func TestRunReportsAPIErrorWithoutKey(t *testing.T) {
	calls := 0
	server := fakeAPI(t, http.StatusBadRequest, `{"type":"error","error":{"type":"invalid_request_error","message":"Your credit balance is too low"}}`, &calls)
	diffPath, rulesPath := inputs(t, "+x")

	var out strings.Builder
	err := run(context.Background(), server.URL, testKey, diffPath, rulesPath, &out)

	require.ErrorContains(t, err, "400")
	require.ErrorContains(t, err, "Your credit balance is too low")
	require.NotContains(t, err.Error(), testKey)
	require.Empty(t, out.String())
}

func TestRunReportsNonJSONAPIErrorWithoutKey(t *testing.T) {
	calls := 0
	server := fakeAPI(t, http.StatusBadGateway, "<html><body>Bad Gateway</body></html>", &calls)
	diffPath, rulesPath := inputs(t, "+x")

	var out strings.Builder
	err := run(context.Background(), server.URL, testKey, diffPath, rulesPath, &out)

	require.ErrorContains(t, err, "502")
	require.ErrorContains(t, err, "Bad Gateway")
	require.NotContains(t, err.Error(), testKey)
	require.Empty(t, out.String())
}

func TestRunFailsOnRefusal(t *testing.T) {
	calls := 0
	server := fakeAPI(t, http.StatusOK, `{"stop_reason":"refusal","content":[{"type":"text","text":"拒答前的半段"}]}`, &calls)
	diffPath, rulesPath := inputs(t, "+x")

	var out strings.Builder
	require.ErrorContains(t, run(context.Background(), server.URL, testKey, diffPath, rulesPath, &out), "refusal")
	require.Empty(t, out.String())
}

func TestRunMarksTruncatedReview(t *testing.T) {
	calls := 0
	server := fakeAPI(t, http.StatusOK, `{"stop_reason":"max_tokens","content":[{"type":"text","text":"前半段"}]}`, &calls)
	diffPath, rulesPath := inputs(t, "+x")

	var out strings.Builder
	require.NoError(t, run(context.Background(), server.URL, testKey, diffPath, rulesPath, &out))
	require.Contains(t, out.String(), "前半段")
	require.Contains(t, out.String(), "內容不完整")
}

func TestRunKeepsReviewWithinCommentLimit(t *testing.T) {
	calls := 0
	server := fakeAPI(t, http.StatusOK, `{"stop_reason":"end_turn","content":[{"type":"text","text":"`+strings.Repeat("長", 70_000)+`"}]}`, &calls)
	diffPath, rulesPath := inputs(t, "+x")

	var out strings.Builder
	require.NoError(t, run(context.Background(), server.URL, testKey, diffPath, rulesPath, &out))
	require.LessOrEqual(t, utf8.RuneCountInString(out.String()), 65_536)
	require.Contains(t, out.String(), "內容不完整")
}

func TestRunSkipsAPIForEmptyOrOversizedDiff(t *testing.T) {
	for name, tc := range map[string]struct{ diff, want string }{
		"空白差異": {"", "沒有可審查的差異"},
		"超過上限": {strings.Repeat("a", 800_001), "超過上限"},
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			server := fakeAPI(t, http.StatusOK, `{}`, &calls)
			diffPath, rulesPath := inputs(t, tc.diff)

			var out strings.Builder
			require.NoError(t, run(context.Background(), server.URL, testKey, diffPath, rulesPath, &out))
			require.Zero(t, calls)
			require.Contains(t, out.String(), tc.want)
		})
	}
}

func TestRunDoesNotFollowRedirectWithKey(t *testing.T) {
	calls := 0
	target := fakeAPI(t, http.StatusOK, `{}`, &calls)
	redirect := httptest.NewServer(http.RedirectHandler(target.URL, http.StatusTemporaryRedirect))
	defer redirect.Close()
	diffPath, rulesPath := inputs(t, "+x")

	var out strings.Builder
	require.ErrorContains(t, run(context.Background(), redirect.URL, testKey, diffPath, rulesPath, &out), "307")
	require.Zero(t, calls)
}
