// 用途：archcheck 的單元測試，每條規則都有允許與刻意違規的例子，證明規則真的會擋下問題、也不會誤擋。

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/scripts/internal/errcodes"
)

// internal 回傳 internal/<p> 的完整 import 路徑。
func internal(p string) string { return modulePath + "/internal/" + p }

// 每個案例都是刻意的違規（或允許的 import），用來證明規則確實有效。
func TestImportViolation(t *testing.T) {
	cases := []struct {
		from, imp string
		bad       bool
	}{
		// 主套件：可以用本模組子套件、其他模組主套件、platform、kernel、events；Gin 另由 checkGinFiles 逐檔檢查
		{internal("party"), internal("party/sqlcgen"), false},
		{internal("party"), internal("party/domain"), false},
		{internal("party"), internal("guild"), false},
		{internal("party"), internal("guild/sqlcgen"), true},
		{internal("party"), internal("guild/domain"), true},
		{internal("party"), internal("platform/db"), false},
		{internal("party"), internal("platform/httpx"), false},
		{internal("party"), internal("events"), false},
		{internal("party"), internal("kernel/opt"), false},
		{internal("party"), internal("app"), true},
		{internal("party"), internal("testkit"), true},
		{internal("party"), "github.com/gin-gonic/gin", false},
		// domain 子套件維持純淨
		{internal("party/domain"), "net/http", false},
		{internal("party/domain"), "github.com/jackc/pgx/v5", true},
		{internal("party/domain"), internal("platform/db"), true},
		{internal("party/domain"), internal("platform/apperr"), false},
		{internal("party/domain"), internal("kernel/opt"), false},
		{internal("party/domain"), internal("events"), true},
		{internal("party/domain"), internal("guild"), true},
		{internal("party/domain"), internal("party"), true},
		{internal("party/domain"), internal("party/sqlcgen"), true},
		{internal("party/domain"), "github.com/gin-gonic/gin", true},
		// 其他子套件不能用 Gin，也不能碰其他模組的子套件
		{internal("party/sqlcgen"), "github.com/jackc/pgx/v5", false},
		{internal("party/sqlcgen"), "github.com/gin-gonic/gin", true},
		{internal("party/adapters"), internal("guild/sqlcgen"), true},
		// platform、kernel、events、組裝根
		{internal("platform/httpx"), "github.com/gin-gonic/gin", false},
		{internal("platform/httpx"), "github.com/gin-gonic/gin/binding", false},
		{internal("platform/db"), "github.com/gin-gonic/gin", true},
		{internal("platform/httpx"), internal("events"), true},
		{internal("platform/httpx"), internal("party"), true},
		{internal("platform/httpx"), internal("party/sqlcgen"), true},
		{internal("platform/httpx"), internal("kernel/opt"), false},
		{internal("platform/scheduler"), internal("platform/scheduler/sqlcgen"), false},
		{internal("events"), internal("kernel/opt"), false},
		{internal("events"), internal("platform/db"), true},
		{internal("kernel/opt"), "github.com/jackc/pgx/v5", true},
		{internal("app"), "github.com/gin-gonic/gin", false},
		{internal("app"), internal("party"), false},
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
	inGo := map[string]string{"PARTY_FULL": "a.go", "partyLower": "b.go"}

	v := strings.Join(errorCodeViolations(inGo), "\n")

	require.Contains(t, v, "錯誤碼 partyLower 必須符合 <SCOPE>_<REASON>")
	require.NotContains(t, v, "PARTY_FULL")
}

func TestErrorDeclViolation(t *testing.T) {
	cases := map[string]bool{
		"internal/party/errors.go":            false,
		"internal/party/domain/errors.go":     false,
		"internal/platform/apperr/codes.go":   false,
		"internal/platform/httpx/problem.go":  false,
		"internal/party/application.go":       true,
		"internal/party/domain/party.go":      true,
		"internal/party/adapters/errors.go":   true,
		"internal/party/domain/sub/errors.go": true,
		"internal/kernel/level/errors.go":     true,
		"internal/events/errors.go":           true,
	}
	for rel, bad := range cases {
		got := errorDeclViolation(rel)
		require.Equalf(t, bad, got != "", "%s: %q", rel, got)
	}
}

func TestDuplicateCodeViolations(t *testing.T) {
	decls := map[string]map[string][]string{
		"party": {
			"PARTY_FULL":      {"internal/party/errors.go", "internal/party/domain/errors.go"},
			"PARTY_NOT_FOUND": {"internal/party/domain/errors.go"},
		},
		"guild": {"GUILD_FULL": {"internal/guild/errors.go"}},
	}

	v := strings.Join(duplicateCodeViolations(decls), "\n")

	require.Contains(t, v, "錯誤碼 PARTY_FULL 在模組 party 中重複宣告了 2 次")
	require.NotContains(t, v, "PARTY_NOT_FOUND")
	require.NotContains(t, v, "GUILD_FULL")
}

func TestErrorConstructors_IgnoresCommentsAndStrings(t *testing.T) {
	src := `package party

// 範例：apperr.Invalid("PARTY_FULL", "隊伍已滿")
var doc = "apperr.Conflict(\"PARTY_FULL\", \"x\")"

var (
	ErrFull = apperr.Conflict("PARTY_FULL", "隊伍已滿")
	ErrDyn  = apperr.Invalid(code, "x")
)
`

	calls, codes, err := errcodes.Constructors("errors.go", []byte(src))

	require.NoError(t, err)
	require.Equal(t, 2, calls, "註解與字串裡的範例不算宣告")
	require.Equal(t, []string{"PARTY_FULL"}, codes)
}

func TestHTTPFileName(t *testing.T) {
	for name, ok := range map[string]bool{
		"http.go":              true,
		"http_members.go":      true,
		"party.go":             false,
		"application.go":       false,
		"httpclient.go":        false,
		"http_members_test.go": true, // 測試檔不經這個規則檢查，檔名本身仍符合
	} {
		require.Equalf(t, ok, httpFile.MatchString(name), name)
	}
}

func TestCheckGinFiles(t *testing.T) {
	root := t.TempDir()
	write := func(rel, src string) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o750))
		require.NoError(t, os.WriteFile(p, []byte(src), 0o600))
	}
	importGin := func(pkg string) string { return "package " + pkg + "\n\nimport _ \"github.com/gin-gonic/gin\"\n" }
	write("internal/party/http.go", importGin("party"))
	write("internal/party/http_members.go", importGin("party"))
	write("internal/party/http_test.go", importGin("party_test"))
	write("internal/party/application.go", importGin("party"))
	write("internal/party/policy.go", "package party\n\nimport _ `github.com/gin-gonic/gin`\n")
	write("internal/app/http.go", importGin("app"))

	v, err := checkGinFiles(root)

	require.NoError(t, err)
	require.Len(t, v, 2, "反引號的 import 路徑也要擋下")
	joined := strings.Join(v, "\n")
	require.Contains(t, joined, "internal/party/application.go")
	require.Contains(t, joined, "internal/party/policy.go")
}

