// 用途：驗證連線池的時間設定：一般連線限制語句時間；migrate 專用連線不限制語句時間，但限制等鎖時間。

package db

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPoolConfig_StatementTimeout(t *testing.T) {
	const url = "postgres://user:pass@localhost:5432/app"
	normal, err := poolConfig(url, 4, "oneshort-api", StatementTimeout, 0)
	require.NoError(t, err)
	require.Equal(t, "5000", normal.ConnConfig.RuntimeParams["statement_timeout"])
	require.Equal(t, "oneshort-api", normal.ConnConfig.RuntimeParams["application_name"])
	require.Equal(t, "UTC", normal.ConnConfig.RuntimeParams["TimeZone"])

	_, hasLockTimeout := normal.ConnConfig.RuntimeParams["lock_timeout"]
	require.False(t, hasLockTimeout, "一般連線沿用資料庫預設的等鎖設定")

	migrate, err := poolConfig(url, 2, "oneshort-migrate", 0, MigrationLockTimeout)
	require.NoError(t, err)
	require.Equal(t, "0", migrate.ConnConfig.RuntimeParams["statement_timeout"], "0 表示 PostgreSQL 不限制語句時間")
	require.Equal(t, "60000", migrate.ConnConfig.RuntimeParams["lock_timeout"], "migration 等鎖超過上限就失敗，不會無限期卡住同一張表的線上查詢")
	require.Equal(t, normal.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"], migrate.ConnConfig.RuntimeParams["idle_in_transaction_session_timeout"])
}
