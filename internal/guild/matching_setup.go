// 用途：公會配對前的 BOSS 設定、角色偏好、每週參與確認與配對候選查詢用例。
// 所有寫入交易皆依全域鎖順序（帳號 → 角色 → 公會 → 公會成員）取鎖並於交易內重新授權。

package guild

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// BossConfig 是單一公會 BOSS 設定的查詢與更新結果。
type BossConfig struct {
	RaidTargetID   uuid.UUID            `json:"raid_target_id"`
	RaidTargetName string               `json:"raid_target_name"`
	MaxMembers     int16                `json:"max_members"`
	MinLevel       int16                `json:"min_level"`
	JobSlots       []domain.JobSlotRule `json:"job_slots"`
	Enabled        bool                 `json:"enabled"`
	UpdatedAt      time.Time            `json:"updated_at"`
}

// CharacterPreference 是單一啟用中角色的配對偏好與本週期確認狀態。
type CharacterPreference struct {
	CharacterID       uuid.UUID   `json:"character_id"`
	CharacterName     string      `json:"character_name"`
	CharacterCode     *string     `json:"character_code"`
	JobClassID        int16       `json:"job_class_id"`
	Level             int16       `json:"level"`
	BossIDs           []uuid.UUID `json:"boss_ids"`
	TimeSlots         []int       `json:"time_slots"`
	AutoSchedule      bool        `json:"auto_schedule"`
	ConfirmedThisWeek bool        `json:"confirmed_this_week"`
	UpdatedAt         time.Time   `json:"updated_at"`
}

// MyPreferencesResult 回傳目標配對週期起訖時間及本人在此公會的啟用角色偏好清單。
type MyPreferencesResult struct {
	CycleStart time.Time             `json:"cycle_start"`
	CycleEnd   time.Time             `json:"cycle_end"`
	Items      []CharacterPreference `json:"items"`
	NextCursor *string               `json:"next_cursor"`
}

// MatchCandidate 是幹部檢視的單一配對候選角色設定。
type MatchCandidate struct {
	AccountID         uuid.UUID   `json:"account_id"`
	MemberRole        domain.Role `json:"member_role"`
	CharacterID       uuid.UUID   `json:"character_id"`
	CharacterName     string      `json:"character_name"`
	CharacterCode     *string     `json:"character_code"`
	JobClassID        int16       `json:"job_class_id"`
	Level             int16       `json:"level"`
	BossIDs           []uuid.UUID `json:"boss_ids"`
	TimeSlots         []int       `json:"time_slots"`
	AutoSchedule      bool        `json:"auto_schedule"`
	ConfirmedThisWeek bool        `json:"confirmed_this_week"`
	UpdatedAt         time.Time   `json:"updated_at"`
}

// MatchCandidatesResult 回傳目標配對週期及符合篩選的公會成員角色偏好總覽。
type MatchCandidatesResult struct {
	CycleStart time.Time        `json:"cycle_start"`
	CycleEnd   time.Time        `json:"cycle_end"`
	Items      []MatchCandidate `json:"items"`
	NextCursor *string          `json:"next_cursor"`
}

// BossConfigList 在沒有啟用 BOSS 時仍會回傳全公會共用的綁定要求。
type BossConfigList struct {
	Items          []BossConfig `json:"items"`
	RequireDiscord bool         `json:"require_discord"`
	NextCursor     *string      `json:"next_cursor"`
}

// ListBossConfigs 查詢公會已儲存的 BOSS 設定，開放現任公會成員讀取。
func (m *Module) ListBossConfigs(ctx context.Context, p principal.Principal, guildID uuid.UUID) (BossConfigList, error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return BossConfigList{}, err
	}
	var out BossConfigList
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildMember(actorOf(p), role); err != nil {
			return err
		}
		required, err := q.GetGuildDiscordRequirement(ctx, guildID)
		if err != nil {
			return fmt.Errorf("guild: 查詢公會配對綁定要求失敗: %w", err)
		}
		items, err := readGuildBossConfigs(ctx, q, guildID, false)
		if err != nil {
			return err
		}
		out = BossConfigList{Items: items, RequireDiscord: required}
		return nil
	})
	if err != nil {
		return BossConfigList{}, err
	}
	return out, nil
}

