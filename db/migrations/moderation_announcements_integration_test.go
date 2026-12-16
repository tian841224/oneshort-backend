//go:build integration

// 用途：以 PostgreSQL 驗證系統公告和跑馬燈的文字邊界、作者歸屬、唯一性及升降版。

package migrations_test

import (
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const (
	insertSystemAnnouncement = `INSERT INTO moderation.announcements (id, content, created_by, created_at) VALUES ($1, $2, $3, $4)`
	insertSystemNotice       = `INSERT INTO moderation.notices (id, content, created_by, created_at) VALUES ($1, $2, $3, $4)`
)

func TestModerationSchema_ContentAndAuthor(t *testing.T) {
	pool := identityDB(t)
	for _, tc := range []struct {
		table, insert string
		limit         int
	}{
		{"announcements", insertSystemAnnouncement, 4000},
		{"notices", insertSystemNotice, 240},
	} {
		t.Run(tc.table, func(t *testing.T) {
			for _, content := range []string{"", " \t\n\u0085\u00a0\u3000", strings.Repeat("字", tc.limit+1)} {
				err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
					return exec(tx, tc.insert, newID(), content, f.member, now)
				})
				require.True(t, db.IsCheckViolation(err, tc.table+"_content_ck"), "%v", err)
			}
			err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
				return exec(tx, tc.insert, newID(), "訊息", newID(), now)
			})
			require.True(t, db.IsForeignKeyViolation(err, tc.table+"_created_by_fk"), "%v", err)
			err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				return exec(tx, tc.insert, newID(), "文\x00字", f.member, now)
			})
			require.Equal(t, "22021", db.SQLState(err), "%v", err)
			err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				id := newID()
				mustExec(t, tx, tc.insert, id, "第一筆", f.member, now)
				if tc.table == "notices" {
					mustExec(t, tx, "UPDATE moderation.notices SET active=false WHERE id=$1", id)
				}
				return exec(tx, tc.insert, id, "重複編號", f.member, now)
			})
			require.True(t, db.IsUniqueViolation(err, tc.table+"_pk"), "%v", err)
		})
	}

	require.NoError(t, inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		announcement, notice := newID(), newID()
		body := "  " + strings.Repeat("字", 3997) + "\n"
		text := "\t" + strings.Repeat("字", 238) + " "
		mustExec(t, tx, insertSystemAnnouncement, announcement, body, f.member, now)
		mustExec(t, tx, insertSystemNotice, notice, text, f.member, now)
		var valid bool
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT a.active AND NOT a.pinned AND n.active
			AND a.created_by = $3 AND n.created_by = $3
			FROM moderation.announcements a, moderation.notices n WHERE a.id=$1 AND n.id=$2`,
			announcement, notice, f.member).Scan(&valid))
		require.True(t, valid)
		mustExec(t, tx, "DELETE FROM identity.accounts WHERE id=$1", f.member)
		var storedBody, storedText string
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT a.content, n.content
			FROM moderation.announcements a, moderation.notices n WHERE a.id=$1 AND n.id=$2
			AND a.created_by IS NULL AND n.created_by IS NULL`,
			announcement, notice).Scan(&storedBody, &storedText))
		require.Equal(t, body, storedBody)
		require.Equal(t, text, storedText)
		return nil
	}))
}

func TestModerationSchema_OneActiveNoticeAndOneDemoMarker(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		for range 2 {
			mustExec(t, tx, insertSystemAnnouncement, newID(), "一般公告", f.member, now)
			mustExec(t, tx, insertSystemNotice, newID(), "舊訊息", f.member, now)
			mustExec(t, tx, "UPDATE moderation.notices SET active=false WHERE active")
		}
		mustExec(t, tx, insertSystemNotice, newID(), "目前訊息", f.member, now)
		return exec(tx, insertSystemNotice, newID(), "另一則訊息", f.member, now)
	})
	require.True(t, db.IsUniqueViolation(err, "notices_active_uq"), "%v", err)

	const mark = `INSERT INTO moderation.demo_announcement_seed (singleton) VALUES ($1)`
	err = inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
		return exec(tx, mark, false)
	})
	require.True(t, db.IsCheckViolation(err, "demo_announcement_seed_singleton_ck"), "%v", err)
	err = inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
		mustExec(t, tx, mark, true)
		return exec(tx, mark, true)
	})
	require.True(t, db.IsUniqueViolation(err, "demo_announcement_seed_pk"), "%v", err)
}

func TestModerationAnnouncementsMigration_DownAndUp(t *testing.T) {
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	ctx := t.Context()
	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261215072858))
		var removed bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regnamespace('moderation') IS NULL
			AND to_regclass('guild.guild_match_runs') IS NOT NULL`).Scan(&removed))
		require.True(t, removed)
		require.NoError(t, m.Up(ctx))
		var restored bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('moderation.announcements') IS NOT NULL
			AND to_regclass('moderation.notices') IS NOT NULL
			AND to_regclass('moderation.notices_active_uq') IS NOT NULL
			AND to_regclass('moderation.demo_announcement_seed') IS NOT NULL`).Scan(&restored))
		require.True(t, restored)
	}
}
