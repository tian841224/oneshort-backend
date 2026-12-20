// 用途：手動試算、取代草案與每週排程共用配對設定、候選資格和未來時段計算。

package guild

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// RunMatch 試算在一份唯讀快照完成，正式配對只取代同一公會、同一週期的草案。
func (m *Module) RunMatch(ctx context.Context, p principal.Principal, guildID uuid.UUID, week domain.MatchWeek, dryRun bool, opts domain.MatchOptions) (MatchResult, error) {
	if err := domain.RequireMemberAccount(actorOf(p)); err != nil {
		return MatchResult{}, err
	}
	if !week.Valid() {
		return MatchResult{}, domain.ErrInvalid
	}
	run := m.tx.Run
	if dryRun {
		run = m.tx.RunReadOnly
	}
	var out MatchResult
	err := run(ctx, func(ctx context.Context, tx db.Tx) error {
		discord, err := m.officerMatchSettings(ctx, tx, p, guildID, dryRun)
		if err != nil {
			return err
		}
		now := m.clock.Now().UTC()
		cycle := matchCycle(now, week)
		match, err := m.planMatch(ctx, tx, guildID, cycle, now, discord, opts, nil)
		if err != nil {
			return err
		}
		var row sqlcgen.GuildGuildMatchRun
		if !dryRun {
			q := sqlcgen.New(tx)
			if err := q.CancelCurrentMatchDraft(ctx, sqlcgen.CancelCurrentMatchDraftParams{GuildID: guildID, CycleStart: cycle.Start}); err != nil {
				return fmt.Errorf("guild: 取消原配對草案失敗: %w", err)
			}
			if len(match.plan.Parties) > 0 {
				row, err = insertMatchRun(ctx, q, sqlcgen.InsertMatchRunParams{
					GuildID: guildID, CycleStart: cycle.Start, Mode: string(domain.MatchManual), Status: string(domain.MatchDraft), CreatedBy: &p.AccountID, CreatedAt: now,
				}, match.plan)
				if err != nil {
					return err
				}
			}
		}
		out = matchResult(cycle, row, match.plan, nil)
		return nil
	})
	if err != nil {
		return MatchResult{}, err
	}
	return out, nil
}

func (m *Module) officerMatchSettings(ctx context.Context, tx db.Tx, p principal.Principal, guildID uuid.UUID, dryRun bool) (bool, error) {
	q := sqlcgen.New(tx)
	if dryRun {
		role, err := activeRole(ctx, q, guildID, p.AccountID)
		if err != nil {
			return false, err
		}
		if err := domain.RequireGuildOfficer(actorOf(p), role); err != nil {
			return false, err
		}
		return q.GetGuildDiscordRequirement(ctx, guildID)
	}
	g, fresh, err := m.lockGuild(ctx, tx, p, guildID)
	if err != nil {
		return false, err
	}
	role, err := lockCallerRole(ctx, q, guildID, fresh.AccountID)
	if err != nil {
		return false, err
	}
	if err := domain.RequireGuildOfficer(actorOf(fresh), role); err != nil {
		return false, err
	}
	return g.RequireDiscord, nil
}

type plannedMatch struct {
	plan   domain.Plan
	names  map[uuid.UUID]string
	roster map[uuid.UUID]domain.MatchCharacter
}

type matchTargets struct {
	configs []domain.ValidatedBossConfig
	names   map[uuid.UUID]string
	enabled map[uuid.UUID]bool
}

func readMatchTargets(ctx context.Context, q *sqlcgen.Queries, guildID uuid.UUID) (matchTargets, error) {
	configs, err := readGuildBossConfigs(ctx, q, guildID, true)
	if err != nil {
		return matchTargets{}, err
	}
	targets := matchTargets{enabled: make(map[uuid.UUID]bool, len(configs)), names: make(map[uuid.UUID]string, len(configs))}
	for _, cfg := range configs {
		targets.enabled[cfg.RaidTargetID] = true
		targets.names[cfg.RaidTargetID] = cfg.RaidTargetName
		targets.configs = append(targets.configs, domain.ValidatedBossConfig{
			RaidTargetID: cfg.RaidTargetID, MaxMembers: cfg.MaxMembers,
			MinLevel: cfg.MinLevel, JobSlots: cfg.JobSlots, Enabled: true,
		})
	}
	return targets, nil
}