// ReplaceBossConfigs 整份取代公會的 BOSS 設定，僅限會長與幹部操作。
func (m *Module) ReplaceBossConfigs(ctx context.Context, p principal.Principal, guildID uuid.UUID, inputs []domain.BossConfigInput, requireDiscord opt.Optional[bool]) (BossConfigList, error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return BossConfigList{}, err
	}
	if requireDiscord.IsNull() {
		return BossConfigList{}, domain.ErrInvalid
	}
	var out BossConfigList
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		guild, fresh, err := m.lockGuild(ctx, tx, p, guildID)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		role, err := lockCallerRole(ctx, q, guildID, fresh.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildOfficer(actorOf(fresh), role); err != nil {
			return err
		}

		bossIDs, err := q.ListEnabledCatalogBossIDs(ctx)
		if err != nil {
			return fmt.Errorf("guild: 查詢啟用 BOSS 目標失敗: %w", err)
		}
		validBosses := make(map[uuid.UUID]bool, len(bossIDs))
		for _, id := range bossIDs {
			validBosses[id] = true
		}

		validJobs, err := knownJobClasses(ctx, q)
		if err != nil {
			return err
		}

		validated, err := domain.ValidateBossConfigs(inputs, validBosses, validJobs)
		if err != nil {
			return err
		}

		now := m.clock.Now().UTC()
		if value, set := requireDiscord.Value(); set && value != guild.RequireDiscord {
			if err := q.UpdateGuildDiscordRequirement(ctx, sqlcgen.UpdateGuildDiscordRequirementParams{
				GuildID: guildID, RequireDiscord: value, UpdatedAt: now,
			}); err != nil {
				return fmt.Errorf("guild: 更新公會配對綁定要求失敗: %w", err)
			}
			guild.RequireDiscord = value
		}
		if err := q.DeleteGuildBossConfigs(ctx, guildID); err != nil {
			return fmt.Errorf("guild: 清除舊公會 BOSS 設定失敗: %w", err)
		}
		for _, cfg := range validated {
			rawSlots, err := json.Marshal(cfg.JobSlots)
			if err != nil {
				return fmt.Errorf("guild: 序列化職業需求失敗: %w", err)
			}
			if err := q.InsertGuildBossConfig(ctx, sqlcgen.InsertGuildBossConfigParams{
				GuildID:      guildID,
				RaidTargetID: cfg.RaidTargetID,
				MaxMembers:   cfg.MaxMembers,
				MinLevel:     cfg.MinLevel,
				JobSlots:     rawSlots,
				Enabled:      cfg.Enabled,
				UpdatedAt:    now,
			}); err != nil {
				return fmt.Errorf("guild: 寫入公會 BOSS 設定失敗: %w", err)
			}
		}

		items, err := readGuildBossConfigs(ctx, q, guildID, false)
		if err != nil {
			return err
		}
		out = BossConfigList{Items: items, RequireDiscord: guild.RequireDiscord}
		return nil
	})
	if err != nil {
		return BossConfigList{}, err
	}
	return out, nil
}

// GetMyPreferences 查詢目前帳號在指定公會的啟用角色偏好與下一個配對週期確認狀態。
func (m *Module) GetMyPreferences(ctx context.Context, p principal.Principal, guildID uuid.UUID) (MyPreferencesResult, error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return MyPreferencesResult{}, err
	}
	var out MyPreferencesResult
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildMember(actorOf(p), role); err != nil {
			return err
		}
		cycle := gamecalendar.NextCycle(m.clock.Now())
		items, err := readAccountGuildPreferences(ctx, q, guildID, p.AccountID, cycle.Start)
		if err != nil {
			return err
		}
		out = MyPreferencesResult{
			CycleStart: cycle.Start,
			CycleEnd:   cycle.DisplayEnd(),
			Items:      items,
		}
		return nil
	})
	if err != nil {
		return MyPreferencesResult{}, err
	}
	return out, nil
}

