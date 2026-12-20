// 用途：Idempotency-Key 中介層的單元測試（使用記憶體假 store）：驗證鍵格式、請求雜湊比對、
// 已完成請求的重放、處理中的回應、只在交易 commit 後補寫回應，以及不適用的情況會被忽略。

package httpx_test

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type storeKey struct{ account, key uuid.UUID }

// memStore 是只在記憶體裡保存冪等紀錄的假 store。
type memStore struct {
	mu          sync.Mutex
	records     map[storeKey]idempotency.Record
	findErr     error
	completeErr error
	finds       int
	completes   int
}

func newMemStore() *memStore { return &memStore{records: map[storeKey]idempotency.Record{}} }

func (s *memStore) Find(_ context.Context, account, key uuid.UUID) (idempotency.Record, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.finds++
	if s.findErr != nil {
		return idempotency.Record{}, false, s.findErr
	}
	rec, ok := s.records[storeKey{account, key}]
	return rec, ok, nil
}

func (s *memStore) Complete(_ context.Context, account, key uuid.UUID, r idempotency.Response) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.completes++
	if s.completeErr != nil {
		return s.completeErr
	}
	rec := s.records[storeKey{account, key}]
	rec.Completed, rec.Response = true, r
	s.records[storeKey{account, key}] = rec
	return nil
}

// register 模擬 BeginHook 在業務交易內登記鍵（commit 前紀錄尚未存在，commit 後才可見）。
func (s *memStore) register(r *idempotency.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.records[storeKey{r.AccountID, r.Key}] = idempotency.Record{RequestHash: r.Hash}
	r.MarkCommitted()
}

type idemEnv struct {
	handler http.Handler
	store   *memStore
	calls   int
	bodies  []string
}

// newIdemEnv 掛一個會員可用的 POST /things；do 是業務處理，可呼叫 commit 模擬交易成功。
func newIdemEnv(t *testing.T, p principal.Principal, store *memStore, do func(c *gin.Context, commit func()) error) *idemEnv {
	t.Helper()
	env := &idemEnv{store: store}
	ew := httpx.ErrorWriter{Logger: quiet}
	e := httpx.NewEngine(ew)
	e.Use(httpx.RequestID(), httpx.Recover(ew), func(c *gin.Context) {
		c.Request = c.Request.WithContext(principal.With(c.Request.Context(), p))
	})
	opts := mountOpts(ew)
	if store != nil {
		opts.Idempotency = store
	}
	handler := func(c *gin.Context) error {
		env.calls++
		body, err := io.ReadAll(c.Request.Body)
		require.NoError(t, err)
		env.bodies = append(env.bodies, string(body))
		commit := func() {
			req, ok := idempotency.RequestFromContext(c.Request.Context())
			if ok && store != nil {
				store.register(req)
			}
		}
		return do(c, commit)
	}
	routes := []httpx.Route{
		{Method: http.MethodPost, Path: "/things", Access: httpx.AccessSession, Handler: handler},
		{Method: http.MethodPost, Path: "/things/other", Access: httpx.AccessSession, Handler: handler},
		{
			Method: http.MethodPost, Path: "/things/protected", Access: httpx.AccessSession, Handler: handler,
			AuthorizeReplay: func(*gin.Context) error { return apperr.ErrForbidden },
		},
		{Method: http.MethodPost, Path: "/public", Access: httpx.AccessPublic, Handler: handler},
		{Method: http.MethodPost, Path: "/login", Access: httpx.AccessPublic, RateLimit: ratelimit.Login, Handler: handler},
		{Method: http.MethodPost, Path: "/guest-sessions", Access: httpx.AccessPublic, RateLimit: ratelimit.GuestCreate, Handler: handler},
		{Method: http.MethodPost, Path: "/other", Access: httpx.AccessPublic, RateLimit: ratelimit.BugReport, Handler: handler},
		{Method: http.MethodGet, Path: "/things", Access: httpx.AccessSession, Handler: handler},
	}
	require.NoError(t, httpx.Mount(e.Group("/api/v3"), opts, routes))
	env.handler = e
	return env
}

func created(c *gin.Context, commit func()) error {
	commit()
	c.Header("Set-Cookie", "a=b")
	c.JSON(http.StatusCreated, gin.H{"id": "p1"})
	return nil
}

func (e *idemEnv) do(t *testing.T, method, path, key, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequestWithContext(t.Context(), method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Idempotency-Key", key)
	}
	rec := httptest.NewRecorder()
	e.handler.ServeHTTP(rec, req)
	return rec
}

const idemKey = "0193e0a0-0000-7000-8000-00000000abcd"