func (m *Module) discordAccounts(ctx context.Context, tx db.Tx, ids []uuid.UUID, required bool) (map[uuid.UUID]bool, error) {
	if !required || len(ids) == 0 {
		return nil, nil
	}
	linked, err := m.identity.ListDiscordAccountIDs(ctx, tx, ids)
	if err != nil {
		return nil, err
	}
	result := make(map[uuid.UUID]bool, len(linked))
	for _, id := range linked {
		result[id] = true
	}
	return result, nil
}

// 排程直接建隊，只採用先前已鎖定的帳號與角色。鎖定前才送出偏好或加入的角色晚於名冊快照，不參與這次配對。
// 手動草案在確認時才鎖定入選名冊。
func (m *Module) planMatch(ctx context.Context, tx db.Tx, guildID uuid.UUID, cycle gamecalendar.Cycle, now time.Time,
	discord bool, opts domain.MatchOptions, locked map[uuid.UUID]domain.MatchCharacter,
) (plannedMatch, error) {
	q := sqlcgen.New(tx)
	targets, err := readMatchTargets(ctx, q, guildID)
	if err != nil {
		return plannedMatch{}, err
	}
	var jobs map[int16]bool
	if len(opts.Overrides) > 0 {
		jobs, err = knownJobClasses(ctx, q)
		if err != nil {
			return plannedMatch{}, err
		}
	}
	bosses, err := opts.Apply(targets.configs, jobs)
	if err != nil {
		return plannedMatch{}, err
	}
	rows, err := q.ListGuildMatchCandidates(ctx, sqlcgen.ListGuildMatchCandidatesParams{GuildID: guildID, CycleStart: cycle.Start})
	if err != nil {
		return plannedMatch{}, fmt.Errorf("guild: 查詢配對候選名單失敗: %w", err)
	}
	ids := make([]uuid.UUID, len(rows))
	for i, row := range rows {
		ids[i] = row.AccountID
	}
	linked, err := m.discordAccounts(ctx, tx, ids, discord && locked == nil)
	if err != nil {
		return plannedMatch{}, err
	}
	chars := make([]domain.MatchCharacter, 0, len(rows))
	for _, row := range rows {
		c := domain.MatchCharacter{AccountID: row.AccountID, Level: row.Level, JobClassID: row.JobClassID, HasDiscord: linked[row.AccountID]}
		if locked != nil {
			var ok bool
			if c, ok = locked[row.CharacterID]; !ok {
				continue
			}
			if c.AccountID != row.AccountID {
				return plannedMatch{}, domain.ErrMatchIneligible
			}
		}
		slots, bossIDs, err := decodePreferenceFields(row.CharacterID, row.TimeSlots, row.BossIds)
		if err != nil {
			return plannedMatch{}, err
		}
		c.NormalizedPreference = domain.NormalizedPreference{
			CharacterID: row.CharacterID, TimeSlots: slots, BossIDs: bossIDs,
			AutoSchedule: row.AutoSchedule, ConfirmedThisWeek: row.ConfirmedThisWeek,
		}
		chars = append(chars, c)
	}
	assigned, err := m.parties.ListGuildBossAssignments(ctx, tx, guildID, cycle)
	if err != nil {
		return plannedMatch{}, err
	}
	plan, err := domain.BuildMatchPlan(domain.MatchInput{Bosses: bosses, Characters: chars, AssignedCharacterIDs: assigned, RequireDiscord: discord, FirstSlot: cycle.FirstFutureSlot(now)})
	if err != nil {
		return plannedMatch{}, err
	}
	return plannedMatch{plan: plan, names: targets.names, roster: locked}, nil
}

func insertMatchRun(ctx context.Context, q *sqlcgen.Queries, in sqlcgen.InsertMatchRunParams, plan domain.Plan) (sqlcgen.GuildGuildMatchRun, error) {
	id, err := uuid.NewV7()
	if err != nil {
		return sqlcgen.GuildGuildMatchRun{}, fmt.Errorf("guild: 產生配對紀錄 ID 失敗: %w", err)
	}
	in.ID = id
	in.Plan, err = json.Marshal(plan)
	if err != nil {
		return sqlcgen.GuildGuildMatchRun{}, fmt.Errorf("guild: 序列化配對計畫失敗: %w", err)
	}
	row, err := q.InsertMatchRun(ctx, in)
	if err != nil {
		return sqlcgen.GuildGuildMatchRun{}, fmt.Errorf("guild: 新增配對紀錄失敗: %w", err)
	}
	return row, nil
}
