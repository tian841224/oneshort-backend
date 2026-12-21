//go:build integration

// 用途：既有回報預設公開，隱藏資料與操作紀錄不因降版遺失。

package migrations_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestBugReportVisibilityMigration(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	const previous = 20261220130000
	require.NoError(t, m.DownTo(ctx, previous))
	report, actor := newID(), newID()
	_, err = pool.Exec(ctx, `INSERT INTO moderation.bug_reports (id,title,description,created_at,updated_at)
		VALUES ($1,'回報','更新前建立',$2,$2)`, report, now)
	require.NoError(t, err)
	require.NoError(t, m.Up(ctx))
	var visibility string
	require.NoError(t, pool.QueryRow(ctx, "SELECT visibility FROM moderation.bug_reports WHERE id=$1", report).Scan(&visibility))
	require.Equal(t, "PUBLIC", visibility)
	_, err = pool.Exec(ctx, "UPDATE moderation.bug_reports SET visibility='HIDDEN' WHERE id=$1", report)
	require.True(t, db.IsCheckViolation(err, "bug_reports_visibility_ck"), "%v", err)
	_, err = pool.Exec(ctx, "INSERT INTO identity.accounts (id,kind,is_admin,created_at) VALUES ($1,'MEMBER',true,$2)", actor, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, "UPDATE moderation.bug_reports SET visibility='HIDDEN', hidden_by=$2, hidden_at=$3 WHERE id=$1", report, actor, now)
	require.NoError(t, err)
	require.ErrorContains(t, m.DownTo(ctx, previous), "尚有隱藏回報")
	_, err = pool.Exec(ctx, "UPDATE moderation.bug_reports SET visibility='PUBLIC', hidden_by=NULL, hidden_at=NULL WHERE id=$1", report)
	require.NoError(t, err)
	const insert = `INSERT INTO moderation.bug_report_visibility_log (report_id,actor_id,visibility,reason,changed_at)
		VALUES ($1,$2,'HIDDEN',$3,$4)`
	_, err = pool.Exec(ctx, insert, report, actor, "　", now)
	require.True(t, db.IsCheckViolation(err, "bug_report_visibility_log_reason_ck"), "%v", err)
	_, err = pool.Exec(ctx, insert, report, actor, "包含聯絡方式", now)
	require.NoError(t, err)
	require.ErrorContains(t, m.DownTo(ctx, previous), "操作紀錄")
	var reason string
	require.NoError(t, pool.QueryRow(ctx, "SELECT reason FROM moderation.bug_report_visibility_log WHERE report_id=$1", report).Scan(&reason))
	require.Equal(t, "包含聯絡方式", reason)
}
