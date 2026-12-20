// 用途：SessionParser 的單元測試：驗證空 token、有效 session 不計數、
// 同來源 IP 達無效 cookie 上限後在查詢前攔截並附 Retry-After、時間推進重置與容量上限淘汰，
// 以及已知無效 token 在有效期限內直接當成匿名、不查詢也不計數。

package principal_test

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type fakeParserResolver struct {
	tokens    map[string]principal.Principal
	calls     int
	resolveFn func(token string) (principal.Principal, error)
}

func (r *fakeParserResolver) Resolve(_ context.Context, token string) (principal.Principal, error) {
	r.calls++
	if r.resolveFn != nil {
		return r.resolveFn(token)
	}
	return r.tokens[token], nil
}

func (r *fakeParserResolver) Touch(context.Context, uuid.UUID) (principal.Extension, error) {
	return principal.Extension{}, nil
}

func TestSessionParser_InvalidFloodProtection(t *testing.T) {
	clk := testkit.NewClock()
	valid := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindMember}
	res := &fakeParserResolver{tokens: map[string]principal.Principal{"valid-token": valid}}
	parser := principal.NewSessionParser(res, clk)

	// 空 token 直接回傳匿名，不觸發 Resolver。
	p, err := parser.Resolve(t.Context(), "", "192.0.2.1")
	require.NoError(t, err)
	require.False(t, p.HasSession())
	require.Equal(t, 0, res.calls)

	// 有效 token 不應計入無效次數。
	for range 25 {
		p, err = parser.Resolve(t.Context(), "valid-token", "192.0.2.1")
		require.NoError(t, err)
		require.Equal(t, valid, p)
	}
	require.Equal(t, 25, res.calls)

	// 連續 20 個不同的無效 token 後，第 21 個應被攔截並附 Retry-After，且不再呼叫 Resolver。
	res.calls = 0
	for i := range 20 {
		p, err = parser.Resolve(t.Context(), fmt.Sprintf("bad-token-%d", i), "192.0.2.1")
		require.NoError(t, err)
		require.False(t, p.HasSession())
	}
	require.Equal(t, 20, res.calls)

	_, err = parser.Resolve(t.Context(), "bad-token-20", "192.0.2.1")
	testkit.RequireCode(t, err, apperr.CodeRequestRateLimited)
	ae, ok := apperr.As(err)
	require.True(t, ok)
	require.Equal(t, http.StatusTooManyRequests, ae.Kind.HTTPStatus())
	require.Greater(t, ae.RetryAfter, time.Duration(0))
	require.Equal(t, 20, res.calls)

	// 其他來源 IP 不受影響。
	p, err = parser.Resolve(t.Context(), "bad-token-21", "192.0.2.2")
	require.NoError(t, err)
	require.False(t, p.HasSession())
	require.Equal(t, 21, res.calls)

	// 時間推進 1 分鐘後，原 IP 額度重置。
	clk.Advance(time.Minute)
	p, err = parser.Resolve(t.Context(), "bad-token-22", "192.0.2.1")
	require.NoError(t, err)
	require.False(t, p.HasSession())
	require.Equal(t, 22, res.calls)
}

func TestSessionParser_PropagatesResolverErrorsAndBoundsMemory(t *testing.T) {
	clk := testkit.NewClock()
	boom := errors.New("db unavailable")
	res := &fakeParserResolver{
		resolveFn: func(string) (principal.Principal, error) {
			return principal.Principal{}, boom
		},
	}
	parser := principal.NewSessionParser(res, clk)

	_, err := parser.Resolve(t.Context(), "bad-token", "192.0.2.9")
	require.ErrorIs(t, err, boom)

	// 查詢失敗的 token 不會被記成無效，恢復後再出現時照常查詢。
	res.resolveFn = nil
	res.tokens = map[string]principal.Principal{}
	callsBefore := res.calls
	_, err = parser.Resolve(t.Context(), "bad-token", "192.0.2.9")
	require.NoError(t, err)
	require.Equal(t, callsBefore+1, res.calls)

	// 大量不同 IP 觸發容量上限淘汰（10,000），確認最舊 IP 被淘汰後仍可正常查詢而不失控成長。
	for i := range 20 {
		_, err = parser.Resolve(t.Context(), fmt.Sprintf("oldest-%d", i), "ip:oldest")
		require.NoError(t, err)
	}
	_, err = parser.Resolve(t.Context(), "oldest-20", "ip:oldest")
	testkit.RequireCode(t, err, apperr.CodeRequestRateLimited)

	for i := range 10_005 {
		_, err = parser.Resolve(t.Context(), fmt.Sprintf("fill-%d", i), fmt.Sprintf("ip:fill:%d", i))
		require.NoError(t, err)
	}

	callsBefore = res.calls
	_, err = parser.Resolve(t.Context(), "oldest-21", "ip:oldest")
	require.NoError(t, err)
	require.Equal(t, callsBefore+1, res.calls)
}

