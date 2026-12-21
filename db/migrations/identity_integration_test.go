//go:build integration

// 用途：identity schema 的整合測試（需要真的 PostgreSQL，執行 `make test-integration`）：
// 逐條確認資料表的約束真的會擋下不合規的資料，以及外鍵的連帶刪除與 character_profiles_v 的欄位。

package migrations_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// 測試資料用的固定時間與職業。
var (
	now        = testkit.DefaultNow
	jobClassID = 0
)

// fixture 是每個情境開始前已存在的資料：一個會員、一個訪客，各有一個主角色。
type fixture struct {
	member, guest         uuid.UUID
	memberChar, guestChar uuid.UUID
}

// identityDB 建立測試資料庫並寫入情境共用的職業。
func identityDB(t *testing.T) *db.Pool {
	t.Helper()
	pool := testkit.NewDB(t)
	_, err := pool.Exec(context.Background(),
		`INSERT INTO catalog.job_classes (id, name) VALUES ($1, '初心者')`, jobClassID)
	require.NoError(t, err)
	return pool
}

// inTx 在一個最後會 rollback 的交易內建立 fixture 並執行 fn，讓每個情境互不影響。
func inTx(t *testing.T, pool *db.Pool, fn func(tx pgx.Tx, f fixture) error) error {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(ctx) }()

	f := fixture{member: newID(), guest: newID(), memberChar: newID(), guestChar: newID()}
	mustExec(t, tx, `INSERT INTO identity.accounts (id, kind, pin_hash, created_at) VALUES ($1, 'MEMBER', 'h', $2)`, f.member, now)
	mustExec(t, tx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'GUEST', $2)`, f.guest, now)
	mustExec(t, tx, insertCharacter, f.memberChar, f.member, "ABC123", "會員角色", jobClassID, 100, true)
	mustExec(t, tx, insertCharacter, f.guestChar, f.guest, nil, "訪客", jobClassID, 10, true)
	return fn(tx, f)
}

const insertCharacter = `INSERT INTO identity.characters
	(id, account_id, code, name, job_class_id, level, is_primary, created_at, updated_at)
	VALUES ($1, $2, $3, $4, $5, $6, $7, now(), now())`

const insertSession = `INSERT INTO identity.sessions
	(id, token_hash, account_id, current_character_id, created_at, last_seen_at, expires_at, absolute_expires_at)
	VALUES ($1, $2, $3, $4, $5, $5, $6, $7)`

func newID() uuid.UUID { return uuid.Must(uuid.NewV7()) }

func token(b byte) []byte { return []byte(strings.Repeat(string(rune(b)), 32)) }

func exec(tx pgx.Tx, sql string, args ...any) error {
	_, err := tx.Exec(context.Background(), sql, args...)
	return err
}

func mustExec(t *testing.T, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	require.NoError(t, exec(tx, sql, args...))
}

func TestIdentitySchema_PlayerCodeMigration(t *testing.T) {
	pool := identityDB(t)
	ctx := t.Context()
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	const previous = 20261221120000
	require.NoError(t, m.DownTo(ctx, previous))
	owner, id := newID(), newID()
	_, err = pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, owner, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, insertCharacter, id, owner, "ORIGIN", "既有角色", jobClassID, 100, true)
	require.NoError(t, err)
	icon := []byte{1, 2, 3}
	_, err = pool.Exec(ctx, `INSERT INTO identity.character_icons (character_id, content_type, data) VALUES ($1, $2, $3)`, id, "image/png", icon)
	require.NoError(t, err)
	require.NoError(t, m.Up(ctx))
	var storedIcon []byte
	require.NoError(t, pool.QueryRow(ctx, `SELECT data FROM identity.character_icons WHERE character_id = $1`, id).Scan(&storedIcon))
	require.Equal(t, icon, storedIcon)
	var loginCode string
	var playerCode *string
	const read = `SELECT code, player_code FROM identity.characters WHERE id = $1`
	require.NoError(t, pool.QueryRow(ctx, read, id).Scan(&loginCode, &playerCode))
	require.Equal(t, "ORIGIN", loginCode)
	require.Nil(t, playerCode)
	_, err = pool.Exec(ctx, `UPDATE identity.characters SET player_code = 'GAME01' WHERE id = $1`, id)
	require.NoError(t, err)
	require.ErrorContains(t, m.DownTo(ctx, previous), "仍有角色使用玩家代碼")
	require.NoError(t, pool.QueryRow(ctx, read, id).Scan(&loginCode, &playerCode))
	require.Equal(t, "ORIGIN", loginCode)
	require.Equal(t, "GAME01", *playerCode)
}

func TestIdentitySchema_PlayerCode(t *testing.T) {
	pool := identityDB(t)
	const setCode = `UPDATE identity.characters SET player_code = $2 WHERE id = $1`
	for _, invalid := range []string{"ABCDE", "ABCDEFGHI", " abcdef", "abcdef", "ＡＢＣ１２３", "ABC 123", "AB_123"} {
		t.Run(invalid, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				return exec(tx, setCode, f.memberChar, invalid)
			})
			require.True(t, db.IsCheckViolation(err, "characters_player_code_ck"), "%v", err)
		})
	}
	t.Run("停用仍占用玩家代碼", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			mustExec(t, tx, setCode, f.memberChar, "ABC123")
			mustExec(t, tx, `UPDATE identity.characters SET deleted_at = now(), is_primary = false WHERE id = $1`, f.memberChar)
			second := newID()
			mustExec(t, tx, insertCharacter, second, f.member, "SECOND", "分身", jobClassID, 1, false)
			return exec(tx, setCode, second, "ABC123")
		})
		require.True(t, db.IsUniqueViolation(err, "characters_player_code_uq"), "%v", err)
	})
}

// TestIdentitySchema_RejectsInvalidRows：每個情境寫入一筆違規資料，必須被指定的約束擋下。
func TestIdentitySchema_RejectsInvalidRows(t *testing.T) {
	pool := identityDB(t)
	day := 24 * time.Hour

	type check func(error, string) bool
	cases := []struct {
		name       string
		constraint string
		is         check
		run        func(tx pgx.Tx, f fixture) error
	}{
		{"帳號種類只能是 MEMBER 或 GUEST", "accounts_kind_ck", db.IsCheckViolation, func(tx pgx.Tx, _ fixture) error {
			return exec(tx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'ADMIN', $2)`, newID(), now)
		}},
		{"訪客不能有 PIN", "accounts_pin_hash_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `UPDATE identity.accounts SET pin_hash = 'h' WHERE id = $1`, f.guest)
		}},
		{"訪客不能是管理員", "accounts_is_admin_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `UPDATE identity.accounts SET is_admin = true WHERE id = $1`, f.guest)
		}},
		{"訪客沒有升級時間", "accounts_upgraded_at_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `UPDATE identity.accounts SET upgraded_at = $2 WHERE id = $1`, f.guest, now)
		}},
		{"會員沒有訪客過期時間", "accounts_guest_expired_at_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `UPDATE identity.accounts SET guest_expired_at = $2 WHERE id = $1`, f.member, now)
		}},
		{"帳號不能合併到自己", "accounts_merged_into_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `UPDATE identity.accounts SET merged_into = id WHERE id = $1`, f.member)
		}},
		{"同一個 Discord 只能綁一個帳號", "auth_identities_provider_subject_uq", db.IsUniqueViolation, func(tx pgx.Tx, f fixture) error {
			other := newID()
			if err := exec(tx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, other, now); err != nil {
				return err
			}
			if err := exec(tx, `INSERT INTO identity.auth_identities VALUES ($1, $2, 'DISCORD', '123', $3)`, newID(), f.member, now); err != nil {
				return err
			}
			return exec(tx, `INSERT INTO identity.auth_identities VALUES ($1, $2, 'DISCORD', '123', $3)`, newID(), other, now)
		}},
		{"一個帳號只能綁一個 Discord", "auth_identities_account_provider_uq", db.IsUniqueViolation, func(tx pgx.Tx, f fixture) error {
			if err := exec(tx, `INSERT INTO identity.auth_identities VALUES ($1, $2, 'DISCORD', '1', $3)`, newID(), f.member, now); err != nil {
				return err
			}
			return exec(tx, `INSERT INTO identity.auth_identities VALUES ($1, $2, 'DISCORD', '2', $3)`, newID(), f.member, now)
		}},
		{"角色代碼要先轉大寫", "characters_code_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, "abc", "角色", jobClassID, 1, false)
		}},
		{"角色代碼要先去空白", "characters_code_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, " ABC", "角色", jobClassID, 1, false)
		}},
		{"角色代碼最多 8 碼", "characters_code_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, "ABCDEFGH9", "角色", jobClassID, 1, false)
		}},
		{"角色代碼不能重複（包含已刪除的角色）", "characters_code_uq", db.IsUniqueViolation, func(tx pgx.Tx, f fixture) error {
			if err := exec(tx, `UPDATE identity.characters SET deleted_at = now(), is_primary = false WHERE id = $1`, f.memberChar); err != nil {
				return err
			}
			return exec(tx, insertCharacter, newID(), f.guest, "ABC123", "角色", jobClassID, 1, false)
		}},
		{"角色名稱最多 20 字", "characters_name_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, nil, strings.Repeat("楓", 21), jobClassID, 1, false)
		}},
		{"角色名稱不能是空字串", "characters_name_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, nil, "", jobClassID, 1, false)
		}},
		{"等級不能小於 1", "characters_level_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, nil, "角色", jobClassID, 0, false)
		}},
		{"等級不能大於 200", "characters_level_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, nil, "角色", jobClassID, 201, false)
		}},
		{"頭像連結最多 512 字", "characters_avatar_url_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			id := newID()
			if err := exec(tx, insertCharacter, id, f.member, nil, "角色", jobClassID, 1, false); err != nil {
				return err
			}
			return exec(tx, "UPDATE identity.characters SET avatar_url = $2 WHERE id = $1", id, "https://a.example/"+strings.Repeat("a", 495))
		}},
		{"頭像連結必須是 https", "characters_avatar_url_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, "UPDATE identity.characters SET avatar_url = $2 WHERE id = $1", f.memberChar, "http://a.example/a.png")
		}},
		{"頭像連結不能只有協定頭", "characters_avatar_url_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, "UPDATE identity.characters SET avatar_url = $2 WHERE id = $1", f.memberChar, "https://")
		}},
		{"職業必須在職業清單內", "characters_job_class_id_fk", db.IsForeignKeyViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, nil, "角色", 9999, 1, false)
		}},
		{"職業被角色使用時不能刪除", "characters_job_class_id_fk", db.IsForeignKeyViolation, func(tx pgx.Tx, _ fixture) error {
			return exec(tx, `DELETE FROM catalog.job_classes WHERE id = $1`, jobClassID)
		}},
		{"每個帳號最多一個未刪除的主角色", "characters_account_primary_uq", db.IsUniqueViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertCharacter, newID(), f.member, nil, "第二個主角", jobClassID, 1, true)
		}},
		{"session token 雜湊必須是 32 bytes", "sessions_token_hash_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertSession, newID(), []byte("short"), f.guest, nil, now, now.Add(day), nil)
		}},
		{"session token 雜湊不能重複", "sessions_token_hash_uq", db.IsUniqueViolation, func(tx pgx.Tx, f fixture) error {
			if err := exec(tx, insertSession, newID(), token('a'), f.guest, nil, now, now.Add(day), nil); err != nil {
				return err
			}
			return exec(tx, insertSession, newID(), token('a'), f.member, nil, now, now.Add(day), nil)
		}},
		{"session 到期時間不能超過絕對上限", "sessions_expires_at_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, insertSession, newID(), token('b'), f.member, nil, now, now.Add(91*day), now.Add(90*day))
		}},
		{"user agent 最多 512 字", "sessions_user_agent_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			id := newID()
			if err := exec(tx, insertSession, id, token('c'), f.guest, nil, now, now.Add(day), nil); err != nil {
				return err
			}
			return exec(tx, `UPDATE identity.sessions SET user_agent = $2 WHERE id = $1`, id, strings.Repeat("x", 513))
		}},
		{"封禁到期時間要晚於建立時間", "bans_banned_until_ck", db.IsCheckViolation, func(tx pgx.Tx, _ fixture) error {
			return exec(tx, `INSERT INTO identity.bans (id, provider, subject, banned_until, created_at)
				VALUES ($1, 'DISCORD', '1', $2, $2)`, newID(), now)
		}},
		{"有解除者就要有解除時間", "bans_lifted_ck", db.IsCheckViolation, func(tx pgx.Tx, f fixture) error {
			return exec(tx, `INSERT INTO identity.bans (id, provider, subject, created_at, lifted_by)
				VALUES ($1, 'DISCORD', '1', $2, $3)`, newID(), now, f.member)
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, tc.run)
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期被 %s 擋下，實際錯誤：%v", tc.constraint, err)
		})
	}
}