func TestIdempotency_PublicByIPReplaysWithSessionAndCountsEveryRequest(t *testing.T) {
	for name, p := range map[string]principal.Principal{"訪客": guest, "會員": member} {
		t.Run(name, func(t *testing.T) {
			clk := testkit.NewClock()
			resolver := &fakeResolver{p: p}
			store := newMemStore()
			ew := httpx.ErrorWriter{Logger: quiet}
			e := httpx.NewEngine(ew)
			var replayErr error
			route := httpx.Route{
				Method: http.MethodPost, Path: "/reports", Access: httpx.AccessPublic, RateLimit: ratelimit.BugReport,
				IdempotentWithSession: true,
				AuthorizeReplay:       func(*gin.Context) error { return replayErr },
				Handler: func(c *gin.Context) error {
					if req, ok := idempotency.RequestFromContext(c.Request.Context()); ok {
						store.register(req)
					}
					c.JSON(http.StatusCreated, gin.H{"id": "p1"})
					return nil
				},
			}
			require.NoError(t, httpx.Mount(e, httpx.MountOptions{
				Errors: ew, Resolver: resolver, Clock: clk, Idempotency: store,
				Limiter: ratelimit.New(nil, clk, quiet, ratelimit.Hooks{}),
			}, []httpx.Route{route}))
			post := func(token, key string) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/reports", strings.NewReader("{}"))
				req.Header.Set("Idempotency-Key", key)
				if token != "" {
					req.AddCookie(&http.Cookie{Name: httpx.SessionCookieName, Value: token})
				}
				rec := httptest.NewRecorder()
				e.ServeHTTP(rec, req)
				return rec
			}

			require.Equal(t, http.StatusCreated, post("", "invalid").Code)
			first := post("valid", idemKey)
			require.Equal(t, http.StatusCreated, first.Code)
			require.Empty(t, first.Header().Get("Idempotent-Replayed"))
			second := post("valid", idemKey)
			require.Equal(t, http.StatusCreated, second.Code)
			require.Equal(t, "true", second.Header().Get("Idempotent-Replayed"))
			require.JSONEq(t, `{"id":"p1"}`, second.Body.String())

			resolver.resolveErr = errors.New("不應解析超額請求")
			limited := post("valid", idemKey)
			require.Equal(t, http.StatusTooManyRequests, limited.Code)
			require.Equal(t, apperr.CodeRequestRateLimited, decodeProblem(t, limited).Code)
			require.NotEmpty(t, limited.Header().Get("Retry-After"))

			clk.Advance(time.Minute)
			resolver.resolveErr = nil
			replayErr = apperr.ErrForbidden
			denied := post("valid", idemKey)
			require.Equal(t, http.StatusForbidden, denied.Code)
			require.Equal(t, apperr.CodeAccessForbidden, decodeProblem(t, denied).Code)
			require.Empty(t, denied.Header().Get("Idempotent-Replayed"))
			require.NotContains(t, denied.Body.String(), "p1")

			for range 2 {
				anon := post("", idemKey)
				require.Equal(t, http.StatusCreated, anon.Code)
				require.Empty(t, anon.Header().Get("Idempotent-Replayed"))
			}
		})
	}
}

func TestIdempotency_PublicByIPIgnoresKeysByDefault(t *testing.T) {
	env := newIdemEnv(t, member, newMemStore(), created)
	for _, path := range []string{"/login", "/guest-sessions", "/other"} {
		rec := env.do(t, http.MethodPost, "/api/v3"+path, "invalid", "{}")
		require.Equal(t, http.StatusCreated, rec.Code, path)
	}
}

func TestIdempotency_ReplaysTheStoredResponseWithoutRunningTheHandlerAgain(t *testing.T) {
	store := newMemStore()
	env := newIdemEnv(t, member, store, created)

	first := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{"a":1}`)
	require.Equal(t, http.StatusCreated, first.Code)
	require.Empty(t, first.Header().Get("Idempotent-Replayed"))
	require.Equal(t, 1, store.completes)

	second := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{"a":1}`)
	require.Equal(t, http.StatusCreated, second.Code)
	require.JSONEq(t, `{"id":"p1"}`, second.Body.String())
	require.Equal(t, first.Header().Get("Content-Type"), second.Header().Get("Content-Type"))
	require.Equal(t, "true", second.Header().Get("Idempotent-Replayed"))
	require.Equal(t, "no-store", second.Header().Get("Cache-Control"))
	require.Empty(t, second.Header().Values("Set-Cookie"), "重放不還原 Set-Cookie")
	require.Equal(t, 1, env.calls, "重放不能再執行業務")
}

