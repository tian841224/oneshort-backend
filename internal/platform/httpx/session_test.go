// 用途：Session 中介層的單元測試：解析出的登入者放進 context、延展時以同一個 token 重設 cookie、
// 延展失敗不影響請求、解析失敗回 500，以及清除 cookie 的屬性與移除同一回應中先前寫入的 session cookie。

package httpx_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// fakeResolver 是 principal.Resolver 的手寫 fake：只認得 token "valid"。
type fakeResolver struct {
	p          principal.Principal
	resolveErr error
	ext        principal.Extension
	touchErr   error
	touched    []uuid.UUID
}

func (f *fakeResolver) Resolve(_ context.Context, token string) (principal.Principal, error) {
	if f.resolveErr != nil {
		return principal.Principal{}, f.resolveErr
	}
	if token != "valid" {
		return principal.Principal{}, nil
	}
	return f.p, nil
}

func (f *fakeResolver) Touch(_ context.Context, id uuid.UUID) (principal.Extension, error) {
	f.touched = append(f.touched, id)
	return f.ext, f.touchErr
}

// whoAmI 回傳 context 中登入者的帳號種類。
func whoAmI(c *gin.Context) {
	c.String(http.StatusOK, string(principal.From(c.Request.Context()).Kind))
}

func sessionRequest(t *testing.T, r *fakeResolver, token string) *httptest.ResponseRecorder {
	t.Helper()
	h := withRoute(httpx.Session(r, httpx.ErrorWriter{Logger: quiet}), whoAmI)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/api/v3/things", nil)
	if token != "" {
		req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: token})
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

var guest = principal.Principal{AccountID: uuid.New(), Kind: principal.KindGuest, SessionID: uuid.New()}

func TestSession_ResolvesPrincipalWithoutRefreshingCookie(t *testing.T) {
	r := &fakeResolver{p: guest}

	rec := sessionRequest(t, r, "valid")

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "GUEST", rec.Body.String())
	require.Equal(t, []uuid.UUID{guest.SessionID}, r.touched)
	require.Empty(t, rec.Result().Cookies(), "沒有延展時不寫 cookie")
}

func TestSession_RefreshesCookieWhenExtended(t *testing.T) {
	r := &fakeResolver{p: guest, ext: principal.Extension{Extended: true, CookieMaxAge: 48 * time.Hour}}

	rec := sessionRequest(t, r, "valid")

	require.Equal(t, http.StatusOK, rec.Code)
	cookies := rec.Result().Cookies()
	require.Len(t, cookies, 1)
	require.Equal(t, "valid", cookies[0].Value, "沿用同一個 token")
	require.Equal(t, 48*60*60, cookies[0].MaxAge)
	require.True(t, cookies[0].HttpOnly)
	require.True(t, cookies[0].Secure)
	require.Equal(t, http.SameSiteLaxMode, cookies[0].SameSite)
	require.Equal(t, "/", cookies[0].Path)
	require.Empty(t, rec.Header().Get("X-Oneshort-Session"))
}

func TestSession_TouchFailureDoesNotFailRequest(t *testing.T) {
	r := &fakeResolver{p: guest, touchErr: errors.New("db down")}

	rec := sessionRequest(t, r, "valid")

	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, "GUEST", rec.Body.String())
	require.Empty(t, rec.Result().Cookies())
}

func TestSession_AnonymousWithoutCookieOrUnknownToken(t *testing.T) {
	for name, token := range map[string]string{"no cookie": "", "unknown": "stale"} {
		t.Run(name, func(t *testing.T) {
			r := &fakeResolver{p: guest}

			rec := sessionRequest(t, r, token)

			require.Equal(t, http.StatusOK, rec.Code)
			require.Empty(t, rec.Body.String())
			require.Empty(t, r.touched, "匿名請求不延展")
		})
	}
}

func TestSession_ResolveErrorIsInternal(t *testing.T) {
	r := &fakeResolver{resolveErr: errors.New("db down")}

	rec := sessionRequest(t, r, "valid")

	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, apperr.CodeSystemInternalError, decodeProblem(t, rec).Code)
}

func TestClearSessionCookie_ExpiresCookieImmediately(t *testing.T) {
	h := withRoute(func(c *gin.Context) { c.Next() }, func(c *gin.Context) {
		httpx.SetSessionCookie(c, "old-token", time.Hour) // 例如中介層延展時重設的 cookie
		http.SetCookie(c.Writer, &http.Cookie{Name: "other", Value: "kept"})
		httpx.ClearSessionCookie(c)
		c.Status(http.StatusNoContent)
	})
	rec := httptest.NewRecorder()

	h.ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/api/v3/things", nil))

	cookies := rec.Result().Cookies()
	require.Len(t, cookies, 2, "先前的 session cookie 被移除，其他 cookie 保留")
	require.Equal(t, "other", cookies[0].Name)
	ck := cookies[1]
	require.Equal(t, httpx.SessionCookieName, ck.Name)
	require.Empty(t, ck.Value)
	require.Less(t, ck.MaxAge, 0)
	require.True(t, ck.HttpOnly)
	require.True(t, ck.Secure)
	require.Equal(t, "/", ck.Path)
}