// TestIdentitySchema_AcceptsBoundaryValues：範圍邊界與允許的狀態要能寫入。
func TestIdentitySchema_AcceptsBoundaryValues(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		mustExec(t, tx, insertCharacter, newID(), f.member, "ABCD1234", strings.Repeat("楓", 20), jobClassID, 200, false)
		mustExec(t, tx, insertCharacter, newID(), f.member, "Z", "角", jobClassID, 1, false)
		// 主角色軟刪除後，可以再指定新的主角色。
		mustExec(t, tx, `UPDATE identity.characters SET deleted_at = now() WHERE id = $1`, f.memberChar)
		mustExec(t, tx, insertCharacter, newID(), f.member, nil, "新主角", jobClassID, 50, true)
		// 訪客沒有絕對上限；已解除的封禁不影響同一個登入方式再被封禁。
		mustExec(t, tx, insertSession, newID(), token('e'), f.guest, f.guestChar, now, now.Add(24*time.Hour), nil)
		mustExec(t, tx, `INSERT INTO identity.bans (id, provider, subject, created_at, lifted_at, lifted_by)
			VALUES ($1, 'DISCORD', '9', $2, $2, $3)`, newID(), now, f.member)
		mustExec(t, tx, `INSERT INTO identity.bans (id, provider, subject, created_at) VALUES ($1, 'DISCORD', '9', $2)`, newID(), now)
		return nil
	})
	require.NoError(t, err)
}

