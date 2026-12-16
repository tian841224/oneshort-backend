// Package testkit 放測試共用的工具。只有 *_test.go 可以 import 它（由 scripts/archcheck 檢查）。
// 整合測試使用外部測試套件（package xxx_test）與 build tag "integration"。
//
// 用途：本檔案為每個整合測試建立一個全新、已套用所有 migration 的資料庫，測試結束後自動刪除。
// 先建立一個 template 資料庫，之後每個測試從它複製，只要幾毫秒。
package testkit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/db/migrations"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// EnvPostgresURL 是環境變數名稱，指向一台可以建立資料庫的 PostgreSQL
// （CI：service container；本機：`make db-start` 的 Docker Compose 或自行啟動的 PostgreSQL）。
const EnvPostgresURL = "ONESHORT_TEST_POSTGRES_URL"

// DefaultPostgresURL 是沒設 EnvPostgresURL 時的預設值：`make db-start` 或
// deploy/compose.local.yaml 啟動的資料庫。
const DefaultPostgresURL = "postgres://oneshort:oneshort@localhost:54329/postgres?sslmode=disable"

// NewDB 回傳一個全新資料庫的連線池，該資料庫已套用所有 migration。
// 資料庫從 template 複製（只要幾毫秒），測試結束時自動刪除。
func NewDB(t testing.TB) *db.Pool {
	t.Helper()
	admin := adminURL(t)
	ctx := context.Background()

	tmpl := ensureTemplate(t, admin)
	name := "t_" + strings.ReplaceAll(uuid.Must(uuid.NewV7()).String(), "-", "")

	conn, err := pgx.Connect(ctx, admin)
	require.NoError(t, err)
	_, err = conn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s TEMPLATE %s`, name, tmpl))
	require.NoError(t, err, "create test database")
	require.NoError(t, conn.Close(ctx))

	pool, err := db.Open(ctx, withDatabase(t, admin, name), 10, "oneshort-test")
	require.NoError(t, err)

	t.Cleanup(func() {
		pool.Close()
		c, err := pgx.Connect(context.Background(), admin)
		if err != nil {
			t.Logf("testkit：刪除資料庫 %s 失敗：%v", name, err)
			return
		}
		defer func() { _ = c.Close(context.Background()) }()
		if _, err := c.Exec(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name)); err != nil {
			t.Logf("testkit：刪除資料庫 %s 失敗：%v", name, err)
		}
	})
	return pool
}

// Rollback 在清理手動開啟的測試交易時，給予獨立的五秒期限，避免沿用已取消的測試 context。
func Rollback(tx pgx.Tx) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return tx.Rollback(ctx)
}

// adminURL 回傳資料庫伺服器網址。連不上時直接讓測試失敗（不會略過），
// 避免整合測試在沒有資料庫的情況下默默通過。
func adminURL(t testing.TB) string {
	t.Helper()
	u := os.Getenv(EnvPostgresURL)
	if u == "" {
		u = DefaultPostgresURL
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := pgx.Connect(ctx, u)
	if err != nil {
		t.Fatalf("testkit：連不上 PostgreSQL（%s 或本機預設值）；請執行 `make db-start`：%v", EnvPostgresURL, err)
	}
	_ = conn.Close(ctx)
	return u
}

// withDatabase 把連線網址的資料庫名稱換成 name。
func withDatabase(t testing.TB, base, name string) string {
	t.Helper()
	u, err := url.Parse(base)
	require.NoError(t, err)
	u.Path = "/" + name
	return u.String()
}

// migrationsHash 用來識別資料庫結構版本；migration 有變動就會建立新的 template。
func migrationsHash(t testing.TB) string {
	t.Helper()
	entries, err := fs.ReadDir(migrations.FS, ".")
	require.NoError(t, err)
	names := make([]string, 0, len(entries))
	for _, e := range entries {
		names = append(names, e.Name())
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		b, err := fs.ReadFile(migrations.FS, n)
		require.NoError(t, err)
		h.Write([]byte(n))
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil))[:16]
}

// ensureTemplate 每個結構版本只建立一次已套用 migration 的 template 資料庫。
// 用 advisory lock 讓同時執行的多個測試套件排隊，不會重複建立。
func ensureTemplate(t testing.TB, admin string) string {
	t.Helper()
	ctx := context.Background()
	name := "tmpl_" + migrationsHash(t)

	conn, err := pgx.Connect(ctx, admin)
	require.NoError(t, err)
	defer func() { _ = conn.Close(ctx) }()

	_, err = conn.Exec(ctx, `SELECT pg_advisory_lock(hashtext('oneshort-testkit-template'))`)
	require.NoError(t, err)
	defer func() {
		_, _ = conn.Exec(ctx, `SELECT pg_advisory_unlock(hashtext('oneshort-testkit-template'))`)
	}()

	var exists bool
	require.NoError(t, conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists))
	if exists {
		return name
	}

	_, err = conn.Exec(ctx, fmt.Sprintf(`CREATE DATABASE %s`, name))
	require.NoError(t, err)

	pool, err := db.Open(ctx, withDatabase(t, admin, name), 2, "oneshort-testkit")
	require.NoError(t, err)
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	migErr := m.Up(ctx)
	_ = m.Close()
	pool.Close()
	if migErr != nil {
		_, _ = conn.Exec(ctx, fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name))
		require.NoError(t, migErr, "migrate template")
	}
	return name
}
