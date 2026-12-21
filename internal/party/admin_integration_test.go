//go:build integration

// 用途：驗證管理端隊伍統計沿用呼叫端交易，涵蓋各範圍、時機與隱藏狀態。

package party_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestCountActiveParties_ExcludesOnlyClosed(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	m := newPartyTestModule(t, pool, db.NewRunner(pool, db.Hooks{}), clk)
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	check := func(want int64) {
		t.Helper()
		got, err := m.CountActiveParties(ctx, tx)
		require.NoError(t, err)
		require.Equal(t, want, got)
	}
	check(0)
	guild, quick, scheduled := uuid.New(), uuid.New(), uuid.New()
	now := clk.Now()
	start := now.Add(time.Hour)
	_, err = tx.Exec(ctx, "INSERT INTO guild.guilds(id,name,join_mode,min_level,is_active,created_at,updated_at) VALUES ($1,'測試公會','OPEN',0,true,$2,$2)", guild, now)
	require.NoError(t, err)
	q := sqlcgen.New(tx)
	target := "練習首領"
	insertQuick := func(id uuid.UUID, status string) {
		t.Helper()
		require.NoError(t, q.InsertParty(ctx, sqlcgen.InsertPartyParams{
			ID: id, Kind: "QUICK", Scope: "PUBLIC", Timing: "IMMEDIATE", Type: "BOSS", TargetCustomName: &target,
			Title: "即時隊", Status: status, LastActivityAt: now, ActiveUntil: start, Revision: 1, CreatedAt: now,
		}))
	}
	insertQuick(quick, "RECRUITING")
	check(1)
	require.NoError(t, q.InsertParty(ctx, sqlcgen.InsertPartyParams{
		ID: scheduled, Kind: "STANDARD", Scope: "GUILD", GuildID: &guild, Timing: "SCHEDULED", ScheduledAt: &start,
		Type: "BOSS", TargetCustomName: &target, Title: "公會預約隊", Status: "ACTIVE",
		LastActivityAt: now, ActiveUntil: start.Add(2 * time.Hour), Revision: 1, CreatedAt: now,
	}))
	check(2)
	reason := "MANUAL"
	_, err = q.UpdatePartyAfterActivity(ctx, sqlcgen.UpdatePartyAfterActivityParams{
		ID: scheduled, Status: "HIDDEN", HiddenReason: &reason, LastActivityAt: now, Now: now,
	})
	require.NoError(t, err)
	_, err = q.WarnIdleParty(ctx, sqlcgen.WarnIdlePartyParams{ID: quick, Stage: "WARNED", LastActivityAt: now, Now: start})
	require.NoError(t, err)
	check(2)
	_, err = q.CloseParties(ctx, sqlcgen.ClosePartiesParams{PartyIds: []uuid.UUID{quick}, Reason: "ADMIN", Now: start})
	require.NoError(t, err)
	check(1)

	// 保留手動隱藏的公會隊與已關閉的即時隊，加入兩支招募、一支滿員與一支閒置隱藏隊。
	insertQuick(uuid.New(), "RECRUITING")
	insertQuick(uuid.New(), "RECRUITING")
	insertQuick(uuid.New(), "ACTIVE")
	idle := uuid.New()
	insertQuick(idle, "RECRUITING")
	_, err = q.WarnIdleParty(ctx, sqlcgen.WarnIdlePartyParams{ID: idle, Stage: "WARNED", LastActivityAt: now, Now: start})
	require.NoError(t, err)
	check(5)
}