// TestIdentitySchema_MergeIntentsTableRemoved：帳號合併已移除，一次性合併確認 token 表不再存在。
func TestIdentitySchema_MergeIntentsTableRemoved(t *testing.T) {
	pool := identityDB(t)
	var regclass *string
	require.NoError(t, pool.QueryRow(context.Background(), `SELECT to_regclass('identity.merge_intents')::text`).Scan(&regclass))
	require.Nil(t, regclass)
}

// TestIdentitySchema_DropMergeIntentsDownRestoresTable：降版完整重建 merge_intents 的約束與索引，再升版又移除。
func TestIdentitySchema_DropMergeIntentsDownRestoresTable(t *testing.T) {
	pool := identityDB(t)
	ctx := t.Context()
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261220100000))
		rows, err := pool.Query(ctx, `SELECT conname || ':' || contype::text || ':' || confdeltype::text FROM pg_constraint
			WHERE conrelid = 'identity.merge_intents'::regclass ORDER BY conname`)
		require.NoError(t, err)
		var constraints []string
		for rows.Next() {
			var c string
			require.NoError(t, rows.Scan(&c))
			constraints = append(constraints, c)
		}
		require.NoError(t, rows.Err())
		require.Equal(t, []string{
			"merge_intents_accounts_ck:c: ",
			"merge_intents_pk:p: ",
			"merge_intents_source_account_id_fk:f:c",
			"merge_intents_target_account_id_fk:f:c",
			"merge_intents_token_hash_ck:c: ",
		}, constraints)

		irows, err := pool.Query(ctx, `SELECT indexname FROM pg_indexes
			WHERE schemaname = 'identity' AND tablename = 'merge_intents' AND indexname LIKE '%\_idx' ORDER BY indexname`)
		require.NoError(t, err)
		var indexes []string
		for irows.Next() {
			var n string
			require.NoError(t, irows.Scan(&n))
			indexes = append(indexes, n)
		}
		require.NoError(t, irows.Err())
		require.Equal(t, []string{
			"merge_intents_expires_at_idx",
			"merge_intents_source_account_id_idx",
			"merge_intents_target_account_id_idx",
		}, indexes)

		require.NoError(t, m.Up(ctx))
		var regclass *string
		require.NoError(t, pool.QueryRow(ctx, `SELECT to_regclass('identity.merge_intents')::text`).Scan(&regclass))
		require.Nil(t, regclass)
	}
}

