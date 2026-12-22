//go:build integration

// 用途：驗證玩家代碼撞碼不會觸發含有代碼的 PostgreSQL 錯誤，也不會出現在 HTTP 日誌。

package app_test

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type playerCodeProbe struct {
	expected   []byte
	queries    atomic.Int32
	violations atomic.Int32
	logs       atomic.Int32
	leaked     atomic.Bool
}

func (p *playerCodeProbe) Write(line []byte) (int, error) {
	p.logs.Add(1)
	if bytes.Contains(bytes.ToUpper(line), p.expected) {
		p.leaked.Store(true)
	}
	return len(line), nil
}

func (p *playerCodeProbe) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	p.queries.Add(1)
	return ctx
}

func (p *playerCodeProbe) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	// 23505 的 DETAIL 會包含衝突的鍵值，應在 PostgreSQL 產生錯誤前攔下。
	if db.IsUniqueViolation(data.Err, "characters_player_code_uq") {
		p.violations.Add(1)
	}
}

func newPlayerCodeServer(t *testing.T, expectedCode string) (identityServer, *discord.Fake, *playerCodeProbe) {
	t.Helper()
	ctx := t.Context()
	dc := discord.NewFake(frontend + "/auth/discord/callback")
	platform := testPlatform(t, config.EnvDemo, dc, testkit.NewRedis(t))
	probe := &playerCodeProbe{expected: []byte(expectedCode)}
	platform.Logger = slog.New(slog.NewTextHandler(probe, nil))
	cfg := platform.Pool.Config()
	cfg.ConnConfig.Tracer = probe
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	platform.Pool = pool
	c := buildTestContainer(t, platform)
	handler, _, err := c.HTTPHandler()
	require.NoError(t, err)
	return startIdentityServer(t, c, handler), dc, probe
}

func TestPlayerCodeConflict_NoDatabaseErrorOrLogValue(t *testing.T) {
	s, dc, probe := newPlayerCodeServer(t, "QA9P5Z2")
	ctx := t.Context()
	pool := s.pool

	members := []partyActor{s.member(t, "FIRST", 10), s.member(t, "SECOND", 20)}
	checkConflict := func(response result) {
		t.Helper()
		require.Equal(t, http.StatusConflict, response.status)
		require.Equal(t, "IDENTITY_PLAYER_CODE_TAKEN", problem(t, response).Code)
		require.NotContains(t, string(bytes.ToUpper(response.body)), "QA9P5Z2")
	}
	change := func(member partyActor, body string) result {
		response, _ := s.send(t, http.MethodPatch, "/me/characters/"+member.characterID.String(), randomIP(), member.token, body)
		return response
	}

	// 等兩筆請求都在爭取同一個尚未使用的代碼後才放行，避免只測到循序撞碼。
	gate, err := pool.Begin(ctx)
	require.NoError(t, err)
	var changes sync.WaitGroup
	defer func() {
		_ = testkit.Rollback(gate)
		changes.Wait()
	}()
	_, err = gate.Exec(ctx, `SELECT pg_advisory_xact_lock(1869835590, hashtext($1))`, "QA9P5Z2")
	require.NoError(t, err)
	bodies := []string{`{"player_code":" qa9p5z2 "}`, `{"player_code":"QA9P5Z2"}`}
	results := make([]result, len(members))
	for i := range members {
		changes.Go(func() { results[i] = change(members[i], bodies[i]) })
	}
	require.Eventually(t, func() bool {
		var waiting int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM pg_stat_activity
			WHERE datname = current_database() AND wait_event_type = 'Lock'
			  AND query LIKE '%pg_advisory_xact_lock%'`).Scan(&waiting)
		return err == nil && waiting == 2
	}, 3*time.Second, 20*time.Millisecond)
	require.NoError(t, gate.Commit(ctx))
	changes.Wait()
	winner := -1
	for i, response := range results {
		if response.status == http.StatusOK {
			require.Equal(t, -1, winner)
			winner = i
		} else {
			checkConflict(response)
		}
	}
	require.NotEqual(t, -1, winner)
	var count int
	require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM identity.characters WHERE player_code = $1`, "QA9P5Z2").Scan(&count))
	require.Equal(t, 1, count)
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), members[0].token,
		`{"code":"SUB","name":"分身","job_class_id":100,"level":1,"player_code":"qa9p5z2"}`)
	checkConflict(created)
	guest := s.guest(t)
	for _, token := range []string{"", guest} {
		registered, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), token,
			`{"code":"QUICK","pin":"1234","name":"新會員","job_class_id":100,"level":1,"player_code":"QA9P5Z2"}`)
		checkConflict(registered)
	}
	grant := s.pendingUpgrade(t, dc, guest, "guest-log-check")
	confirmed, _ := s.confirmUpgrade(t, guest, grant, `{"name":"新會員","job_class_id":100,"level":1,"player_code":"Qa9P5z2"}`)
	checkConflict(confirmed)
	released := change(members[winner], `{"player_code":"OTHER44"}`)
	require.Equal(t, http.StatusOK, released.status)
	reused := change(members[1-winner], `{"player_code":"qa9p5z2"}`)
	require.Equal(t, http.StatusOK, reused.status)
	require.Contains(t, string(reused.body), `"player_code":"QA9P5Z2"`)
	checkPlayerCodeLogs(t, s, probe)
}

