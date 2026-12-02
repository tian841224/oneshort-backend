// Package testkit holds shared helpers for tests. Only *_test.go files may import it
// (enforced by scripts/archcheck). Integration tests use external test packages
// (package xxx_test) and the build tag "integration".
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

// EnvPostgresURL points at a PostgreSQL server reachable with a role that may create
// databases (CI: the service container; local: scripts/local-postgres.sh or compose).
const EnvPostgresURL = "ONESHORT_TEST_POSTGRES_URL"

// DefaultPostgresURL is used when EnvPostgresURL is unset: the server started by
// `make db-start` or deploy/compose.local.yaml (docs/framework/08 §3).
const DefaultPostgresURL = "postgres://oneshort:oneshort@localhost:54329/postgres?sslmode=disable"

// NewDB returns a pool on a brand-new database that already has every migration applied.
// The database is cloned from a template (milliseconds) and dropped when the test ends.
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
			t.Logf("testkit: drop %s: %v", name, err)
			return
		}
		defer func() { _ = c.Close(context.Background()) }()
		if _, err := c.Exec(context.Background(), fmt.Sprintf(`DROP DATABASE IF EXISTS %s WITH (FORCE)`, name)); err != nil {
			t.Logf("testkit: drop %s: %v", name, err)
		}
	})
	return pool
}

// adminURL returns the server URL. An unreachable server fails the test (never skips it),
// so integration tests can not silently pass without a database.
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
		t.Fatalf("testkit: cannot reach PostgreSQL (%s or the local default); run `make db-start`, see docs/framework/08 §3: %v", EnvPostgresURL, err)
	}
	_ = conn.Close(ctx)
	return u
}

func withDatabase(t testing.TB, base, name string) string {
	t.Helper()
	u, err := url.Parse(base)
	require.NoError(t, err)
	u.Path = "/" + name
	return u.String()
}

// migrationsHash identifies the schema; a changed migration set gets a fresh template.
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

// ensureTemplate creates the migrated template database once per schema version.
// A session-level advisory lock serializes parallel test packages.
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
