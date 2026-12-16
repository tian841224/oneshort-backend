//go:build integration

// 用途：確認配對草案時，BOSS 的名稱、種類及啟用狀態必須來自同一份目錄資料。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestGuildMatchRuns_CatalogReenabledDuringConfirmation(t *testing.T) {
	f := newMatchingFixture(t)
	d := f.draft(t)
	ctx := t.Context()
	_, err := f.pool.Exec(ctx, `UPDATE catalog.raid_targets SET name='舊首領',is_enabled=false WHERE id=$1`, f.boss)
	require.NoError(t, err)

	// 在這個測試專用的資料庫暫停目錄讀取。查詢取得停用時的快照後，另一筆交易才提交改名及重新啟用。
	_, err = f.pool.Exec(ctx, `CREATE OR REPLACE VIEW catalog.raid_targets_v AS
		SELECT id, kind, name, is_enabled, sort_order FROM catalog.raid_targets
		CROSS JOIN pg_advisory_xact_lock(56291)`)
	require.NoError(t, err)
	tx, err := f.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM pg_advisory_xact_lock(56291)`).Scan(&blocker))
	_, err = tx.Exec(ctx, `UPDATE catalog.raid_targets SET name='新首領',is_enabled=true WHERE id=$1`, f.boss)
	require.NoError(t, err)
	done := make(chan result, 1)
	go func() {
		r, _ := f.send(t, http.MethodPost, f.guild+"/match-runs"+d.generation(), randomIP(), f.leader.token, `{"revision":1}`)
		done <- r
	}()
	f.waitForPartyQueryLock(t, blocker, "catalog.raid_targets_v")
	require.NoError(t, tx.Commit(ctx))
	select {
	case r := <-done:
		require.Equal(t, http.StatusConflict, r.status, string(r.body))
		require.Equal(t, "GUILD_MATCH_INELIGIBLE", problem(t, r).Code)
	case <-time.After(5 * time.Second):
		t.Fatal("等待配對確認完成逾時")
	}
	require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'guild.match.%'")

	got := f.match(t, http.MethodPost, d.generation(), `{"revision":1}`)
	require.Equal(t, "GENERATED", got.Status)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM party.parties WHERE generated_by_match_run_id=$1 AND title='新首領'`, d.ID)
}

func TestGuildMatchRuns_CatalogEligibilityAndTitle(t *testing.T) {
	f := newMatchingFixture(t)
	d := f.draft(t)
	for _, change := range []struct {
		kind    string
		enabled bool
	}{{"BOSS", false}, {"GROUP", true}} {
		_, err := f.pool.Exec(t.Context(), `UPDATE catalog.raid_targets SET kind=$2,is_enabled=$3,name='維護中' WHERE id=$1`,
			f.boss, change.kind, change.enabled)
		require.NoError(t, err)
		var saved bossConfigListResp
		r := f.membershipRequest(t, f.member, http.MethodGet, f.guild+"/boss-configs", "", http.StatusOK)
		r.decode(t, &saved)
		require.Len(t, saved.Items, 1)
		require.True(t, saved.Items[0].Enabled)
		require.Equal(t, "維護中", saved.Items[0].RaidTargetName)
		require.NotContains(t, string(r.body), "catalog_enabled")
		require.Empty(t, f.match(t, http.MethodPost, "", `{"dry_run":true}`).Parties)
		r = f.membershipRequest(t, f.leader, http.MethodPost, f.guild+"/match-runs"+d.generation(), `{"revision":1}`, http.StatusConflict)
		require.Equal(t, "GUILD_MATCH_INELIGIBLE", problem(t, r).Code)
		require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
		f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
	}
	_, err := f.pool.Exec(t.Context(), `UPDATE catalog.raid_targets SET kind='BOSS',is_enabled=true,name='歸來的首領' WHERE id=$1`, f.boss)
	require.NoError(t, err)
	got := f.match(t, http.MethodPost, d.generation(), `{"revision":1}`)
	require.Equal(t, "GENERATED", got.Status)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM party.parties WHERE generated_by_match_run_id=$1 AND title='歸來的首領'`, d.ID)
}
