//go:build integration

// 用途：驗證回報欄位約束、帳號清除後的資料留存與升降版範圍。

package migrations_test

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const insertBugReport = `INSERT INTO moderation.bug_reports
	(id, reporter_account_id, title, description, contact, created_at, updated_at)
	VALUES ($1, $2, $3, $4, $5, $6, $6)`

func TestBugReportSchema_DefaultsAndAccountDeletion(t *testing.T) {
	pool := identityDB(t)
	require.NoError(t, inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		id := newID()
		title, body, contact := strings.Repeat("標", 128), strings.Repeat("文", 2000), strings.Repeat("餘", 128)
		mustExec(t, tx, insertBugReport, id, f.guest, title, body, contact, now)
		var status string
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT status FROM moderation.bug_reports
			WHERE id=$1 AND reporter_account_id=$2 AND developer_reply IS NULL AND created_at=updated_at`, id, f.guest).Scan(&status))
		require.Equal(t, "OPEN", status)
		reply := strings.Repeat("答", 2000)
		mustExec(t, tx, `UPDATE moderation.bug_reports SET status='IN_PROGRESS', developer_reply=$1 WHERE id=$2`, reply, id)
		mustExec(t, tx, `DELETE FROM identity.accounts WHERE id=$1`, f.guest)
		var gotTitle, gotBody, gotContact, gotReply string
		require.NoError(t, tx.QueryRow(t.Context(), `SELECT title, description, contact, developer_reply
			FROM moderation.bug_reports WHERE id=$1 AND reporter_account_id IS NULL AND status='IN_PROGRESS'`, id).
			Scan(&gotTitle, &gotBody, &gotContact, &gotReply))
		require.Equal(t, []string{title, body, contact, reply}, []string{gotTitle, gotBody, gotContact, gotReply})
		return nil
	}))
}

func TestBugReportSchema_Constraints(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
		return exec(tx, insertBugReport, newID(), newID(), "標題", "內容", nil, now)
	})
	require.True(t, db.IsForeignKeyViolation(err, "bug_reports_reporter_account_id_fk"), "%v", err)
	update := func(stmt string, value any) error {
		return inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			id := newID()
			mustExec(t, tx, insertBugReport, id, nil, "標題", "內容", nil, now)
			return exec(tx, stmt, value, id)
		})
	}
	for _, tc := range []struct {
		field, stmt string
		limit       int
	}{
		{"title", "UPDATE moderation.bug_reports SET title=$1 WHERE id=$2", 128},
		{"description", "UPDATE moderation.bug_reports SET description=$1 WHERE id=$2", 2000},
		{"contact", "UPDATE moderation.bug_reports SET contact=$1 WHERE id=$2", 128},
		{"developer_reply", "UPDATE moderation.bug_reports SET developer_reply=$1 WHERE id=$2", 2000},
	} {
		t.Run(tc.field, func(t *testing.T) {
			for _, bad := range []string{"", " \t\n\u0085\u00a0\u3000", strings.Repeat("字", tc.limit+1)} {
				err := update(tc.stmt, bad)
				require.True(t, db.IsCheckViolation(err, "bug_reports_"+tc.field+"_ck"), "%v", err)
			}
		})
	}
	for _, status := range []string{"open", "DONE", ""} {
		err := update("UPDATE moderation.bug_reports SET status=$1 WHERE id=$2", status)
		require.True(t, db.IsCheckViolation(err, "bug_reports_status_ck"), "%v", err)
	}
	err = update("UPDATE moderation.bug_reports SET updated_at=$1 WHERE id=$2", now.Add(-time.Second))
	require.True(t, db.IsCheckViolation(err, "bug_reports_updated_at_ck"), "%v", err)
}

func TestBugReportMigration_DownAndUp(t *testing.T) {
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	ctx := t.Context()
	id := newID()
	_, err = pool.Exec(ctx, insertSystemAnnouncement, id, "舊公告", nil, now)
	require.NoError(t, err)
	for range 2 {
		_, err = pool.Exec(ctx, insertBugReport, newID(), nil, "標題", "內容", nil, now)
		require.NoError(t, err)
		require.NoError(t, m.DownTo(ctx, 20261215090812))
		var removed bool
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('moderation.bug_reports') IS NULL
			AND EXISTS (SELECT 1 FROM moderation.announcements WHERE id=$1 AND content='舊公告')`, id).Scan(&removed))
		require.True(t, removed)
		require.NoError(t, m.Up(ctx))
		var count int
		require.NoError(t, pool.QueryRow(ctx, `SELECT count(*) FROM moderation.bug_reports`).Scan(&count))
		require.Zero(t, count)
	}
}