func checkPlayerCodeLogs(t *testing.T, s identityServer, probe *playerCodeProbe) {
	t.Helper()
	s.srv.Close()
	require.Positive(t, probe.logs.Load())
	require.False(t, probe.leaked.Load())
	require.Positive(t, probe.queries.Load())
	require.Zero(t, probe.violations.Load(), "預期的撞碼不得觸發含鍵值的唯一索引錯誤")
}

func TestPlayerCodeConflict_PendingRegistration(t *testing.T) {
	for _, tc := range []struct {
		name        string
		guest, seed bool
	}{
		{name: "同時註冊"},
		{name: "訪客升級", guest: true},
		{name: "示範角色只撞玩家代碼", seed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, probe := newPlayerCodeServer(t, "DEMO0003")
			ctx := t.Context()
			var token string
			if tc.guest {
				token = s.guest(t)
			}
			// 先到者已寫入兩個代碼，仍在等 session 表，其他連線還看不到它。
			gate, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			var wg sync.WaitGroup
			defer func() {
				_ = testkit.Rollback(gate)
				wg.Wait()
			}()
			_, err = gate.Exec(ctx, `LOCK TABLE identity.sessions IN SHARE MODE`)
			require.NoError(t, err)
			var blocker int
			require.NoError(t, gate.QueryRow(ctx, `SELECT pg_backend_pid()`).Scan(&blocker))
			const body = `{"code":"EARLY","pin":"1234","name":"玩家","job_class_id":100,"level":60,"player_code":"demo0003"}`
			var first, second result
			var firstErr, secondErr error
			wg.Go(func() {
				first, _, firstErr = s.sendRequest(ctx, http.MethodPost, "/auth/quick-login", randomIP(), "", body)
			})
			registration := s.waitForPartyQueryLock(t, blocker, "identity.sessions")

			var counts identity.SeedCounts
			var seedErr error
			if tc.seed {
				seeder := identity.NewSeeder(identity.SeederDeps{
					Tx: s.container.Tx, Clock: s.clk, Logger: s.container.Logger, PINPepper: testPINPepper,
				})
				wg.Go(func() { counts, seedErr = seeder.SeedDemo(ctx, identity.DefaultDemoAccounts()) })
			} else {
				wg.Go(func() {
					second, _, secondErr = s.sendRequest(ctx, http.MethodPost, "/auth/quick-login", randomIP(), token, body)
				})
			}
			s.waitForPartyQueryLock(t, registration, "pg_advisory_xact_lock")
			require.NoError(t, gate.Commit(ctx))
			wg.Wait()
			require.NoError(t, firstErr)
			require.NoError(t, secondErr)
			require.Equal(t, http.StatusOK, first.status)
			if tc.seed {
				require.NoError(t, seedErr)
				require.Equal(t, identity.SeedCounts{Accounts: 2, Characters: 2}, counts)
				s.requireGuildCount(t, 0, `SELECT count(*) FROM identity.accounts WHERE id = '01900000-0000-7000-8000-000000000102'`)
				s.requireGuildCount(t, 0, `SELECT count(*) FROM identity.characters WHERE code IN ('DEMO01','DEMO01B')`)
			} else {
				require.Equal(t, http.StatusConflict, second.status)
				require.Equal(t, "IDENTITY_CODE_TAKEN", problem(t, second).Code)
				require.Empty(t, second.header.Get("X-Oneshort-Session"))
				if tc.guest {
					me, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")
					require.Equal(t, http.StatusOK, me.status)
					require.Contains(t, string(me.body), `"kind":"GUEST"`)
				}
			}
			s.requireGuildCount(t, 1, `SELECT count(*) FROM identity.characters WHERE code='EARLY' AND player_code='DEMO0003'`)
			checkPlayerCodeLogs(t, s, probe)
		})
	}
}
