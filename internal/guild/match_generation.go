// 用途：確認幹部送出的草案，或直接生成每週配對，將隊伍、紀錄及即時通知一起提交。

package guild

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// GenerateRun 重讀指定草案。相同版本的並行確認只有第一筆能切換狀態及建立隊伍。
func (m *Module) GenerateRun(ctx context.Context, p principal.Principal, guildID, runID uuid.UUID, revision int32, overrides []domain.PartyOverride) (MatchResult, error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return MatchResult{}, err
	}
	if revision <= 0 {
		return MatchResult{}, domain.ErrInvalid
	}
	var out MatchResult
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		keys, err := draftKeys(ctx, q, guildID, runID, p.AccountID, overrides)
		if err != nil {
			return err
		}
		fresh, err := m.identity.LockSessionWithAccounts(ctx, tx, p, keys.accounts)
		if err != nil {
			return err
		}
		chars, err := m.identity.LockCharacters(ctx, tx, keys.characters)
		if err != nil {
			return err
		}
		g, err := q.GetGuildForUpdate(ctx, guildID)
		if db.IsNoRows(err) || (err == nil && !g.IsActive) {
			return domain.ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("guild: 鎖定配對公會失敗: %w", err)
		}
		keys.accounts = append(keys.accounts, fresh.AccountID)
		roster, roles, err := m.matchRoster(ctx, tx, guildID, keys, chars, g.RequireDiscord)
		if err != nil {
			return err
		}
		if err := domain.RequireGuildOfficer(actorOf(fresh), roles[fresh.AccountID]); err != nil {
			return err
		}
		row, err := q.GetMatchRunForUpdate(ctx, sqlcgen.GetMatchRunForUpdateParams{GuildID: guildID, RunID: runID})
		if db.IsNoRows(err) {
			return ErrMatchRunNotFound
		}
		if err != nil {
			return fmt.Errorf("guild: 讀取待確認草案失敗: %w", err)
		}
		if domain.MatchStatus(row.Status) != domain.MatchDraft || row.Revision != revision {
			return ErrMatchRunChanged
		}
		cycle := gamecalendar.CurrentCycle(row.CycleStart)
		plan, err := decodeMatchPlan(row.Plan)
		if err != nil {
			return err
		}
		targets, err := readMatchTargets(ctx, q, guildID)
		if err != nil {
			return err
		}
		// 只讀一次，避免已生成的前一隊把同一份手動名單中的後續隊伍排除。
		assigned, err := m.parties.ListGuildBossAssignments(ctx, tx, guildID, cycle)
		if err != nil {
			return err
		}
		// 讀取佔席可能等待其他交易。場次篩選與建隊共用同一時點，並容許主機時鐘稍有落差。
		now := m.clock.Now().UTC()
		if now.Before(row.CreatedAt) {
			now = row.CreatedAt.UTC()
		}
		if !now.Before(cycle.End) || cycle.Start.After(gamecalendar.NextCycle(now).Start) {
			return ErrMatchRunChanged
		}
		teams, err := domain.ConfirmMatchPlan(plan.Parties, overrides, domain.ConfirmationFacts{
			Characters: roster, EnabledBosses: targets.enabled, AssignedCharacterIDs: assigned, RequireDiscord: g.RequireDiscord, FirstSlot: cycle.FirstFutureSlot(now),
		})
		if err != nil {
			return err
		}
		// 換人後原本未入選的角色可能已經入隊，歷史只留下最終名單。
		match := plannedMatch{plan: domain.Plan{Parties: teams}, roster: roster, names: targets.names}
		final, err := finishDraft(ctx, q, row, match.plan, now)
		if err != nil {
			return err
		}
		ids, err := m.createMatchedParties(ctx, tx, final, cycle, match, g.RequireDiscord)
		if err != nil {
			return err
		}
		out = matchResult(cycle, final, match.plan, ids)
		return nil
	})
	if err != nil {
		return MatchResult{}, err
	}
	return out, nil
}

func finishDraft(ctx context.Context, q *sqlcgen.Queries, row sqlcgen.GuildGuildMatchRun, plan domain.Plan, now time.Time) (sqlcgen.GuildGuildMatchRun, error) {
	raw, err := json.Marshal(plan)
	if err != nil {
		return sqlcgen.GuildGuildMatchRun{}, fmt.Errorf("guild: 序列化配對計畫失敗: %w", err)
	}
	change := sqlcgen.FinishMatchDraftParams{GuildID: row.GuildID, RunID: row.ID, Revision: row.Revision, Status: string(domain.MatchCancelled), Plan: raw}
	if len(plan.Parties) > 0 {
		change.Status = string(domain.MatchGenerated)
		change.GeneratedAt = &now
	}
	final, err := q.FinishMatchDraft(ctx, change)
	if db.IsNoRows(err) {
		return sqlcgen.GuildGuildMatchRun{}, ErrMatchRunChanged
	}
	if err != nil {
		return sqlcgen.GuildGuildMatchRun{}, fmt.Errorf("guild: 完成配對草案失敗: %w", err)
	}
	return final, nil
}