func TestIdempotency_ReplaysAnErrorReturnedAfterTheTransactionCommitted(t *testing.T) {
	store := newMemStore()
	failed := apperr.Conflict("THING_COMMITTED_BUT_REJECTED", "已提交但回應錯誤")
	env := newIdemEnv(t, member, store, func(_ *gin.Context, commit func()) error {
		commit()
		return failed
	})

	first := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{"a":1}`)
	require.Equal(t, http.StatusConflict, first.Code)
	require.Empty(t, first.Header().Get("Idempotent-Replayed"))
	require.Equal(t, 1, store.completes)

	second := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{"a":1}`)
	require.Equal(t, http.StatusConflict, second.Code)
	require.Equal(t, first.Body.String(), second.Body.String())
	require.Contains(t, second.Body.String(), "THING_COMMITTED_BUT_REJECTED")
	require.Equal(t, "true", second.Header().Get("Idempotent-Replayed"))
	require.Equal(t, 1, env.calls, "重放不能再執行業務")
}

func TestIdempotency_HandlerReceivesTheOriginalBody(t *testing.T) {
	env := newIdemEnv(t, member, newMemStore(), created)
	env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{"a":1}`)
	require.Equal(t, []string{`{"a":1}`}, env.bodies)
}

func TestIdempotency_AuthorizesOnlyCompletedMatchingReplays(t *testing.T) {
	const path = "/api/v3/things/protected"
	store := newMemStore()
	env := newIdemEnv(t, member, store, created)
	first := env.do(t, http.MethodPost, path, idemKey, "{}")
	require.Equal(t, http.StatusCreated, first.Code)

	mismatch := env.do(t, http.MethodPost, path, idemKey, `{"a":1}`)
	require.Equal(t, http.StatusConflict, mismatch.Code)
	require.Equal(t, apperr.CodeIdempotencyKeyMismatch, decodeProblem(t, mismatch).Code)

	denied := env.do(t, http.MethodPost, path, idemKey, "{}")
	require.Equal(t, http.StatusForbidden, denied.Code)
	require.Equal(t, apperr.CodeAccessForbidden, decodeProblem(t, denied).Code)
	require.Empty(t, denied.Header().Get("Idempotent-Replayed"))
	require.NotContains(t, denied.Body.String(), "p1")
	require.Equal(t, 1, env.calls)
	require.Equal(t, 1, store.completes)

	store.completeErr = errors.New("db down")
	key := uuid.NewString()
	require.Equal(t, http.StatusCreated, env.do(t, http.MethodPost, path, key, "{}").Code)
	pending := env.do(t, http.MethodPost, path, key, "{}")
	require.Equal(t, http.StatusConflict, pending.Code)
	require.Equal(t, apperr.CodeRequestInProgress, decodeProblem(t, pending).Code)
	require.Equal(t, 2, env.calls)
}

func TestIdempotency_RejectsTheSameKeyForADifferentRequest(t *testing.T) {
	store := newMemStore()
	env := newIdemEnv(t, member, store, created)
	env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{"a":1}`)

	for name, tc := range map[string]struct{ path, body string }{
		"body 不同":  {"/api/v3/things", `{"a":2}`},
		"路徑不同":     {"/api/v3/things/other", `{"a":1}`},
		"query 不同": {"/api/v3/things?x=1", `{"a":1}`},
	} {
		rec := env.do(t, http.MethodPost, tc.path, idemKey, tc.body)
		require.Equal(t, http.StatusConflict, rec.Code, name)
		require.Equal(t, apperr.CodeIdempotencyKeyMismatch, decodeProblem(t, rec).Code, name)
	}
	require.Equal(t, 1, env.calls)
}

func TestIdempotency_ReportsInProgressWhenNoResponseIsStored(t *testing.T) {
	store := newMemStore()
	// 業務已 commit，但回應沒有補寫成功（例如程序當掉）。
	store.completeErr = errors.New("db down")
	env := newIdemEnv(t, member, store, created)
	first := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	require.Equal(t, http.StatusCreated, first.Code, "補寫失敗不影響已送出的回應")

	second := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	require.Equal(t, http.StatusConflict, second.Code)
	require.Equal(t, apperr.CodeRequestInProgress, decodeProblem(t, second).Code)
	require.Equal(t, 1, env.calls)
}

