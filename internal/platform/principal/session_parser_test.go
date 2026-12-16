// 用途：SessionParser 的單元測試：驗證空 token、有效 session 不計數、
// 同來源 IP 達無效 cookie 上限後在查詢前攔截並附 Retry-After、時間推進重置與容量上限淘汰。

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

	// 連續 20 次無效 token 後，第 21 次應被攔截並附 Retry-After，且不再呼叫 Resolver。
	res.calls = 0
	for range 20 {
		p, err = parser.Resolve(t.Context(), "bad-token", "192.0.2.1")
		require.NoError(t, err)
		require.False(t, p.HasSession())
	}
	require.Equal(t, 20, res.calls)

	_, err = parser.Resolve(t.Context(), "bad-token", "192.0.2.1")
	testkit.RequireCode(t, err, apperr.CodeRequestRateLimited)
	ae, ok := apperr.As(err)
	require.True(t, ok)
	require.Equal(t, http.StatusTooManyRequests, ae.Kind.HTTPStatus())
	require.Greater(t, ae.RetryAfter, time.Duration(0))
	require.Equal(t, 20, res.calls)

	// 其他來源 IP 不受影響。
	p, err = parser.Resolve(t.Context(), "bad-token", "192.0.2.2")
	require.NoError(t, err)
	require.False(t, p.HasSession())
	require.Equal(t, 21, res.calls)

	// 時間推進 1 分鐘後，原 IP 額度重置。
	clk.Advance(time.Minute)
	p, err = parser.Resolve(t.Context(), "bad-token", "192.0.2.1")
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

	// 大量不同 IP 觸發容量上限淘汰（10,000），確認最舊 IP 被淘汰後仍可正常查詢而不失控成長。
	res.resolveFn = nil
	res.tokens = map[string]principal.Principal{}
	for i := range 20 {
		_, err = parser.Resolve(t.Context(), "bad", "ip:oldest")
		require.NoError(t, err)
		_ = i
	}
	_, err = parser.Resolve(t.Context(), "bad", "ip:oldest")
	testkit.RequireCode(t, err, apperr.CodeRequestRateLimited)

	for i := range 10_005 {
		_, err = parser.Resolve(t.Context(), "bad", fmt.Sprintf("ip:fill:%d", i))
		require.NoError(t, err)
	}

	callsBefore := res.calls
	_, err = parser.Resolve(t.Context(), "bad", "ip:oldest")
	require.NoError(t, err)
	require.Equal(t, callsBefore+1, res.calls)
}