// 排程只處理原時點的目標週期。公會正在異動時交給排程器重試，不宣告該公會已完成。
func (m *Module) runScheduledMatch(ctx context.Context, guildID uuid.UUID, cycle gamecalendar.Cycle) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		rows, err := q.ListWeeklyMatchKeys(ctx, guildID)
		if err != nil {
			return fmt.Errorf("guild: 預讀每週配對成員失敗: %w", err)
		}
		var keys matchKeys
		for _, r := range rows {
			keys.add(r.CharacterID, r.AccountID)
		}
		if err := m.identity.LockAccounts(ctx, tx, keys.accounts); err != nil {
			return err
		}
		chars, err := m.identity.LockCharacters(ctx, tx, keys.characters)
		if err != nil {
			return err
		}
		discord, err := q.GetWeeklyMatchGuildForUpdate(ctx, guildID)
		if db.IsNoRows(err) {
			// SKIP LOCKED 也會略過忙碌中的公會，僅停用或已不存在者可以結束處理。
			if _, readErr := q.GetGuildDiscordRequirement(ctx, guildID); db.IsNoRows(readErr) {
				return nil
			} else if readErr != nil {
				return fmt.Errorf("guild: 重查配對公會狀態失敗: %w", readErr)
			}
			return errors.New("guild: 配對公會暫時無法上鎖")
		}
		if err != nil {
			return fmt.Errorf("guild: 鎖定每週配對公會失敗: %w", err)
		}
		state, err := q.GetWeeklyMatchState(ctx, sqlcgen.GetWeeklyMatchStateParams{GuildID: guildID, CycleStart: cycle.Start})
		if err != nil {
			return fmt.Errorf("guild: 查詢當週執行狀態失敗: %w", err)
		}
		if state.Processed {
			return nil
		}
		match := plannedMatch{plan: domain.Plan{Parties: []domain.PlannedParty{}}}
		if !state.Occupied {
			roster, _, err := m.matchRoster(ctx, tx, guildID, keys, chars, discord)
			if err != nil {
				return err
			}
			match, err = m.planMatch(ctx, tx, guildID, cycle, m.clock.Now(), discord, domain.MatchOptions{}, roster)
			if err != nil {
				return err
			}
		}
		now := m.clock.Now().UTC()
		if !now.Before(cycle.Start) {
			return errors.New("guild: 已超過自動配對期限")
		}
		in := sqlcgen.InsertMatchRunParams{GuildID: guildID, CycleStart: cycle.Start, Mode: string(domain.MatchScheduled), Status: string(domain.MatchCancelled), CreatedAt: now}
		if len(match.plan.Parties) > 0 {
			in.Status = string(domain.MatchGenerated)
			in.GeneratedAt = &now
		}
		// 自動配對無人工審閱步驟，不保存未入選名單。
		match.plan.Skipped, match.plan.Unmatched = nil, nil
		row, err := insertMatchRun(ctx, q, in, match.plan)
		if err != nil {
			return err
		}
		_, err = m.createMatchedParties(ctx, tx, row, cycle, match, discord)
		return err
	})
}

func (m *Module) createMatchedParties(ctx context.Context, tx db.Tx, run sqlcgen.GuildGuildMatchRun, cycle gamecalendar.Cycle, match plannedMatch, requireDiscord bool) ([]uuid.UUID, error) {
	if len(match.plan.Parties) == 0 {
		return nil, nil
	}
	if run.GeneratedAt == nil {
		return nil, ErrMatchRunChanged
	}
	plans := make([]party.GuildPartyPlan, len(match.plan.Parties))
	for i, p := range match.plan.Parties {
		plan := party.GuildPartyPlan{
			RunID: run.ID, BossID: p.BossID, LeaderCharacterID: p.LeaderCharacterID, Title: match.names[p.BossID],
			ScheduledAt: cycle.SlotTime(p.TimeSlot), AllowUnlinked: !requireDiscord, MinLevel: p.MinLevel, Slots: make([]party.GuildPartySlot, len(p.Slots)),
		}
		for j, slot := range p.Slots {
			plan.Slots[j] = party.GuildPartySlot(slot)
		}
		plans[i] = plan
	}
	ids, err := m.parties.CreateGuildParties(ctx, tx, run.GuildID, *run.GeneratedAt, plans)
	if err != nil {
		return nil, err
	}
	event, err := match.plan.Completion(run.GuildID, run.ID, ids, match.roster)
	if err != nil {
		return nil, err
	}
	if len(ids) > math.MaxInt32 {
		return nil, domain.ErrInvalid
	}
	indexes := make([]int32, len(ids))
	for i := range ids {
		indexes[i] = int32(i)
	}
	n, err := sqlcgen.New(tx).InsertMatchRunParties(ctx, sqlcgen.InsertMatchRunPartiesParams{GuildID: run.GuildID, RunID: run.ID, PartyIds: ids, PartyIndexes: indexes})
	if err != nil {
		return nil, fmt.Errorf("guild: 儲存配對紀錄對應隊伍失敗: %w", err)
	}
	if n != int64(len(ids)) {
		return nil, ErrMatchRunChanged
	}
	if err := m.publish(ctx, tx, []domain.Event{event}, nil); err != nil {
		return nil, err
	}
	return ids, nil
}
