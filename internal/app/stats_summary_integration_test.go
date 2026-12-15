//go:build integration

// 用途：核對公開摘要與管理統計的掛載範圍、欄位、會員快取與隊伍狀態。

package app_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/stats"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestStatsSummary_NotMountedByDefault(t *testing.T) {
	c := newContainer(t)
	for _, env := range []config.Env{config.EnvLocal, config.EnvDemo, config.EnvProduction} {
		t.Run(string(env), func(t *testing.T) {
			c.Config.AppEnv = env
			h, _, err := c.HTTPHandler()
			require.NoError(t, err)
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			r := do(t, srv, http.MethodGet, app.APIPrefix+"/stats/summary", origin(frontend))
			require.Equal(t, http.StatusNotFound, r.status)
			require.Equal(t, apperr.CodeRequestNotFound, problem(t, r).Code)
		})
	}
}

func TestStatsSummary_PublicCacheAndLiveAdminCounts(t *testing.T) {
	c := newContainer(t)
	h, err := c.HTTPHandlerWithTestRoutes(slices.Concat(c.Stats.SummaryRoutes(), c.Moderation.AdminRoutes()))
	require.NoError(t, err)
	s := startIdentityServer(t, c, h)
	admin := s.contentAdmin(t, "STADMIN")
	s.guestActor(t)
	check := func(actor partyActor, path, want string) {
		t.Helper()
		r := s.membershipRequest(t, actor, http.MethodGet, path, "", http.StatusOK)
		require.JSONEq(t, want, string(r.body))
	}
	check(partyActor{}, "/stats/summary", `{"total_users":1}`)
	check(admin, "/admin/stats", `{"total_users":1,"active_parties":0}`)
	owner := s.member(t, "STOWNER", 80)
	path := s.membershipGuild(t, owner, `{"name":"統計公會","join_mode":"OPEN"}`)
	hidden := s.guildParty(t, path, owner)
	s.patchParty(t, owner, hidden.ID, `{"hidden":true}`, 200)
	s.clk.Advance(59 * time.Second)
	check(owner, "/stats/summary", `{"total_users":1}`)
	check(admin, "/admin/stats", `{"total_users":2,"active_parties":1}`)
	s.disbandParty(t, owner, hidden.ID, 204)
	s.clk.Advance(time.Second)
	check(partyActor{}, "/stats/summary", `{"total_users":2}`)
	check(admin, "/admin/stats", `{"total_users":2,"active_parties":0}`)
}

// 除了指定失敗的那一次，會員數均由身分模組查詢實際資料庫。
type summaryMemberCounter struct {
	identity *identity.Module
	calls    atomic.Int64
	failNext atomic.Bool
}

func (c *summaryMemberCounter) CountMembers(ctx context.Context, q db.Querier) (int64, error) {
	c.calls.Add(1)
	if c.failNext.Swap(false) {
		return 0, apperr.ErrInternal
	}
	return c.identity.CountMembers(ctx, q)
}

func TestStatsSummary_ConcurrentRefreshAndRetry(t *testing.T) {
	c := newContainer(t)
	counter := &summaryMemberCounter{identity: c.Identity}
	summary := stats.New(stats.Deps{Clock: c.Clock, Pool: c.Pool, Identity: counter})
	h, err := c.HTTPHandlerWithTestRoutes(summary.SummaryRoutes())
	require.NoError(t, err)
	s := startIdentityServer(t, c, h)
	fail := func() {
		t.Helper()
		counter.failNext.Store(true)
		r := s.membershipRequest(t, partyActor{}, http.MethodGet, "/stats/summary", "", http.StatusInternalServerError)
		require.Equal(t, apperr.CodeSystemInternalError, problem(t, r).Code)
		require.NotContains(t, string(r.body), "total_users")
	}
	refresh := func(want string) {
		t.Helper()
		before := counter.calls.Load()
		var replies [8]*httptest.ResponseRecorder
		testkit.RunConcurrently(len(replies), func(i int) error {
			req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, app.APIPrefix+"/stats/summary", nil)
			req.Header.Set("X-Forwarded-For", randomIP())
			replies[i] = httptest.NewRecorder()
			h.ServeHTTP(replies[i], req)
			return nil
		})
		for _, r := range replies {
			require.Equal(t, http.StatusOK, r.Code, r.Body.String())
			require.JSONEq(t, want, r.Body.String())
		}
		require.Equal(t, before+1, counter.calls.Load(), "同一批查詢應只重新計算一次會員數")
	}

	s.member(t, "FIRST", 80)
	fail()
	refresh(`{"total_users":1}`)
	s.member(t, "SECOND", 80)
	s.clk.Advance(time.Minute)
	refresh(`{"total_users":2}`)
	s.member(t, "THIRD", 80)
	s.clk.Advance(time.Minute)
	fail()
	refresh(`{"total_users":3}`)
}