func TestIdempotency_DoesNotStoreWhenTheTransactionDidNotCommit(t *testing.T) {
	store := newMemStore()
	env := newIdemEnv(t, member, store, func(*gin.Context, func()) error {
		return apperr.Conflict("TEST_CONFLICT", "業務錯誤")
	})

	rec := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	require.Equal(t, http.StatusConflict, rec.Code)
	require.Zero(t, store.completes)

	// 錯誤不快取：同一個鍵可以重新執行。
	env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	require.Equal(t, 2, env.calls)
}

func TestIdempotency_RejectsInvalidKeys(t *testing.T) {
	env := newIdemEnv(t, member, newMemStore(), created)
	for _, key := range []string{"abc", "0193e0a0-0000-7000-8000-00000000abc", "urn:uuid:0193e0a0-0000-7000-8000-00000000abcd", "{0193e0a0-0000-7000-8000-00000000abcd}", " " + idemKey} {
		rec := env.do(t, http.MethodPost, "/api/v3/things", key, `{}`)
		require.Equal(t, http.StatusBadRequest, rec.Code, key)
		require.Equal(t, apperr.CodeIdempotencyKeyInvalid, decodeProblem(t, rec).Code, key)
	}
	require.Zero(t, env.calls)
}

func TestIdempotency_IgnoresRequestsItDoesNotApplyTo(t *testing.T) {
	t.Run("沒有帶鍵", func(t *testing.T) {
		store := newMemStore()
		env := newIdemEnv(t, member, store, created)
		env.do(t, http.MethodPost, "/api/v3/things", "", `{}`)
		require.Zero(t, store.finds)
		require.Equal(t, 1, env.calls)
	})
	t.Run("GET 忽略鍵，即使格式不合法", func(t *testing.T) {
		store := newMemStore()
		env := newIdemEnv(t, member, store, created)
		rec := env.do(t, http.MethodGet, "/api/v3/things", "not-a-uuid", "")
		require.Equal(t, http.StatusCreated, rec.Code)
		require.Zero(t, store.finds)
	})
	t.Run("沒有 session 的請求忽略鍵", func(t *testing.T) {
		store := newMemStore()
		env := newIdemEnv(t, principal.Principal{}, store, created)
		rec := env.do(t, http.MethodPost, "/api/v3/public", idemKey, `{}`)
		require.Equal(t, http.StatusCreated, rec.Code)
		require.Zero(t, store.finds)
		env.do(t, http.MethodPost, "/api/v3/public", idemKey, `{}`)
		require.Equal(t, 2, env.calls)
	})
	t.Run("沒有設定 store 時忽略鍵", func(t *testing.T) {
		env := newIdemEnv(t, member, nil, created)
		env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
		env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
		require.Equal(t, 2, env.calls)
	})
}

func TestIdempotency_KeysAreScopedPerAccount(t *testing.T) {
	store := newMemStore()
	other := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember}
	a := newIdemEnv(t, member, store, created)
	b := newIdemEnv(t, other, store, created)
	a.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	rec := b.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	require.Equal(t, http.StatusCreated, rec.Code)
	require.Empty(t, rec.Header().Get("Idempotent-Replayed"))
	require.Equal(t, 1, b.calls)
}

func TestIdempotency_StoreFailureIsAnInternalError(t *testing.T) {
	store := newMemStore()
	store.findErr = errors.New("db down")
	env := newIdemEnv(t, member, store, created)
	rec := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	require.Equal(t, http.StatusInternalServerError, rec.Code)
	require.Equal(t, apperr.CodeSystemInternalError, decodeProblem(t, rec).Code)
	require.Zero(t, env.calls)
}

func TestIdempotency_SkipsStoringOversizedResponses(t *testing.T) {
	store := newMemStore()
	env := newIdemEnv(t, member, store, func(c *gin.Context, commit func()) error {
		commit()
		c.Data(http.StatusOK, "text/plain", []byte(strings.Repeat("x", idempotency.MaxResponseBytes+1)))
		return nil
	})
	rec := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	require.Equal(t, http.StatusOK, rec.Code)
	require.Equal(t, idempotency.MaxResponseBytes+1, rec.Body.Len(), "回應照常完整送出")
	require.Zero(t, store.completes)
}

func TestIdempotency_ReplaysEmptyResponses(t *testing.T) {
	store := newMemStore()
	env := newIdemEnv(t, member, store, func(c *gin.Context, commit func()) error {
		commit()
		c.Status(http.StatusNoContent)
		return nil
	})
	env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	rec := env.do(t, http.MethodPost, "/api/v3/things", idemKey, `{}`)
	require.Equal(t, http.StatusNoContent, rec.Code)
	require.Empty(t, rec.Body.String())
	require.Equal(t, "true", rec.Header().Get("Idempotent-Replayed"))
	require.Equal(t, 1, env.calls)
}