// ReplaceMyPreferences 整份取代本帳號在公會內所有角色的偏好設定與本週期參與確認。
func (m *Module) ReplaceMyPreferences(ctx context.Context, p principal.Principal, guildID uuid.UUID, inputs []domain.PreferenceInput) (MyPreferencesResult, error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return MyPreferencesResult{}, err
	}
	charIDSet := make(map[uuid.UUID]struct{}, len(inputs))
	charIDs := make([]uuid.UUID, 0, len(inputs))
	for _, in := range inputs {
		if in.CharacterID == uuid.Nil {
			continue
		}
		if _, exists := charIDSet[in.CharacterID]; !exists {
			charIDSet[in.CharacterID] = struct{}{}
			charIDs = append(charIDs, in.CharacterID)
		}
	}
	slices.SortFunc(charIDs, func(a, b uuid.UUID) int { return bytes.Compare(a[:], b[:]) })

	var out MyPreferencesResult
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = MyPreferencesResult{}
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		if err := domain.RequireMemberAccount(actorOf(fresh)); err != nil {
			return err
		}

		q := sqlcgen.New(tx)
		ownedActiveIDs, err := q.ListAccountActiveCharacterIDs(ctx, fresh.AccountID)
		if err != nil {
			return fmt.Errorf("guild: 查詢帳號啟用角色失敗: %w", err)
		}
		ownedActiveSet := make(map[uuid.UUID]bool, len(ownedActiveIDs))
		for _, id := range ownedActiveIDs {
			ownedActiveSet[id] = true
		}
		lockIDs := make([]uuid.UUID, 0, len(charIDs))
		for _, id := range charIDs {
			if ownedActiveSet[id] {
				lockIDs = append(lockIDs, id)
			}
		}

		ownedActiveChars := make(map[uuid.UUID]bool, len(lockIDs))
		if len(lockIDs) > 0 {
			lockedChars, err := m.identity.LockCharacters(ctx, tx, lockIDs)
			if err != nil {
				return err
			}
			for _, ch := range lockedChars {
				if ch.AccountID == fresh.AccountID && ch.IsActive {
					ownedActiveChars[ch.ID] = true
				}
			}
		}

		if _, err := q.GetActiveGuildForShare(ctx, guildID); db.IsNoRows(err) {
			return domain.ErrNotFound
		} else if err != nil {
			return fmt.Errorf("guild: 鎖定公會失敗: %w", err)
		}

		roles, err := lockMemberRoles(ctx, q, guildID, fresh.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildMember(actorOf(fresh), roles[fresh.AccountID]); err != nil {
			return err
		}

		enabledRows, err := q.ListEnabledGuildBossIDs(ctx, guildID)
		if err != nil {
			return fmt.Errorf("guild: 查詢公會啟用 BOSS 失敗: %w", err)
		}
		enabledBosses := make(map[uuid.UUID]bool, len(enabledRows))
		for _, id := range enabledRows {
			enabledBosses[id] = true
		}

		now := m.clock.Now().UTC()
		cycle := gamecalendar.NextCycle(now)
		prevRows, err := q.ListAccountGuildPreferences(ctx, sqlcgen.ListAccountGuildPreferencesParams{
			CycleStart: cycle.Start, GuildID: guildID, AccountID: fresh.AccountID,
		})
		if err != nil {
			return fmt.Errorf("guild: 讀取既有角色偏好失敗: %w", err)
		}
		existing := make(map[uuid.UUID]domain.ExistingPreference, len(prevRows))
		for _, r := range prevRows {
			existing[r.CharacterID] = domain.ExistingPreference{
				AutoSchedule:      r.AutoSchedule,
				ConfirmedThisWeek: r.ConfirmedThisWeek,
			}
		}

		normalized, err := domain.NormalizePreferences(inputs, ownedActiveChars, enabledBosses, existing)
		if err != nil {
			return err
		}

		if err := q.DeleteAccountGuildPreferences(ctx, sqlcgen.DeleteAccountGuildPreferencesParams{
			GuildID: guildID, AccountID: fresh.AccountID,
		}); err != nil {
			return fmt.Errorf("guild: 清除舊角色偏好失敗: %w", err)
		}
		if err := q.DeleteAccountGuildCycleParticipations(ctx, sqlcgen.DeleteAccountGuildCycleParticipationsParams{
			GuildID: guildID, CycleStart: cycle.Start, AccountID: fresh.AccountID,
		}); err != nil {
			return fmt.Errorf("guild: 清除本週期確認失敗: %w", err)
		}

		for _, pref := range normalized {
			if err := q.InsertGuildMemberPreference(ctx, sqlcgen.InsertGuildMemberPreferenceParams{
				GuildID:      guildID,
				CharacterID:  pref.CharacterID,
				BossIds:      pref.BossIDs,
				TimeSlots:    pref.TimeSlotsBits,
				AutoSchedule: pref.AutoSchedule,
				UpdatedAt:    now,
			}); err != nil {
				return fmt.Errorf("guild: 寫入角色偏好失敗: %w", err)
			}
			if pref.ConfirmedThisWeek {
				if err := q.InsertGuildWeeklyParticipation(ctx, sqlcgen.InsertGuildWeeklyParticipationParams{
					GuildID:     guildID,
					CharacterID: pref.CharacterID,
					CycleStart:  cycle.Start,
					ConfirmedAt: now,
				}); err != nil {
					return fmt.Errorf("guild: 寫入每週配對確認失敗: %w", err)
				}
			}
		}

		items, err := readAccountGuildPreferences(ctx, q, guildID, fresh.AccountID, cycle.Start)
		if err != nil {
			return err
		}
		out = MyPreferencesResult{
			CycleStart: cycle.Start,
			CycleEnd:   cycle.DisplayEnd(),
			Items:      items,
		}
		return nil
	})
	if err != nil {
		return MyPreferencesResult{}, err
	}
	return out, nil
}