func TestSessionParser_KnownInvalidTokenCountsOnce(t *testing.T) {
	clk := testkit.NewClock()
	valid := principal.Principal{AccountID: uuid.New(), SessionID: uuid.New(), Kind: principal.KindGuest}
	res := &fakeParserResolver{tokens: map[string]principal.Principal{"valid-token": valid}}
	parser := principal.NewSessionParser(res, clk)

	// 同一個過期 cookie 連續帶 25 次（例如一頁載入大量頭像）：只查一次，也不會用完來源 IP 額度。
	for i := range 25 {
		p, err := parser.Resolve(t.Context(), "expired-token", "192.0.2.1")
		require.NoError(t, err, "第 %d 次", i+1)
		require.False(t, p.HasSession())
	}
	require.Equal(t, 1, res.calls)

	// 已知無效 token 只計一次，同一 IP 還能再解析 19 個不同的無效 token，第 20 個才被擋下。
	for i := range 19 {
		_, err := parser.Resolve(t.Context(), fmt.Sprintf("other-%d", i), "192.0.2.1")
		require.NoError(t, err)
	}
	_, err := parser.Resolve(t.Context(), "other-19", "192.0.2.1")
	testkit.RequireCode(t, err, apperr.CodeRequestRateLimited)
	require.Equal(t, 20, res.calls)

	// 額度用完後，已知無效 token 仍直接當成匿名，不回 429。
	p, err := parser.Resolve(t.Context(), "expired-token", "192.0.2.1")
	require.NoError(t, err)
	require.False(t, p.HasSession())
	require.Equal(t, 20, res.calls)

	// 有效 token 不會被記成無效，每次都查詢並回傳身分。
	for range 3 {
		p, err = parser.Resolve(t.Context(), "valid-token", "192.0.2.9")
		require.NoError(t, err)
		require.Equal(t, valid, p)
	}
	require.Equal(t, 23, res.calls)

	// 滿 10 分鐘後記錄失效，重新查詢一次。
	clk.Advance(10 * time.Minute)
	_, err = parser.Resolve(t.Context(), "expired-token", "192.0.2.2")
	require.NoError(t, err)
	require.Equal(t, 24, res.calls)
}

func TestSessionParser_KnownInvalidTokensAreBounded(t *testing.T) {
	clk := testkit.NewClock()
	res := &fakeParserResolver{tokens: map[string]principal.Principal{}}
	parser := principal.NewSessionParser(res, clk)

	// 記住 10,000 個無效 token 後再多一個，最舊的那個被淘汰，下次出現時重新查詢。
	for i := range 10_001 {
		_, err := parser.Resolve(t.Context(), fmt.Sprintf("tok-%d", i), fmt.Sprintf("ip:%d", i))
		require.NoError(t, err)
	}
	require.Equal(t, 10_001, res.calls)

	_, err := parser.Resolve(t.Context(), "tok-10000", "ip:again")
	require.NoError(t, err)
	require.Equal(t, 10_001, res.calls, "最新的 token 仍在記錄中")

	_, err = parser.Resolve(t.Context(), "tok-0", "ip:again")
	require.NoError(t, err)
	require.Equal(t, 10_002, res.calls, "最舊的 token 已被淘汰")
}
