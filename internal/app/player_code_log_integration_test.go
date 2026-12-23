//go:build integration

// 用途：驗證玩家代碼與註冊帳號撞號不會觸發含有該值的 PostgreSQL 錯誤，也不會出現在 HTTP 日誌。

package app_test

import (
	"bytes"
	"context"
	"fmt"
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
	if db.IsUniqueViolation(data.Err, "characters_player_code_uq") || db.IsUniqueViolation(data.Err, "accounts_account_name_uq") {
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
		`{"name":"分身","job_class_id":100,"level":1,"player_code":"qa9p5z2"}`)
	checkConflict(created)
	guest := s.guest(t)
	registered, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest,
		`{"intent":"register","account_name":"QUICK","pin":"1234","name":"新會員","job_class_id":100,"level":1,"player_code":"QA9P5Z2"}`)
	checkConflict(registered)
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

// 先到者已占用鍵值但尚未提交時，後到者必須等待並回報占用，不能碰到唯一索引錯誤。
func TestIdentityKeyConflict_PendingTransaction(t *testing.T) {
	const upgrade = `{"intent":"register","account_name":"%s","pin":"1234","name":"玩家","job_class_id":100,"level":60,"player_code":"%s"}`
	for _, tc := range []struct {
		name, key                string
		sameAccount, guest, seed bool
	}{
		{name: "同時註冊相同帳號", key: "PENDING9", sameAccount: true},
		{name: "訪客以相同帳號升級", key: "PENDING9", sameAccount: true, guest: true},
		{name: "同時使用相同玩家代碼建角", key: "DEMO0003"},
		{name: "訪客以相同玩家代碼升級", key: "DEMO0003", guest: true},
		{name: "示範角色只撞玩家代碼", key: "DEMO0003", seed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, probe := newPlayerCodeServer(t, tc.key)
			ctx := t.Context()
			register := func(name string) (string, string) {
				return "/auth/quick-login", fmt.Sprintf(`{"intent":"register","account_name":%q,"pin":"1234"}`, name)
			}
			const character = `{"name":"玩家","job_class_id":100,"level":60,"player_code":"demo0003"}`
			var firstToken, secondToken string
			firstPath, firstBody := register("pending9")
			secondPath, secondBody := firstPath, firstBody
			wantFirst, wantCode := http.StatusOK, "IDENTITY_ACCOUNT_NAME_TAKEN"
			if !tc.sameAccount {
				firstToken, secondToken = s.registerAccount(t, "EARLY"), s.registerAccount(t, "LATER")
				firstPath, firstBody = "/me/characters", character
				secondPath, secondBody = firstPath, firstBody
				wantFirst, wantCode = http.StatusCreated, "IDENTITY_PLAYER_CODE_TAKEN"
			}
			if tc.guest {
				secondToken = s.guest(t)
				secondPath = "/auth/quick-login"
				secondBody = fmt.Sprintf(upgrade, "PENDING9", "OTHER123")
				if !tc.sameAccount {
					secondBody = fmt.Sprintf(upgrade, "UPGRADE", "demo0003")
				}
			}
			// 先到者已寫入鍵值但還不能提交，其他連線還看不到它。
			gate, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			var wg sync.WaitGroup
			defer func() {
				_ = testkit.Rollback(gate)
				wg.Wait()
			}()
			table, when := "identity.characters", "NEW.player_code = 'DEMO0003'"
			if tc.sameAccount {
				table, when = "identity.accounts", "NEW.account_name = 'PENDING9'"
			}
			blocker := s.holdInserts(t, gate, table, when)
			var first, second result
			var firstErr, secondErr error
			wg.Go(func() {
				first, _, firstErr = s.sendRequest(ctx, http.MethodPost, firstPath, randomIP(), firstToken, firstBody)
			})
			pending := s.waitForPartyQueryLock(t, blocker, table)

			var counts identity.SeedCounts
			var seedErr error
			if tc.seed {
				seeder := identity.NewSeeder(identity.SeederDeps{
					Tx: s.container.Tx, Clock: s.clk, Logger: s.container.Logger, PINPepper: testPINPepper,
				})
				wg.Go(func() { counts, seedErr = seeder.SeedDemo(ctx, identity.DefaultDemoAccounts()) })
			} else {
				wg.Go(func() {
					second, _, secondErr = s.sendRequest(ctx, http.MethodPost, secondPath, randomIP(), secondToken, secondBody)
				})
			}
			s.waitForPartyQueryLock(t, pending, "pg_advisory_xact_lock")
			require.NoError(t, gate.Commit(ctx))
			wg.Wait()
			require.NoError(t, firstErr)
			require.NoError(t, secondErr)
			require.Equal(t, wantFirst, first.status, string(first.body))
			if tc.seed {
				require.NoError(t, seedErr)
				require.Equal(t, identity.SeedCounts{Accounts: 2, Characters: 2}, counts)
				s.requireGuildCount(t, 0, `SELECT count(*) FROM identity.accounts WHERE account_name = 'DEMO01'`)
				s.requireGuildCount(t, 0, `SELECT count(*) FROM identity.characters WHERE player_code = 'DEMO0002'`)
			} else {
				require.Equal(t, http.StatusConflict, second.status)
				require.Equal(t, wantCode, problem(t, second).Code)
				require.Empty(t, second.header.Get("X-Oneshort-Session"))
			}
			if tc.guest {
				me, _ := s.send(t, http.MethodGet, "/me", randomIP(), secondToken, "")
				require.Equal(t, http.StatusOK, me.status)
				require.Contains(t, string(me.body), `"kind":"GUEST"`)
			}
			if tc.sameAccount {
				s.requireGuildCount(t, 1, `SELECT count(*) FROM identity.accounts WHERE account_name='PENDING9'`)
				status, _ := s.send(t, http.MethodGet, "/auth/quick-login/status?account_name=pending9", randomIP(), "", "")
				require.Contains(t, string(status.body), `"status":"REQUIRES_PIN"`)
			} else {
				s.requireGuildCount(t, 1, `SELECT count(*) FROM identity.characters c JOIN identity.accounts a ON a.id=c.account_id
					WHERE a.account_name='EARLY' AND c.player_code='DEMO0003'`)
			}
			checkPlayerCodeLogs(t, s, probe)
		})
	}
}

// holdInserts 讓新增符合 when 的資料列時停在寫入之後，直到 gate 結束才能繼續提交。回傳 gate 的連線編號。
func (s identityServer) holdInserts(t *testing.T, gate pgx.Tx, table, when string) int {
	t.Helper()
	_, err := s.pool.Exec(t.Context(), fmt.Sprintf(`
		CREATE FUNCTION identity.hold_insert() RETURNS trigger LANGUAGE plpgsql AS $$
			BEGIN PERFORM pg_advisory_xact_lock_shared(46, 46); RETURN NULL; END $$;
		CREATE TRIGGER hold_insert AFTER INSERT ON %s FOR EACH ROW WHEN (%s) EXECUTE FUNCTION identity.hold_insert()`, table, when))
	require.NoError(t, err)
	var pid int
	require.NoError(t, gate.QueryRow(t.Context(), `SELECT pg_backend_pid() FROM (SELECT pg_advisory_xact_lock(46, 46)) AS held`).Scan(&pid))
	return pid
}
