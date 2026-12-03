// 用途：archcheck 的單元測試，用刻意違規的例子證明每條規則真的會擋下問題。

package main

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

// internal 回傳 internal/<p> 的完整 import 路徑。
func internal(p string) string { return modulePath + "/internal/" + p }

// 每個案例都是刻意的違規（或允許的 import），用來證明規則確實有效。
func TestImportViolation(t *testing.T) {
	cases := []struct {
		from, imp string
		bad       bool
	}{
		{internal("party/domain"), "net/http", false},
		{internal("party/domain"), "github.com/jackc/pgx/v5", true},
		{internal("party/domain"), internal("platform/db"), true},
		{internal("party/domain"), internal("platform/apperr"), false},
		{internal("party/domain"), internal("guild"), true},
		{internal("party/httpapi"), internal("party/domain"), true},
		{internal("party/httpapi"), internal("party/store"), true},
		{internal("party/httpapi"), internal("platform/db"), true},
		{internal("party/httpapi"), internal("party/app"), false},
		{internal("party/app"), internal("guild"), false},
		{internal("party/app"), internal("guild/app"), true},
		{internal("party/app"), internal("platform/httpx"), true},
		{internal("party/app"), "net/http", true},
		{internal("party/app"), "github.com/gin-gonic/gin", true},
		{internal("party/app"), internal("events"), false},
		{internal("party/httpapi"), "github.com/gin-gonic/gin", false},
		{internal("party/httpapi"), "github.com/gin-gonic/gin/binding", false},
		{internal("party/domain"), "github.com/gin-gonic/gin", true},
		{internal("party/store"), internal("events"), true},
		{internal("platform/httpx"), "github.com/gin-gonic/gin", false},
		{internal("platform/db"), "github.com/gin-gonic/gin", true},
		{internal("platform/httpx"), internal("events"), true},
		{internal("events"), internal("kernel/opt"), false},
		{internal("events"), internal("platform/db"), true},
		{internal("app"), "github.com/gin-gonic/gin", false},
		{internal("party/store"), internal("party/app"), true},
		{internal("party/store"), internal("party/app/ports"), false},
		{internal("party/app"), internal("party/app/ports"), false},
		{internal("party/app"), internal("party/store"), true},
		{internal("party/app/ports"), internal("party/domain"), false},
		{internal("party/app/ports"), internal("platform/db"), false},
		{internal("party/app/ports"), internal("party/app"), true},
		{internal("party/app/ports"), internal("party/store"), true},
		{internal("party/app/ports"), internal("guild"), true},
		{internal("party/app/ports"), internal("platform/httpx"), true},
		{internal("platform/scheduler"), internal("platform/scheduler/sqlcgen"), false},
		{internal("party"), internal("party/domain"), true},
		{internal("party"), internal("guild"), true},
		{internal("party"), internal("platform/db"), false},
		{internal("party/jobs"), internal("party/store"), true},
		{internal("party/module"), internal("guild"), false},
		{internal("party/module"), internal("guild/app"), true},
		{internal("platform/httpx"), internal("party"), true},
		{internal("platform/httpx"), internal("kernel/opt"), false},
		{internal("kernel/opt"), "github.com/jackc/pgx/v5", true},
		{internal("party/app"), internal("testkit"), true},
		{internal("app"), internal("party/module"), false},
	}
	for _, tc := range cases {
		got := importViolation(tc.from, tc.imp)
		require.Equalf(t, tc.bad, got != "", "%s -> %s: %q", tc.from, tc.imp, got)
	}
}

func TestSQLSchemaViolations(t *testing.T) {
	sql := stripSQLComments(`
SELECT * FROM party.parties p
JOIN identity.character_profiles_v c ON c.id = p.leader_id
JOIN identity.characters x ON true -- identity.sessions in a comment is fine
`)
	v := sqlSchemaViolations("party", "x.sql", sql)
	require.Len(t, v, 1)
	require.Contains(t, v[0], "identity.characters")
}

func TestErrorCodeViolations(t *testing.T) {
	inGo := map[string]string{"PARTY_FULL": "a.go", "partyLower": "b.go", "PARTY_MISSING": "c.go"}
	enum := map[string]bool{"PARTY_FULL": true, "partyLower": true, "PARTY_STALE": true}

	v := strings.Join(errorCodeViolations(inGo, enum), "\n")

	require.Contains(t, v, "partyLower must be <SCOPE>_<REASON>")
	require.Contains(t, v, "PARTY_MISSING is missing from api/openapi.yaml")
	require.Contains(t, v, "ErrorCode PARTY_STALE is not used")
	require.NotContains(t, v, "PARTY_FULL")
}

func TestMigrationViolations(t *testing.T) {
	good := "-- +goose Up\nCREATE TABLE party.parties (\n  id uuid NOT NULL,\n  CONSTRAINT parties_pk PRIMARY KEY (id)\n);\nCREATE INDEX parties_status_idx ON party.parties (status);\n-- +goose Down\nDROP TABLE party.parties;\n"
	require.Empty(t, migrationViolations("20261201000000_parties.sql", good))

	bad := "-- +goose Up\nCREATE TABLE t (\n  id uuid PRIMARY KEY,\n  CONSTRAINT t_key UNIQUE (id)\n);\nCREATE INDEX t_status ON t (id);\n"
	v := strings.Join(migrationViolations("0001_t.sql", bad), "\n")
	require.Contains(t, v, "name must be")
	require.Contains(t, v, "+goose Down")
	require.Contains(t, v, "constraint t_key")
	require.Contains(t, v, "index t_status")
	require.Contains(t, v, "name every constraint")
}
