//go:build integration

// 用途：驗證停用機器人後仍會分批清理超過保留期的更新編號。

package app_test

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestTelegram_DisabledAndRetention(t *testing.T) {
	c := newContainer(t)
	registered := 0
	for _, rt := range c.APIRoutes() {
		if rt.Path == "/webhooks/telegram" {
			registered++
			require.Equal(t, http.MethodPost, rt.Method)
		}
	}
	require.Equal(t, 1, registered)
	var retention scheduler.Job
	for _, j := range c.Jobs() {
		if j.Name == "moderation.telegram-update-retention" {
			retention = j
		}
	}
	require.Equal(t, "30 4 * * *", retention.Cron)
	require.Equal(t, gamecalendar.Location, retention.Location)
	at := c.Clock.Now()
	require.True(t, retention.CatchUp(at, at.Add(-24*time.Hour)))
	require.False(t, retention.CatchUp(at, at.Add(-24*time.Hour-time.Second)))

	ctx := t.Context()
	cutoff := at.Add(-7 * 24 * time.Hour)
	_, err := c.Pool.Exec(ctx, `INSERT INTO moderation.telegram_updates (update_id, received_at)
		SELECT i, $1::timestamptz - interval '1 microsecond' FROM generate_series(1, 1011) AS i`, cutoff)
	require.NoError(t, err)
	_, err = c.Pool.Exec(ctx, `INSERT INTO moderation.telegram_updates (update_id, received_at)
		VALUES (1012, $1), (1013, $2)`, cutoff, at)
	require.NoError(t, err)
	// 依交易編號記錄實際刪除的列數，避免多批 SQL 都留在同一筆長交易。
	_, err = c.Pool.Exec(ctx, `CREATE TABLE moderation.cleanup_log (batch xid8 NOT NULL);
		CREATE FUNCTION moderation.audit_batch() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			INSERT INTO moderation.cleanup_log VALUES (pg_current_xact_id());
			RETURN OLD;
		END $$;
		CREATE TRIGGER audit_batch AFTER DELETE ON moderation.telegram_updates
		FOR EACH ROW EXECUTE FUNCTION moderation.audit_batch()`)
	require.NoError(t, err)
	lock, err := c.Pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(lock) }()
	var locked int64
	require.NoError(t, lock.QueryRow(ctx, "SELECT update_id FROM moderation.telegram_updates WHERE update_id=1 FOR UPDATE").Scan(&locked))
	require.EqualValues(t, 1, locked)
	limited, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	require.NoError(t, retention.Run(limited, at))
	var remaining, batches []int64
	require.NoError(t, c.Pool.QueryRow(ctx, "SELECT array_agg(update_id ORDER BY update_id) FROM moderation.telegram_updates").Scan(&remaining))
	require.Equal(t, []int64{1, 1012, 1013}, remaining)
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT array_agg(n ORDER BY n DESC)
		FROM (SELECT count(*) AS n FROM moderation.cleanup_log GROUP BY batch) AS counts`).Scan(&batches))
	require.Equal(t, []int64{500, 500, 10}, batches)
	require.NoError(t, testkit.Rollback(lock))
	for range 2 {
		require.NoError(t, retention.Run(ctx, at))
		var ids []int64
		require.NoError(t, c.Pool.QueryRow(ctx, "SELECT array_agg(update_id ORDER BY update_id) FROM moderation.telegram_updates").Scan(&ids))
		require.Equal(t, []int64{1012, 1013}, ids)
	}
}