// ListMatchCandidates 查詢公會成員已設定配對偏好的啟用中角色總覽，限會長與幹部查看。
func (m *Module) ListMatchCandidates(ctx context.Context, p principal.Principal, guildID uuid.UUID, bossID *uuid.UUID) (MatchCandidatesResult, error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return MatchCandidatesResult{}, err
	}
	var out MatchCandidatesResult
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildOfficer(actorOf(p), role); err != nil {
			return err
		}
		cycle := gamecalendar.NextCycle(m.clock.Now())
		rows, err := q.ListGuildMatchCandidates(ctx, sqlcgen.ListGuildMatchCandidatesParams{
			CycleStart: cycle.Start, GuildID: guildID, BossID: bossID,
		})
		if err != nil {
			return fmt.Errorf("guild: 查詢配對候選名單失敗: %w", err)
		}
		items := make([]MatchCandidate, 0, len(rows))
		for _, r := range rows {
			slots, bossIDs, err := decodePreferenceFields(r.CharacterID, r.TimeSlots, r.BossIds)
			if err != nil {
				return err
			}
			items = append(items, MatchCandidate{
				AccountID:         r.AccountID,
				MemberRole:        domain.Role(r.MemberRole),
				CharacterID:       r.CharacterID,
				CharacterName:     r.CharacterName,
				CharacterCode:     r.CharacterCode,
				JobClassID:        r.JobClassID,
				Level:             r.Level,
				BossIDs:           bossIDs,
				TimeSlots:         slots,
				AutoSchedule:      r.AutoSchedule,
				ConfirmedThisWeek: r.ConfirmedThisWeek,
				UpdatedAt:         r.UpdatedAt.UTC(),
			})
		}
		out = MatchCandidatesResult{
			CycleStart: cycle.Start,
			CycleEnd:   cycle.DisplayEnd(),
			Items:      items,
		}
		return nil
	})
	if err != nil {
		return MatchCandidatesResult{}, err
	}
	return out, nil
}

