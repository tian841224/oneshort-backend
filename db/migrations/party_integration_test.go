//go:build integration

// 用途：party schema 的整合測試（需要真的 PostgreSQL）：逐條確認隊伍、席位、成員、申請、
// visitor 與密碼檢視授權的約束真的會擋下不合規的資料，以及排他、一格一人、一位隊長、
// 可延遲約束與外鍵連帶刪除的行為。

package migrations_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// 隊伍測試共用的目標：一個 BOSS 目標與一張地圖。
var (
	partyRaidID = uuid.MustParse("0193e0a0-0000-7000-8000-000000000001")
	partyMapID  = 1001
)

// partyDB 建立測試資料庫並補上隊伍需要的 catalog 資料。
func partyDB(t *testing.T) *db.Pool {
	t.Helper()
	pool := identityDB(t)
	ctx := context.Background()
	_, err := pool.Exec(ctx, `INSERT INTO catalog.raid_targets (id, kind, name, is_enabled, sort_order) VALUES ($1, 'BOSS', '殘暴炎魔', true, 1)`, partyRaidID)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO catalog.maps (id, game_map_id, code, region, name, sort_order) VALUES ($1, NULL, '01001', '維多利亞', '弓箭手村', 1)`, partyMapID)
	require.NoError(t, err)
	return pool
}

// insertRow 依 cols 的欄位與值組出 INSERT；欄位排序固定，nil 代表 NULL。
func insertRow(tx pgx.Tx, table string, cols map[string]any) error {
	keys := make([]string, 0, len(cols))
	for k := range cols {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	args := make([]any, len(keys))
	marks := make([]string, len(keys))
	for i, k := range keys {
		args[i] = cols[k]
		marks[i] = fmt.Sprintf("$%d", i+1)
	}
	_, err := tx.Exec(context.Background(),
		fmt.Sprintf("INSERT INTO %s (%s) VALUES (%s)", table, strings.Join(keys, ", "), strings.Join(marks, ", ")), args...)
	return err
}

// merged 回傳 base 套用 over 後的新 map（over 的 nil 值會覆蓋成 NULL）。
func merged(base, over map[string]any) map[string]any {
	out := make(map[string]any, len(base)+len(over))
	for k, v := range base {
		out[k] = v
	}
	for k, v := range over {
		out[k] = v
	}
	return out
}

func partyCols(id uuid.UUID, over map[string]any) map[string]any {
	return merged(map[string]any{
		"id": id, "kind": "STANDARD", "scope": "PUBLIC", "guild_id": nil, "timing": "IMMEDIATE",
		"scheduled_at": nil, "type": "BOSS", "target_raid_id": partyRaidID, "target_map_id": nil,
		"target_custom_name": nil, "title": "炎魔速刷", "note": "", "channel": nil,
		"requires_password": false, "password_ciphertext": nil, "requires_approval": false,
		"allow_unlinked": true, "show_channel_on_card": false, "status": "RECRUITING",
		"hidden_reason": nil, "idle_stage": nil, "last_activity_at": now, "active_until": now.Add(24 * time.Hour),
		"close_reason": nil, "closed_at": nil, "revision": 1, "created_at": now, "updated_at": now,
	}, over)
}

func slotCols(id, partyID uuid.UUID, order int, over map[string]any) map[string]any {
	return merged(map[string]any{
		"id": id, "party_id": partyID, "slot_order": order, "job_class_ids": []int16{},
		"min_level": nil, "max_level": nil, "is_required": false, "is_open": true, "note": "",
	}, over)
}

func memberCols(id, partyID uuid.UUID, slotID, charID any, over map[string]any) map[string]any {
	return merged(map[string]any{
		"id": id, "party_id": partyID, "slot_id": slotID, "character_id": charID, "role": "MEMBER",
		"exclusive": true, "placeholder_label": nil, "joined_at": now, "left_at": nil, "leave_reason": nil,
	}, over)
}

func applicationCols(id, partyID, charID uuid.UUID, over map[string]any) map[string]any {
	return merged(map[string]any{
		"id": id, "party_id": partyID, "character_id": charID, "preferred_slot_id": nil,
		"status": "PENDING", "cancel_reason": nil, "created_at": now, "decided_at": nil, "decided_by": nil,
	}, over)
}

// mustParty、mustSlot 建立必要的前置資料，失敗就中止測試。
func mustParty(t *testing.T, tx pgx.Tx, over map[string]any) uuid.UUID {
	t.Helper()
	id := newID()
	require.NoError(t, insertRow(tx, "party.parties", partyCols(id, over)))
	return id
}

func mustSlot(t *testing.T, tx pgx.Tx, partyID uuid.UUID, order int) uuid.UUID {
	t.Helper()
	id := newID()
	require.NoError(t, insertRow(tx, "party.party_slots", slotCols(id, partyID, order, nil)))
	return id
}

// mustCharacter 為會員新增一個啟用角色並回傳 ID。
func mustCharacter(t *testing.T, tx pgx.Tx, account uuid.UUID, code string) uuid.UUID {
	t.Helper()
	id := newID()
	mustExec(t, tx, insertCharacter, id, account, code, "角色"+code, jobClassID, 100, false)
	return id
}

func TestPartySchema_RejectsInvalidParties(t *testing.T) {
	pool := partyDB(t)
	long := func(n int) string { return strings.Repeat("字", n) }
	closed := map[string]any{"status": "CLOSED", "close_reason": "LEADER_CLOSED", "closed_at": now}
	cases := []struct {
		name       string
		constraint string
		is         func(error, string) bool
		over       map[string]any
	}{
		{"kind 只能是 STANDARD 或 QUICK", "parties_kind_ck", db.IsCheckViolation, map[string]any{"kind": "OTHER"}},
		{"scope 只能是 PUBLIC 或 GUILD", "parties_scope_ck", db.IsCheckViolation, map[string]any{"scope": "OTHER"}},
		{"timing 只能是 IMMEDIATE 或 SCHEDULED", "parties_timing_ck", db.IsCheckViolation, map[string]any{"timing": "OTHER"}},
		{"type 只能是 BOSS、GROUP、TRAINING", "parties_type_ck", db.IsCheckViolation, map[string]any{"type": "OTHER"}},
		{"status 只能是四種狀態", "parties_status_ck", db.IsCheckViolation, map[string]any{"status": "OPEN"}},
		{"GUILD 隊伍必須有 guild_id", "parties_guild_id_ck", db.IsCheckViolation, map[string]any{"scope": "GUILD"}},
		{"PUBLIC 隊伍不能有 guild_id", "parties_guild_id_ck", db.IsCheckViolation, map[string]any{"guild_id": newID()}},
		{"SCHEDULED 隊伍必須有 scheduled_at", "parties_scheduled_at_ck", db.IsCheckViolation, map[string]any{"timing": "SCHEDULED"}},
		{"IMMEDIATE 隊伍不能有 scheduled_at", "parties_scheduled_at_ck", db.IsCheckViolation, map[string]any{"scheduled_at": now}},
		{"快速隊伍不能是公會隊伍", "parties_quick_ck", db.IsCheckViolation, map[string]any{"kind": "QUICK", "scope": "GUILD", "guild_id": newID()}},
		{"快速隊伍不能是預約隊伍", "parties_quick_ck", db.IsCheckViolation, map[string]any{"kind": "QUICK", "timing": "SCHEDULED", "scheduled_at": now}},
		{"快速隊伍的密碼與審核不能同時開啟", "parties_join_mode_ck", db.IsCheckViolation, map[string]any{
			"kind": "QUICK", "requires_password": true, "password_ciphertext": []byte{1}, "requires_approval": true,
		}},
		{"一般隊伍的密碼與審核不能同時開啟", "parties_join_mode_ck", db.IsCheckViolation, map[string]any{
			"kind": "STANDARD", "requires_password": true, "password_ciphertext": []byte{1}, "requires_approval": true,
		}},
		{"BOSS 不能同時有目標與自訂名稱", "parties_target_ck", db.IsCheckViolation, map[string]any{"target_custom_name": "自訂"}},
		{"BOSS 必須有目標或自訂名稱", "parties_target_ck", db.IsCheckViolation, map[string]any{"target_raid_id": nil}},
		{"BOSS 不能指定地圖", "parties_target_ck", db.IsCheckViolation, map[string]any{"target_map_id": partyMapID}},
		{"TRAINING 必須指定地圖", "parties_target_ck", db.IsCheckViolation, map[string]any{"type": "TRAINING", "target_raid_id": nil}},
		{"TRAINING 不能指定 BOSS 目標", "parties_target_ck", db.IsCheckViolation, map[string]any{"type": "TRAINING", "target_map_id": partyMapID}},
		{"TRAINING 不能有自訂名稱", "parties_target_ck", db.IsCheckViolation, map[string]any{
			"type": "TRAINING", "target_raid_id": nil, "target_map_id": partyMapID, "target_custom_name": "自訂",
		}},
		{"標題不能為空", "parties_title_ck", db.IsCheckViolation, map[string]any{"title": ""}},
		{"標題最多 64 字元", "parties_title_ck", db.IsCheckViolation, map[string]any{"title": long(65)}},
		{"備註最多 500 字元", "parties_note_ck", db.IsCheckViolation, map[string]any{"note": long(501)}},
		{"自訂目標名稱最多 64 字元", "parties_target_custom_name_ck", db.IsCheckViolation, map[string]any{
			"target_raid_id": nil, "target_custom_name": long(65),
		}},
		{"自訂目標名稱不能為空", "parties_target_custom_name_ck", db.IsCheckViolation, map[string]any{
			"target_raid_id": nil, "target_custom_name": "",
		}},
		{"頻道只能是數字", "parties_channel_ck", db.IsCheckViolation, map[string]any{"channel": "ab"}},
		{"頻道最多 4 位", "parties_channel_ck", db.IsCheckViolation, map[string]any{"channel": "12345"}},
		{"需要密碼時必須有密文", "parties_password_ck", db.IsCheckViolation, map[string]any{"requires_password": true}},
		{"不需要密碼時不能有密文", "parties_password_ck", db.IsCheckViolation, map[string]any{"password_ciphertext": []byte{1}}},
		{"hidden_reason 只能是 MANUAL 或 IDLE", "parties_hidden_reason_ck", db.IsCheckViolation, map[string]any{
			"status": "HIDDEN", "hidden_reason": "OTHER",
		}},
		{"HIDDEN 必須有 hidden_reason", "parties_hidden_ck", db.IsCheckViolation, map[string]any{"status": "HIDDEN"}},
		{"非 HIDDEN 不能有 hidden_reason", "parties_hidden_ck", db.IsCheckViolation, map[string]any{"hidden_reason": "MANUAL"}},
		{"idle_stage 只能是 WARNED 或 FINAL_WARNED", "parties_idle_stage_ck", db.IsCheckViolation, map[string]any{
			"status": "HIDDEN", "hidden_reason": "IDLE", "idle_stage": "OTHER",
		}},
		{"手動隱藏不能有 idle_stage", "parties_idle_stage_state_ck", db.IsCheckViolation, map[string]any{
			"status": "HIDDEN", "hidden_reason": "MANUAL", "idle_stage": "WARNED",
		}},
		{"閒置隱藏必須有 idle_stage", "parties_idle_stage_state_ck", db.IsCheckViolation, map[string]any{
			"status": "HIDDEN", "hidden_reason": "IDLE",
		}},
		{"CLOSED 必須有 close_reason 與 closed_at", "parties_closed_ck", db.IsCheckViolation, map[string]any{"status": "CLOSED"}},
		{"非 CLOSED 不能有 close_reason", "parties_closed_ck", db.IsCheckViolation, map[string]any{"close_reason": "ADMIN", "closed_at": now}},
		{"close_reason 不接受 EXPIRED", "parties_close_reason_ck", db.IsCheckViolation, merged(closed, map[string]any{"close_reason": "EXPIRED"})},
		{"revision 至少為 1", "parties_revision_ck", db.IsCheckViolation, map[string]any{"revision": 0}},
		{"BOSS 目標必須存在", "parties_target_raid_id_fk", db.IsForeignKeyViolation, map[string]any{"target_raid_id": newID()}},
		{"練功地圖必須存在", "parties_target_map_id_fk", db.IsForeignKeyViolation, map[string]any{
			"type": "TRAINING", "target_raid_id": nil, "target_map_id": 2002,
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
				return insertRow(tx, "party.parties", partyCols(newID(), tc.over))
			})
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期違反約束 %s，實際錯誤: %v", tc.constraint, err)
		})
	}
}

func TestPartySchema_AcceptsValidCombinations(t *testing.T) {
	pool := partyDB(t)
	cases := []struct {
		name  string
		over  map[string]any
		setup func(tx pgx.Tx) map[string]any
	}{
		{name: "一般公開即時隊伍"},
		{name: "一般公開預約隊伍", over: map[string]any{"timing": "SCHEDULED", "scheduled_at": now.Add(time.Hour)}},
		{name: "公會預約隊伍", setup: func(tx pgx.Tx) map[string]any {
			gid := mustGuild(t, tx, nil)
			return map[string]any{"scope": "GUILD", "guild_id": gid, "timing": "SCHEDULED", "scheduled_at": now}
		}},
		{name: "快速隊伍（只有密碼）", over: map[string]any{"kind": "QUICK", "requires_password": true, "password_ciphertext": []byte{1, 2}, "channel": "1234"}},
		{name: "BOSS 自訂目標名稱", over: map[string]any{"target_raid_id": nil, "target_custom_name": strings.Repeat("字", 64)}},
		{name: "練功隊伍", over: map[string]any{"type": "TRAINING", "target_raid_id": nil, "target_map_id": partyMapID}},
		{name: "閒置隱藏的隊伍", over: map[string]any{"status": "HIDDEN", "hidden_reason": "IDLE", "idle_stage": "FINAL_WARNED"}},
		{name: "已關閉的隊伍", over: map[string]any{"status": "CLOSED", "close_reason": "LEADER_EXPIRED", "closed_at": now}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
				over := tc.over
				if tc.setup != nil {
					over = tc.setup(tx)
				}
				return insertRow(tx, "party.parties", partyCols(newID(), over))
			})
			require.NoError(t, err)
		})
	}
}

func TestPartySchema_RejectsInvalidSlots(t *testing.T) {
	pool := partyDB(t)
	cases := []struct {
		name       string
		constraint string
		is         func(error, string) bool
		over       map[string]any
		order      int
	}{
		{"席位順序不能小於 1", "party_slots_order_ck", db.IsCheckViolation, nil, 0},
		{"每隊最多 6 格", "party_slots_order_ck", db.IsCheckViolation, nil, 7},
		{"最低等級至少 1", "party_slots_min_level_ck", db.IsCheckViolation, map[string]any{"min_level": 0}, 1},
		{"最低等級最多 200", "party_slots_min_level_ck", db.IsCheckViolation, map[string]any{"min_level": 201}, 1},
		{"最高等級至少 1", "party_slots_max_level_ck", db.IsCheckViolation, map[string]any{"max_level": 0}, 1},
		{"最高等級最多 200", "party_slots_max_level_ck", db.IsCheckViolation, map[string]any{"max_level": 201}, 1},
		{"最低等級不能高於最高等級", "party_slots_level_range_ck", db.IsCheckViolation, map[string]any{"min_level": 50, "max_level": 49}, 1},
		{"席位備註最多 500 字元", "party_slots_note_ck", db.IsCheckViolation, map[string]any{"note": strings.Repeat("字", 501)}, 1},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
				p := mustParty(t, tx, nil)
				return insertRow(tx, "party.party_slots", slotCols(newID(), p, tc.order, tc.over))
			})
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期違反約束 %s，實際錯誤: %v", tc.constraint, err)
		})
	}

	t.Run("同隊席位順序不能重複", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			p := mustParty(t, tx, nil)
			mustSlot(t, tx, p, 1)
			mustSlot(t, tx, p, 1)
			// 可延遲約束在 commit 才檢查；測試內明確要求立即檢查。
			return exec(tx, `SET CONSTRAINTS party.party_slots_party_order_uq IMMEDIATE`)
		})
		require.True(t, db.IsUniqueViolation(err, "party_slots_party_order_uq"), "實際錯誤: %v", err)
	})

	t.Run("兩隊可以有相同的席位順序，邊界等級合法", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			p1, p2 := mustParty(t, tx, nil), mustParty(t, tx, nil)
			mustSlot(t, tx, p1, 1)
			mustSlot(t, tx, p2, 1)
			return insertRow(tx, "party.party_slots", slotCols(newID(), p1, 6, map[string]any{
				"min_level": 1, "max_level": 1, "job_class_ids": []int16{112, 122},
			}))
		})
		require.NoError(t, err)
	})
}

func TestPartySchema_SlotOrderIsDeferrable(t *testing.T) {
	pool := partyDB(t)
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	require.NoError(t, err)
	p := mustParty(t, tx, nil)
	s1, s2 := mustSlot(t, tx, p, 1), mustSlot(t, tx, p, 2)
	require.NoError(t, tx.Commit(ctx))

	// 同一個交易內交換兩格順序：中途重複，commit 時才檢查，所以成功。
	tx, err = pool.Begin(ctx)
	require.NoError(t, err)
	mustExec(t, tx, `UPDATE party.party_slots SET slot_order = 2 WHERE id = $1`, s1)
	mustExec(t, tx, `UPDATE party.party_slots SET slot_order = 1 WHERE id = $1`, s2)
	require.NoError(t, tx.Commit(ctx))

	var o1 int
	require.NoError(t, pool.QueryRow(ctx, `SELECT slot_order FROM party.party_slots WHERE id = $1`, s1).Scan(&o1))
	require.Equal(t, 2, o1)

	// 交易結束時仍重複就會在 commit 失敗。
	tx, err = pool.Begin(ctx)
	require.NoError(t, err)
	mustExec(t, tx, `UPDATE party.party_slots SET slot_order = 2 WHERE id = $1`, s2)
	require.True(t, db.IsUniqueViolation(tx.Commit(ctx), "party_slots_party_order_uq"))
}

func TestPartySchema_RejectsInvalidMembers(t *testing.T) {
	pool := partyDB(t)
	cases := []struct {
		name       string
		constraint string
		is         func(error, string) bool
		over       map[string]any
		nilSlot    bool
		nilChar    bool
	}{
		{"role 只能是 LEADER 或 MEMBER", "party_members_role_ck", db.IsCheckViolation, map[string]any{"role": "OWNER"}, false, false},
		{"離隊原因不接受未定義的值", "party_members_leave_reason_ck", db.IsCheckViolation, map[string]any{"left_at": now, "leave_reason": "OTHER"}, false, false},
		{"有離隊時間就必須有離隊原因", "party_members_left_ck", db.IsCheckViolation, map[string]any{"left_at": now}, false, false},
		{"有離隊原因就必須有離隊時間", "party_members_left_ck", db.IsCheckViolation, map[string]any{"leave_reason": "LEFT"}, false, false},
		{"離隊時間不能早於加入時間", "party_members_left_at_ck", db.IsCheckViolation, map[string]any{
			"left_at": now.Add(-time.Hour), "leave_reason": "LEFT",
		}, false, false},
		{"隊長必須是真實角色", "party_members_leader_ck", db.IsCheckViolation, map[string]any{
			"role": "LEADER", "exclusive": false, "placeholder_label": "佔位",
		}, false, true},
		{"手動佔位必須有標籤", "party_members_placeholder_ck", db.IsCheckViolation, map[string]any{"exclusive": false}, false, true},
		{"手動佔位不能保留快速隊伍的密碼驗證", "party_members_quick_password_ck", db.IsCheckViolation, map[string]any{
			"exclusive": false, "placeholder_label": "預留", "quick_password_verified": true,
		}, false, true},
		{"已離隊的成員不能保留快速隊伍的密碼驗證", "party_members_quick_password_ck", db.IsCheckViolation, map[string]any{
			"left_at": now, "leave_reason": "LEFT", "quick_password_verified": true,
		}, false, false},
		{"角色成員不能有佔位標籤", "party_members_placeholder_ck", db.IsCheckViolation, map[string]any{"placeholder_label": "佔位"}, false, false},
		{"佔位標籤最多 20 字元", "party_members_placeholder_ck", db.IsCheckViolation, map[string]any{
			"exclusive": false, "placeholder_label": strings.Repeat("字", 21),
		}, false, true},
		{"手動佔位不佔用活動排他", "party_members_exclusive_ck", db.IsCheckViolation, map[string]any{"placeholder_label": "佔位"}, false, true},
		{"在隊的成員必須有席位", "party_members_slot_ck", db.IsCheckViolation, nil, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				p := mustParty(t, tx, nil)
				s := mustSlot(t, tx, p, 1)
				var slot, char any = s, f.memberChar
				if tc.nilSlot {
					slot = nil
				}
				if tc.nilChar {
					char = nil
				}
				return insertRow(tx, "party.party_members", memberCols(newID(), p, slot, char, tc.over))
			})
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期違反約束 %s，實際錯誤: %v", tc.constraint, err)
		})
	}

	t.Run("角色必須存在", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, _ fixture) error {
			p := mustParty(t, tx, nil)
			return insertRow(tx, "party.party_members", memberCols(newID(), p, mustSlot(t, tx, p, 1), newID(), nil))
		})
		require.True(t, db.IsForeignKeyViolation(err, "party_members_character_id_fk"), "實際錯誤: %v", err)
	})

	t.Run("席位必須屬於同一支隊伍", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p1, p2 := mustParty(t, tx, nil), mustParty(t, tx, nil)
			otherSlot := mustSlot(t, tx, p2, 1)
			return insertRow(tx, "party.party_members", memberCols(newID(), p1, otherSlot, f.memberChar, nil))
		})
		require.True(t, db.IsForeignKeyViolation(err, "party_members_slot_fk"), "實際錯誤: %v", err)
	})

	t.Run("手動佔位與已離隊的成員合法", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, mustSlot(t, tx, p, 1), nil, map[string]any{
				"exclusive": false, "placeholder_label": strings.Repeat("字", 20),
			})))
			return insertRow(tx, "party.party_members", memberCols(newID(), p, nil, f.memberChar, map[string]any{
				"left_at": now, "leave_reason": "KICKED",
			}))
		})
		require.NoError(t, err)
	})
}

func TestPartySchema_MemberUniquenessRules(t *testing.T) {
	pool := partyDB(t)

	t.Run("同一角色同時只能在一個佔用排他的隊伍", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p1, p2 := mustParty(t, tx, nil), mustParty(t, tx, nil)
			mustExec(t, tx, `INSERT INTO party.party_members (id, party_id, slot_id, character_id, role, exclusive, joined_at)
				VALUES ($1, $2, $3, $4, 'MEMBER', true, $5)`, newID(), p1, mustSlot(t, tx, p1, 1), f.memberChar, now)
			return insertRow(tx, "party.party_members", memberCols(newID(), p2, mustSlot(t, tx, p2, 1), f.memberChar, nil))
		})
		require.True(t, db.IsUniqueViolation(err, "party_members_exclusive_uq"), "實際錯誤: %v", err)
	})

	t.Run("不佔用排他的預約隊伍可以同時加入多個，離隊後可以再加入即時隊伍", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p1, p2, p3 := mustParty(t, tx, nil), mustParty(t, tx, nil), mustParty(t, tx, nil)
			off := map[string]any{"exclusive": false}
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p1, mustSlot(t, tx, p1, 1), f.memberChar, off)))
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p2, mustSlot(t, tx, p2, 1), f.memberChar, off)))
			left := map[string]any{"left_at": now, "leave_reason": "LEFT"}
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p3, nil, f.memberChar, left)))
			return insertRow(tx, "party.party_members", memberCols(newID(), p3, mustSlot(t, tx, p3, 1), f.memberChar, nil))
		})
		require.NoError(t, err)
	})

	t.Run("同一角色不能在同一隊佔兩格", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			off := map[string]any{"exclusive": false}
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, mustSlot(t, tx, p, 1), f.memberChar, off)))
			return insertRow(tx, "party.party_members", memberCols(newID(), p, mustSlot(t, tx, p, 2), f.memberChar, off))
		})
		require.True(t, db.IsUniqueViolation(err, "party_members_party_character_uq"), "實際錯誤: %v", err)
	})

	t.Run("每隊只能有一位在隊的隊長", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			c2 := mustCharacter(t, tx, f.member, "SECOND")
			lead := map[string]any{"role": "LEADER", "exclusive": false}
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, mustSlot(t, tx, p, 1), f.memberChar, lead)))
			return insertRow(tx, "party.party_members", memberCols(newID(), p, mustSlot(t, tx, p, 2), c2, lead))
		})
		require.True(t, db.IsUniqueViolation(err, "party_members_leader_uq"), "實際錯誤: %v", err)
	})

	t.Run("原隊長離隊後可以有新隊長", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			c2 := mustCharacter(t, tx, f.member, "SECOND")
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, nil, f.memberChar, map[string]any{
				"role": "LEADER", "exclusive": false, "left_at": now, "leave_reason": "GUILD_LEFT",
			})))
			return insertRow(tx, "party.party_members", memberCols(newID(), p, mustSlot(t, tx, p, 1), c2, map[string]any{
				"role": "LEADER", "exclusive": false,
			}))
		})
		require.NoError(t, err)
	})
}

func TestPartySchema_SlotOccupancyIsExclusiveAndDeferrable(t *testing.T) {
	pool := partyDB(t)
	ctx := context.Background()

	t.Run("一格同時只能有一位在隊成員", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			c2 := mustCharacter(t, tx, f.member, "SECOND")
			s := mustSlot(t, tx, p, 1)
			off := map[string]any{"exclusive": false}
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, s, f.memberChar, off)))
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, s, c2, off)))
			return exec(tx, `SET CONSTRAINTS party.party_members_slot_ex IMMEDIATE`)
		})
		require.True(t, db.IsExclusionViolation(err, "party_members_slot_ex"), "實際錯誤: %v", err)
	})

	t.Run("已離隊的成員不佔用席位", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			c2 := mustCharacter(t, tx, f.member, "SECOND")
			s := mustSlot(t, tx, p, 1)
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, s, f.memberChar, map[string]any{
				"exclusive": false, "left_at": now, "leave_reason": "KICKED",
			})))
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, s, c2, map[string]any{"exclusive": false})))
			return exec(tx, `SET CONSTRAINTS party.party_members_slot_ex IMMEDIATE`)
		})
		require.NoError(t, err)
	})

	t.Run("兩位成員在同一交易內交換席位，commit 時才檢查", func(t *testing.T) {
		tx, err := pool.Begin(ctx)
		require.NoError(t, err)
		p := mustParty(t, tx, nil)
		s1, s2 := mustSlot(t, tx, p, 1), mustSlot(t, tx, p, 2)
		c1, c2 := newID(), newID()
		mustExec(t, tx, insertCharacter, c1, fixtureMember(t, tx), "SWAPA", "甲", jobClassID, 100, false)
		mustExec(t, tx, insertCharacter, c2, fixtureMember(t, tx), "SWAPB", "乙", jobClassID, 100, false)
		off := map[string]any{"exclusive": false}
		m1, m2 := newID(), newID()
		require.NoError(t, insertRow(tx, "party.party_members", memberCols(m1, p, s1, c1, off)))
		require.NoError(t, insertRow(tx, "party.party_members", memberCols(m2, p, s2, c2, off)))
		require.NoError(t, tx.Commit(ctx))

		tx, err = pool.Begin(ctx)
		require.NoError(t, err)
		mustExec(t, tx, `UPDATE party.party_members SET slot_id = $1 WHERE id = $2`, s2, m1)
		mustExec(t, tx, `UPDATE party.party_members SET slot_id = $1 WHERE id = $2`, s1, m2)
		require.NoError(t, tx.Commit(ctx))

		var got uuid.UUID
		require.NoError(t, pool.QueryRow(ctx, `SELECT slot_id FROM party.party_members WHERE id = $1`, m1).Scan(&got))
		require.Equal(t, s2, got)

		// 交易結束時兩人仍佔同一格，commit 失敗。
		tx, err = pool.Begin(ctx)
		require.NoError(t, err)
		mustExec(t, tx, `UPDATE party.party_members SET slot_id = $1 WHERE id = $2`, s2, m2)
		require.True(t, db.IsExclusionViolation(tx.Commit(ctx), "party_members_slot_ex"))
	})
}

// fixtureMember 建立一個專屬於該交易的會員帳號並回傳 ID（用於需要 commit 的測試）。
func fixtureMember(t *testing.T, tx pgx.Tx) uuid.UUID {
	t.Helper()
	id := newID()
	mustExec(t, tx, `INSERT INTO identity.accounts (id, kind, pin_hash, created_at) VALUES ($1, 'MEMBER', 'h', $2)`, id, now)
	return id
}

func TestPartySchema_RejectsInvalidApplications(t *testing.T) {
	pool := partyDB(t)
	cases := []struct {
		name       string
		constraint string
		is         func(error, string) bool
		over       map[string]any
	}{
		{"status 只能是四種狀態", "party_applications_status_ck", db.IsCheckViolation, map[string]any{"status": "OPEN", "decided_at": now}},
		{"待審申請沒有審核時間", "party_applications_pending_ck", db.IsCheckViolation, map[string]any{"decided_at": now}},
		{"已決定的申請必須有審核時間", "party_applications_pending_ck", db.IsCheckViolation, map[string]any{"status": "REJECTED"}},
		{"取消的申請必須有取消原因", "party_applications_cancel_ck", db.IsCheckViolation, map[string]any{"status": "CANCELLED", "decided_at": now}},
		{"非取消的申請不能有取消原因", "party_applications_cancel_ck", db.IsCheckViolation, map[string]any{"cancel_reason": "APPLICANT"}},
		{"取消原因不接受未定義的值", "party_applications_cancel_reason_ck", db.IsCheckViolation, map[string]any{
			"status": "CANCELLED", "decided_at": now, "cancel_reason": "OTHER",
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
				p := mustParty(t, tx, nil)
				return insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.memberChar, tc.over))
			})
			require.Error(t, err)
			require.True(t, tc.is(err, tc.constraint), "預期違反約束 %s，實際錯誤: %v", tc.constraint, err)
		})
	}

	t.Run("同隊同角色只能有一筆待審申請，處理完可以再申請", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.memberChar, nil)))
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.guestChar, nil)))
			return insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.memberChar, nil))
		})
		require.True(t, db.IsUniqueViolation(err, "party_applications_pending_uq"), "實際錯誤: %v", err)

		err = inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.memberChar, map[string]any{
				"status": "REJECTED", "decided_at": now, "decided_by": f.guestChar,
			})))
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.memberChar, map[string]any{
				"status": "CANCELLED", "decided_at": now, "cancel_reason": "APPLICANT",
			})))
			return insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.memberChar, nil))
		})
		require.NoError(t, err)
	})

	t.Run("偏好席位必須屬於同一支隊伍", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p1, p2 := mustParty(t, tx, nil), mustParty(t, tx, nil)
			return insertRow(tx, "party.party_applications", applicationCols(newID(), p1, f.memberChar, map[string]any{
				"preferred_slot_id": mustSlot(t, tx, p2, 1),
			}))
		})
		require.True(t, db.IsForeignKeyViolation(err, "party_applications_preferred_slot_fk"), "實際錯誤: %v", err)
	})
}

func TestPartySchema_VisitorsAndPasswordGrants(t *testing.T) {
	pool := partyDB(t)

	t.Run("同一角色在同一隊只有一筆 visitor", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, map[string]any{"kind": "QUICK"})
			mustExec(t, tx, `INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at) VALUES ($1, $2, false, $3)`, p, f.memberChar, now)
			return exec(tx, `INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at) VALUES ($1, $2, true, $3)`, p, f.memberChar, now)
		})
		require.True(t, db.IsUniqueViolation(err, "party_visitors_pk"), "實際錯誤: %v", err)
	})

	t.Run("看房者的聊天起點可以為空或非負，負數被約束擋下", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, map[string]any{"kind": "QUICK"})
			mustExec(t, tx, `INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at, chat_after_id) VALUES ($1, $2, false, $3, NULL)`, p, f.memberChar, now)
			mustExec(t, tx, `INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at, chat_after_id) VALUES ($1, $2, false, $3, 0)`, p, f.guestChar, now)
			return exec(tx, `UPDATE party.party_visitors SET chat_after_id = -1 WHERE party_id = $1 AND character_id = $2`, p, f.memberChar)
		})
		require.True(t, db.IsCheckViolation(err, "party_visitors_chat_after_id_ck"), "實際錯誤: %v", err)
	})

	t.Run("密碼檢視授權的到期時間必須晚於授權時間", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			return exec(tx, `INSERT INTO party.party_password_grants (party_id, account_id, granted_at, expires_at) VALUES ($1, $2, $3, $3)`, p, f.member, now)
		})
		require.True(t, db.IsCheckViolation(err, "party_password_grants_expiry_ck"), "實際錯誤: %v", err)
	})

	t.Run("同一帳號對同一隊只有一筆授權", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			mustExec(t, tx, `INSERT INTO party.party_password_grants (party_id, account_id, granted_at, expires_at) VALUES ($1, $2, $3, $4)`, p, f.member, now, now.Add(time.Hour))
			return exec(tx, `INSERT INTO party.party_password_grants (party_id, account_id, granted_at, expires_at) VALUES ($1, $2, $3, $4)`, p, f.member, now, now.Add(time.Hour))
		})
		require.True(t, db.IsUniqueViolation(err, "party_password_grants_pk"), "實際錯誤: %v", err)
	})
}

func TestPartySchema_ForeignKeyCascades(t *testing.T) {
	pool := partyDB(t)
	ctx := context.Background()
	count := func(t *testing.T, tx pgx.Tx, sql string, args ...any) int {
		t.Helper()
		var n int
		require.NoError(t, tx.QueryRow(ctx, sql, args...).Scan(&n))
		return n
	}

	t.Run("刪除角色時連帶刪除成員、申請與 visitor，審核者設為空", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, mustSlot(t, tx, p, 1), f.guestChar, nil)))
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.guestChar, nil)))
			mustExec(t, tx, `INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at) VALUES ($1, $2, false, $3)`, p, f.guestChar, now)
			decided := newID()
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(decided, p, f.memberChar, map[string]any{
				"status": "REJECTED", "decided_at": now, "decided_by": f.guestChar,
			})))

			mustExec(t, tx, `DELETE FROM identity.characters WHERE id = $1`, f.guestChar)

			require.Zero(t, count(t, tx, `SELECT count(*) FROM party.party_members WHERE character_id = $1`, f.guestChar))
			require.Zero(t, count(t, tx, `SELECT count(*) FROM party.party_applications WHERE character_id = $1`, f.guestChar))
			require.Zero(t, count(t, tx, `SELECT count(*) FROM party.party_visitors WHERE character_id = $1`, f.guestChar))
			require.Equal(t, 1, count(t, tx, `SELECT count(*) FROM party.party_applications WHERE id = $1 AND decided_by IS NULL`, decided))
			return nil
		})
		require.NoError(t, err)
	})

	t.Run("刪除席位時歷史成員與偏好席位的席位設為空，隊伍欄位不變", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			s := mustSlot(t, tx, p, 1)
			m, a := newID(), newID()
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(m, p, s, f.memberChar, map[string]any{
				"left_at": now, "leave_reason": "REMOVED_BY_EDIT",
			})))
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(a, p, f.guestChar, map[string]any{"preferred_slot_id": s})))

			mustExec(t, tx, `DELETE FROM party.party_slots WHERE id = $1`, s)

			require.Equal(t, 1, count(t, tx, `SELECT count(*) FROM party.party_members WHERE id = $1 AND slot_id IS NULL AND party_id = $2`, m, p))
			require.Equal(t, 1, count(t, tx, `SELECT count(*) FROM party.party_applications WHERE id = $1 AND preferred_slot_id IS NULL AND party_id = $2`, a, p))
			return nil
		})
		require.NoError(t, err)
	})

	t.Run("刪除隊伍時連帶刪除席位、成員、申請、visitor 與授權；刪除帳號時刪除授權", func(t *testing.T) {
		err := inTx(t, pool, func(tx pgx.Tx, f fixture) error {
			p := mustParty(t, tx, nil)
			s := mustSlot(t, tx, p, 1)
			require.NoError(t, insertRow(tx, "party.party_members", memberCols(newID(), p, s, f.memberChar, nil)))
			require.NoError(t, insertRow(tx, "party.party_applications", applicationCols(newID(), p, f.guestChar, nil)))
			mustExec(t, tx, `INSERT INTO party.party_visitors (party_id, character_id, password_verified, entered_at) VALUES ($1, $2, false, $3)`, p, f.guestChar, now)
			mustExec(t, tx, `INSERT INTO party.party_password_grants (party_id, account_id, granted_at, expires_at) VALUES ($1, $2, $3, $4)`, p, f.guest, now, now.Add(time.Hour))

			mustExec(t, tx, `DELETE FROM identity.accounts WHERE id = $1`, f.guest)
			require.Zero(t, count(t, tx, `SELECT count(*) FROM party.party_password_grants WHERE party_id = $1`, p))

			mustExec(t, tx, `DELETE FROM party.parties WHERE id = $1`, p)
			for _, tbl := range []string{"party_slots", "party_members", "party_applications", "party_visitors"} {
				require.Zero(t, count(t, tx, `SELECT count(*) FROM party.`+tbl+` WHERE party_id = $1`, p), tbl)
			}
			return nil
		})
		require.NoError(t, err)
	})
}

func TestPartySchema_CascadeForeignKeysHaveIndexes(t *testing.T) {
	pool := partyDB(t)
	// 凡是 ON DELETE CASCADE 或 SET NULL 的外鍵欄位都要有以該欄位開頭的索引，避免刪除父資料時全表掃描。
	rows, err := pool.Query(context.Background(), `
		SELECT c.conrelid::regclass::text, c.conname
		FROM pg_constraint c
		JOIN pg_namespace n ON n.oid = c.connamespace
		WHERE n.nspname = 'party' AND c.contype = 'f' AND c.confdeltype IN ('c', 'n')
		  AND NOT EXISTS (
			SELECT 1 FROM pg_index i
			WHERE i.indrelid = c.conrelid AND i.indisvalid
			  AND (i.indkey::int2[])[0] = c.conkey[1]
		  )
		ORDER BY 1, 2`)
	require.NoError(t, err)
	defer rows.Close()
	var missing []string
	for rows.Next() {
		var tbl, name string
		require.NoError(t, rows.Scan(&tbl, &name))
		missing = append(missing, tbl+"."+name)
	}
	require.NoError(t, rows.Err())
	require.Empty(t, missing, "這些外鍵沒有以其第一個欄位開頭的索引")
}