func TestCheckPartyMemberInserts(t *testing.T) {
	root := filepath.Join(t.TempDir(), "repo[local]")
	files := map[string]string{
		"party/access.go": `package party
func insertMember() { q.InsertMember(ctx, in) }
func join() { insertMember() }
// q.InsertMember(ctx, in)
var example = "q.InsertMember"
`,
		"party/join.go": `package party
func joinDirectly() { q.InsertMember(ctx, in) }
var insert = q.InsertMember
func (m *Module) insertMember() { m.q.InsertMember(ctx, in) }
`,
		"party/seed_test.go":       "package party_test\nfunc seed() { q.InsertMember(ctx, in) }",
		"party/sqlcgen/queries.go": "package sqlcgen\nvar insert = q.InsertMember",
		"guild/member.go":          "package guild\nfunc join() { q.InsertMember(ctx, in) }",
	}
	for name, src := range files {
		path := filepath.Join(root, "internal", name)
		require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o750))
		require.NoError(t, os.WriteFile(path, []byte(src), 0o600))
	}

	violations, err := checkPartyMemberInserts(root)
	require.NoError(t, err)
	require.Len(t, violations, 3)
	for i, loc := range []string{"join.go:2", "join.go:3", "join.go:4"} {
		require.Contains(t, violations[i], "internal/party/"+loc)
		require.Contains(t, violations[i], "insertMember")
	}
}

func TestMigrationViolations(t *testing.T) {
	good := "-- +goose Up\nCREATE TABLE party.parties (\n  id uuid NOT NULL,\n  CONSTRAINT parties_pk PRIMARY KEY (id)\n);\nCREATE INDEX parties_status_idx ON party.parties (status);\n-- +goose Down\nDROP TABLE party.parties;\n"
	require.Empty(t, migrationViolations("20261201000000_parties.sql", good))

	bad := "-- +goose Up\nCREATE TABLE t (\n  id uuid PRIMARY KEY,\n  CONSTRAINT t_key UNIQUE (id)\n);\nCREATE INDEX t_status ON t (id);\n"
	v := strings.Join(migrationViolations("0001_t.sql", bad), "\n")
	require.Contains(t, v, "檔名必須符合")
	require.Contains(t, v, "+goose Down")
	require.Contains(t, v, "約束 t_key")
	require.Contains(t, v, "索引 t_status")
	require.Contains(t, v, "每個約束都必須具名")
}

func TestSQLSchemaViolations_CaseInsensitiveQuotedAndBlockComments(t *testing.T) {
	sql := `
/* identity.accounts 在區塊註解中不算違規 */
SELECT * FROM IDENTITY.accounts;
SELECT * FROM "identity"."sessions";
SELECT * FROM "IDENTITY"."character_profiles_v";
`
	v := sqlSchemaViolations("party", "q.sql", stripSQLComments(sql))
	require.Len(t, v, 2)
	joined := strings.Join(v, "\n")
	require.Contains(t, joined, "identity.accounts")
	require.Contains(t, joined, "identity.sessions")
	require.NotContains(t, joined, "character_profiles_v")
}

func TestErrorConstructors_SupportsImportAliasAndPrefixCheck(t *testing.T) {
	src := `package catalog

import ae "github.com/tian841224/oneshort-backend/internal/platform/apperr"

var ErrWrongPrefix = ae.Invalid("IDENTITY_BAD", "錯模組前綴")
`
	calls, codes, err := errcodes.Constructors("errors.go", []byte(src))
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Equal(t, []string{"IDENTITY_BAD"}, codes)

	v := errorCodeViolations(map[string]string{
		"IDENTITY_BAD": "internal/catalog/errors.go",
		"CATALOG_OK":   "internal/catalog/errors.go",
	})
	require.Len(t, v, 1)
	require.Contains(t, v[0], "必須以 CATALOG_ 開頭")
}