// TestIdentitySchema_DeletingAccountCascades：刪除帳號（訪客清除）時，角色、登入方式、session 一起刪除；
// 指向它的封禁者設為空。
func TestIdentitySchema_DeletingAccountCascades(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		ctx := context.Background()
		mustExec(t, tx, `INSERT INTO identity.auth_identities VALUES ($1, $2, 'DISCORD', '1', $3)`, newID(), f.guest, now)
		mustExec(t, tx, insertSession, newID(), token('f'), f.guest, f.guestChar, now, now.Add(time.Hour), nil)
		banID := newID()
		mustExec(t, tx, `INSERT INTO identity.bans (id, provider, subject, banned_by, created_at) VALUES ($1, 'DISCORD', '2', $2, $3)`, banID, f.guest, now)

		mustExec(t, tx, `DELETE FROM identity.accounts WHERE id = $1`, f.guest)

		var left int
		require.NoError(t, tx.QueryRow(ctx, `SELECT
			(SELECT count(*) FROM identity.characters WHERE account_id = $1) +
			(SELECT count(*) FROM identity.auth_identities WHERE account_id = $1) +
			(SELECT count(*) FROM identity.sessions WHERE account_id = $1)`, f.guest).Scan(&left))
		require.Zero(t, left)

		var bannedBy *uuid.UUID
		require.NoError(t, tx.QueryRow(ctx, `SELECT banned_by FROM identity.bans WHERE id = $1`, banID).Scan(&bannedBy))
		require.Nil(t, bannedBy)
		return nil
	})
	require.NoError(t, err)
}