func knownJobClasses(ctx context.Context, q *sqlcgen.Queries) (map[int16]bool, error) {
	jobIDs, err := q.ListCatalogJobClassIDs(ctx)
	if err != nil {
		return nil, fmt.Errorf("guild: 查詢職業清單失敗: %w", err)
	}
	validJobs := make(map[int16]bool, len(jobIDs))
	for _, id := range jobIDs {
		validJobs[id] = true
	}
	return validJobs, nil
}

// readGuildBossConfigs 保留公會儲存的開關。配對只採用公會與目錄皆啟用的 BOSS，名稱也取自同一份查詢快照。
func readGuildBossConfigs(ctx context.Context, q *sqlcgen.Queries, guildID uuid.UUID, enabledOnly bool) ([]BossConfig, error) {
	rows, err := q.ListGuildBossConfigs(ctx, guildID)
	if err != nil {
		return nil, fmt.Errorf("guild: 查詢公會 BOSS 設定失敗: %w", err)
	}
	items := make([]BossConfig, 0, len(rows))
	for _, r := range rows {
		if enabledOnly && (!r.Enabled || !r.CatalogEnabled) {
			continue
		}
		var slots []domain.JobSlotRule
		if err := json.Unmarshal(r.JobSlots, &slots); err != nil {
			return nil, fmt.Errorf("guild: 解析 BOSS %s 的職業需求失敗: %w", r.RaidTargetID, err)
		}
		if slots == nil {
			slots = []domain.JobSlotRule{}
		}
		items = append(items, BossConfig{
			RaidTargetID:   r.RaidTargetID,
			RaidTargetName: r.RaidTargetName,
			MaxMembers:     r.MaxMembers,
			MinLevel:       r.MinLevel,
			JobSlots:       slots,
			Enabled:        r.Enabled,
			UpdatedAt:      r.UpdatedAt.UTC(),
		})
	}
	return items, nil
}

func readAccountGuildPreferences(ctx context.Context, q *sqlcgen.Queries, guildID, accountID uuid.UUID, cycleStart time.Time) ([]CharacterPreference, error) {
	rows, err := q.ListAccountGuildPreferences(ctx, sqlcgen.ListAccountGuildPreferencesParams{
		CycleStart: cycleStart, GuildID: guildID, AccountID: accountID,
	})
	if err != nil {
		return nil, fmt.Errorf("guild: 查詢角色配對偏好失敗: %w", err)
	}
	items := make([]CharacterPreference, 0, len(rows))
	for _, r := range rows {
		slots, bossIDs, err := decodePreferenceFields(r.CharacterID, r.TimeSlots, r.BossIds)
		if err != nil {
			return nil, err
		}
		items = append(items, CharacterPreference{
			CharacterID:       r.CharacterID,
			CharacterName:     r.CharacterName,
			CharacterCode:     r.CharacterCode,
			JobClassID:        r.JobClassID,
			Level:             r.Level,
			BossIDs:           bossIDs,
			TimeSlots:         slots,
			AutoSchedule:      r.AutoSchedule,
			ConfirmedThisWeek: r.ConfirmedThisWeek,
			UpdatedAt:         r.UpdatedAt.UTC(),
		})
	}
	return items, nil
}

func decodePreferenceFields(charID uuid.UUID, rawBits string, rawBossIDs []uuid.UUID) ([]int, []uuid.UUID, error) {
	slots, ok := gamecalendar.DecodeBitString(rawBits)
	if !ok {
		return nil, nil, fmt.Errorf("guild: 角色 %s 的時段格式異常", charID)
	}
	bossIDs := rawBossIDs
	if bossIDs == nil {
		bossIDs = []uuid.UUID{}
	}
	return slots, bossIDs, nil
}
