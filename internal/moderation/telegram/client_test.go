// 用途：以本機 HTTP 伺服器驗證 Telegram 回覆格式、分段與傳送失敗時的處理。

package telegram

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const testToken = "123:fake-token"

type sentRequest struct {
	method, path, contentType string
	body                      []byte
}

func sentRequests(t *testing.T, threadID int64, text string) []sentRequest {
	t.Helper()
	var requests []sentRequest
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		requests = append(requests, sentRequest{r.Method, r.RequestURI, r.Header.Get("Content-Type"), body})
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":123}}`))
	}))
	client := NewClient(testToken)
	client.apiBaseURL = srv.URL
	err := client.Send(t.Context(), 12345678901, threadID, text)
	srv.Close()
	require.NoError(t, err)
	return requests
}

func TestClient_SendPlainText(t *testing.T) {
	requests := sentRequests(t, 0, "<b>文字</b> & *標題*\nhttps://example.org")
	require.Len(t, requests, 1)
	r := requests[0]
	require.Equal(t, http.MethodPost, r.method)
	require.Equal(t, "/bot123:fake-token/sendMessage", r.path)
	require.Equal(t, "application/json", r.contentType)
	require.JSONEq(t, `{
		"chat_id":12345678901,
		"text":"<b>文字</b> & *標題*\nhttps://example.org",
		"link_preview_options":{"is_disabled":true}
	}`, string(r.body))
}

func TestClient_SendLongReplyToSameTopic(t *testing.T) {
	full := strings.Repeat("😺", 4096)
	line := strings.Repeat("說", 3999) + "\n"
	next := strings.Repeat("明", 100)
	cases := map[string][]string{
		"exact limit":           {full},
		"whole Unicode letters": {full, "尾"},
		"prefer lines":          {line, next},
		"leading blank lines":   {full, "\n\n" + strings.Repeat("字", 4094), "完"},
		"trailing blank lines":  {strings.Repeat("字", 4095), "完\n\n"},
	}
	for name, parts := range cases {
		t.Run(name, func(t *testing.T) {
			requests := sentRequests(t, 42, strings.Join(parts, ""))
			require.Len(t, requests, len(parts))
			for i, r := range requests {
				var msg struct {
					ChatID   int64  `json:"chat_id"`
					ThreadID int64  `json:"message_thread_id"`
					Text     string `json:"text"`
				}
				require.NoError(t, json.Unmarshal(r.body, &msg))
				require.Equal(t, int64(12345678901), msg.ChatID)
				require.Equal(t, int64(42), msg.ThreadID)
				require.Equal(t, parts[i], msg.Text)
			}
		})
	}
}

func TestClient_SendStopsAtFirstFailure(t *testing.T) {
	cases := map[string]struct {
		status int
		body   string
	}{
		"HTTP failure":       {http.StatusBadGateway, `{"ok":true}`},
		"redirect":           {http.StatusTemporaryRedirect, `{"ok":true}`},
		"API failure":        {http.StatusOK, `{"ok":false,"description":"私人回覆"}`},
		"missing ok":         {http.StatusOK, `{}`},
		"invalid JSON":       {http.StatusOK, `{"ok":true}{}`},
		"oversized response": {http.StatusOK, `{"ok":true}` + strings.Repeat(" ", 64<<10)},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var received atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if received.Add(1) == 2 {
					w.Header().Set("Location", "/redirected")
					w.WriteHeader(tc.status)
					_, _ = w.Write([]byte(tc.body))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true}`))
			}))
			defer srv.Close()
			client := NewClient(testToken)
			client.apiBaseURL = srv.URL
			err := client.Send(t.Context(), 123, 0, strings.Repeat("私人回覆", 2049))
			require.Error(t, err)
			require.NotContains(t, err.Error(), testToken)
			require.NotContains(t, err.Error(), srv.URL)
			require.NotContains(t, err.Error(), "私人回覆")
			require.Equal(t, int32(2), received.Load())
		})
	}
}

func TestClient_SendDeadlineStopsFollowingParts(t *testing.T) {
	var received atomic.Int32
	done := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-done:
		}
	}))
	defer srv.Close()
	defer close(done)
	client := NewClient(testToken)
	require.Equal(t, 10*time.Second, client.httpClient.Timeout)
	client.apiBaseURL = srv.URL
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	err := client.Send(ctx, 123, 0, strings.Repeat("私", 8200))
	require.ErrorIs(t, ctx.Err(), context.DeadlineExceeded)
	require.Error(t, err)
	require.NotContains(t, err.Error(), testToken)
	require.NotContains(t, err.Error(), srv.URL)
	require.EqualValues(t, 1, received.Load())
}

func TestClient_SendSkipsDisabledCancelledAndBlankMessages(t *testing.T) {
	var received atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		received.Add(1)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer srv.Close()

	disabled := NewClient("")
	disabled.apiBaseURL = srv.URL
	require.NoError(t, disabled.Send(t.Context(), 123, 0, "未啟用"))

	client := NewClient(testToken)
	client.apiBaseURL = srv.URL
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := client.Send(ctx, 123, 0, "私人回覆")
	require.Error(t, err)
	require.NotContains(t, err.Error(), testToken)
	require.NotContains(t, err.Error(), srv.URL)
	require.NotContains(t, err.Error(), "私人回覆")
	require.Error(t, client.Send(t.Context(), 123, 0, " \n\t"))
	require.Equal(t, int32(0), received.Load())
}

func TestFake_MessagesAreIndependentSnapshots(t *testing.T) {
	var fake Fake
	want := []Message{
		{ChatID: 123, ThreadID: 42, Text: "一"},
		{ChatID: 456, Text: "二"},
		{ChatID: 789, Text: "三"},
	}
	errs := testkit.RunConcurrently(len(want), func(i int) error {
		msg := want[i]
		err := fake.Send(t.Context(), msg.ChatID, msg.ThreadID, msg.Text)
		fake.Messages()[0].Text = "已修改"
		return err
	})
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.ElementsMatch(t, want, fake.Messages())
}