// TestIdentitySchema_DeletingCharacterClearsCurrentCharacter：角色真的被刪除時，session 的目前角色設為空。
func TestIdentitySchema_DeletingCharacterClearsCurrentCharacter(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		sessionID := newID()
		mustExec(t, tx, insertSession, sessionID, token('h'), f.member, f.memberChar, now, now.Add(time.Hour), now.Add(2*time.Hour))
		mustExec(t, tx, `DELETE FROM identity.characters WHERE id = $1`, f.memberChar)

		var current *uuid.UUID
		require.NoError(t, tx.QueryRow(context.Background(),
			`SELECT current_character_id FROM identity.sessions WHERE id = $1`, sessionID).Scan(&current))
		require.Nil(t, current)
		return nil
	})
	require.NoError(t, err)
}

// TestCharacterProfilesView_ExposesContractColumns 確認 view 的欄位與順序符合對外契約。
func TestCharacterProfilesView_ExposesContractColumns(t *testing.T) {
	pool := identityDB(t)
	err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
		createdAt := now.Add(time.Minute)
		mustExec(t, tx, `UPDATE identity.characters SET created_at = $1, updated_at = $2 WHERE id = $3`,
			createdAt, createdAt.Add(time.Minute), f.guestChar)
		rows, err := tx.Query(context.Background(),
			`SELECT * FROM identity.character_profiles_v WHERE id = $1`, f.guestChar)
		require.NoError(t, err)
		defer rows.Close()

		var cols []string
		for _, fd := range rows.FieldDescriptions() {
			cols = append(cols, fd.Name)
		}
		require.Equal(t, []string{
			"id", "account_id", "account_kind", "name", "code",
			"job_class_id", "level", "is_primary", "deleted_at", "created_at",
		}, cols)

		require.True(t, rows.Next())
		vals, err := rows.Values()
		require.NoError(t, err)
		require.Equal(t, "GUEST", vals[2])
		require.Equal(t, "訪客", vals[3])
		require.Nil(t, vals[4])
		got, ok := vals[9].(time.Time)
		require.True(t, ok)
		require.Equal(t, createdAt.UTC(), got.UTC())
		return nil
	})
	require.NoError(t, err)
}

// TestIdentityLookupIndexesMigration_DownAndUp：外鍵查找用的部分索引與頭像 https 約束可以降版再升版，
// 降版後恢復只限制長度的頭像約束。
func TestIdentityLookupIndexesMigration_DownAndUp(t *testing.T) {
	pool := identityDB(t)
	ctx := t.Context()
	m, err := db.NewMigrator(pool)
	require.NoError(t, err)
	defer func() { _ = m.Close() }()
	const indexes = `SELECT count(*) FROM pg_indexes
		WHERE (schemaname, tablename, indexname) IN (
			('identity', 'sessions', 'sessions_current_character_id_idx'),
			('identity', 'bans', 'bans_banned_by_idx'),
			('identity', 'bans', 'bans_lifted_by_idx')
		) AND indexdef LIKE '%WHERE%IS NOT NULL%'`
	var n int
	require.NoError(t, pool.QueryRow(ctx, indexes).Scan(&n))
	require.Equal(t, 3, n)

	account, character := newID(), newID()
	_, err = pool.Exec(ctx, `INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)`, account, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, insertCharacter, character, account, "AVA1", "頭像", jobClassID, 1, true)
	require.NoError(t, err)
	const setAvatar = `UPDATE identity.characters SET avatar_url = $2 WHERE id = $1`

	for range 2 {
		require.NoError(t, m.DownTo(ctx, 20261219120000))
		require.NoError(t, pool.QueryRow(ctx, indexes).Scan(&n))
		require.Zero(t, n)
		_, err = pool.Exec(ctx, setAvatar, character, "http://a.example/a.png")
		require.NoError(t, err, "降版後只限制長度")
		_, err = pool.Exec(ctx, setAvatar, character, "https://a.example/"+strings.Repeat("a", 495))
		require.True(t, db.IsCheckViolation(err, "characters_avatar_url_ck"), "%v", err)

		// 舊資料不符合新約束時整筆升版失敗
		require.Error(t, m.Up(ctx))
		_, err = pool.Exec(ctx, setAvatar, character, "https://a.example/a.png")
		require.NoError(t, err)
		require.NoError(t, m.Up(ctx))
		require.NoError(t, pool.QueryRow(ctx, indexes).Scan(&n))
		require.Equal(t, 3, n)
	}
}
