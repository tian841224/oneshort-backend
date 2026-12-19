// 用途：依角色志願、可參加時段與公會條件分配 BOSS 隊伍，列出每個未入選角色的原因。

package domain

import (
	"bytes"
	"cmp"
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/kernel/jobclass"
	"github.com/tian841224/oneshort-backend/internal/kernel/level"
)

// MatchInput 限同一公會、同一目標週期，既有隊伍只提供已佔席的角色。
type MatchInput struct {
	Bosses               []MatchBoss
	Characters           []MatchCharacter
	BossIDs              []uuid.UUID
	AssignedCharacterIDs []uuid.UUID
	RequireDiscord       bool
	// FirstSlot 是第一個尚未開打的時段，等於整週時段數時已無可排時段。
	FirstSlot int
}

// MatchBoss 使用本次套用覆寫後的設定，MinMembers 為零表示必須滿團。
type MatchBoss struct {
	ValidatedBossConfig
	MinMembers int16
}

// MatchCharacter 由呼叫端提供現任會員名下的啟用角色及該週期的確認狀態。
type MatchCharacter struct {
	NormalizedPreference
	AccountID  uuid.UUID
	JobClassID int16
	Level      int16
	HasDiscord bool
}

// Plan 每個角色只出現一次。跳過與未配對的名單依角色 ID 排序。
type Plan struct {
	Parties   []PlannedParty   `json:"parties"`
	Skipped   []MatchExclusion `json:"skipped"`
	Unmatched []MatchExclusion `json:"unmatched"`
}

type PlannedParty struct {
	BossID            uuid.UUID
	TimeSlot          int
	MinMembers        int16
	MinLevel          int16
	LeaderCharacterID uuid.UUID
	Slots             []PlannedSlot
}

// PlannedSlot 保留空席，CharacterID 為空 UUID 表示尚未分配角色。
type PlannedSlot struct {
	CharacterID uuid.UUID
	JobClassIDs []int16
	Required    bool
}

type MatchExclusion struct {
	CharacterID uuid.UUID
	Reason      MatchReason
}

type MatchReason string

const (
	AlreadyAssigned        MatchReason = "ALREADY_ASSIGNED"
	DiscordRequired        MatchReason = "DISCORD_REQUIRED"
	NotParticipating       MatchReason = "NOT_PARTICIPATING"
	NoEligibleBoss         MatchReason = "NO_ELIGIBLE_BOSS"
	InsufficientCandidates MatchReason = "INSUFFICIENT_CANDIDATES"
	JobRequirementsUnmet   MatchReason = "JOB_REQUIREMENTS_UNMET"
)

// BuildMatchPlan 依時段由早到晚組隊。只使用輸入的名冊與條件，不改動偏好或公會設定。
func BuildMatchPlan(in MatchInput) (Plan, error) {
	if in.FirstSlot < 0 || in.FirstSlot > gamecalendar.SlotsPerWeek {
		return Plan{}, ErrInvalid
	}
	bosses := make(map[uuid.UUID]MatchBoss, len(in.Bosses))
	for _, boss := range in.Bosses {
		id := boss.RaidTargetID
		if _, exists := bosses[id]; exists || !boss.valid() {
			return Plan{}, ErrInvalid
		}
		if boss.MinMembers == 0 {
			boss.MinMembers = boss.MaxMembers
		}
		boss.Enabled = boss.Enabled && (len(in.BossIDs) == 0 || slices.Contains(in.BossIDs, id))
		bosses[id] = boss
	}

	assigned := make(map[uuid.UUID]bool, len(in.AssignedCharacterIDs))
	for _, id := range in.AssignedCharacterIDs {
		assigned[id] = true
	}
	plan := Plan{Parties: []PlannedParty{}, Skipped: []MatchExclusion{}, Unmatched: []MatchExclusion{}}
	chars := slices.Clone(in.Characters)
	slices.SortFunc(chars, func(a, b MatchCharacter) int {
		return bytes.Compare(a.CharacterID[:], b.CharacterID[:])
	})
	var slots [gamecalendar.SlotsPerWeek][]*MatchCharacter
	remaining := make(map[uuid.UUID]MatchReason, len(chars))
	for i := range chars {
		c := &chars[i]
		if !c.valid() || (i > 0 && chars[i-1].CharacterID == c.CharacterID) {
			return Plan{}, ErrInvalid
		}
		if reason := c.skipReason(assigned[c.CharacterID], in.RequireDiscord, bosses); reason != "" {
			plan.Skipped = append(plan.Skipped, MatchExclusion{c.CharacterID, reason})
			continue
		}
		upcoming := false
		for _, slot := range c.TimeSlots {
			if slot < in.FirstSlot {
				continue
			}
			upcoming = true
			slots[slot] = append(slots[slot], c)
		}
		if upcoming {
			remaining[c.CharacterID] = InsufficientCandidates
		} else {
			plan.Skipped = append(plan.Skipped, MatchExclusion{c.CharacterID, NoEligibleBoss})
		}
	}

	busy := make(map[uuid.UUID]bool)
	for slot, available := range slots {
		if slot%gamecalendar.SlotsPerDay == 0 {
			clear(busy)
		}
		if len(available) > 0 {
			plan.matchSlot(slot, available, bosses, remaining, busy)
		}
	}
	for _, c := range chars {
		if reason, ok := remaining[c.CharacterID]; ok {
			plan.Unmatched = append(plan.Unmatched, MatchExclusion{c.CharacterID, reason})
		}
	}
	return plan, nil
}

// 目錄與職業代碼由設定端驗證。配對前仍須確認覆寫後的席位數與回溯深度都在人數上限內。
func (b MatchBoss) valid() bool {
	if b.RaidTargetID == uuid.Nil || b.MaxMembers < 1 || b.MaxMembers > MaxBossMembers ||
		b.MinMembers < 0 || b.MinMembers > b.MaxMembers || !level.Valid(int(b.MinLevel)) {
		return false
	}
	var required int
	for _, rule := range b.JobSlots {
		required += int(rule.Count)
		if len(rule.JobClassIDs) == 0 || len(rule.JobClassIDs) > MaxJobClassIDs || rule.Count < 1 ||
			rule.MaxCount < rule.Count || rule.MaxCount > b.MaxMembers || required > int(b.MaxMembers) {
			return false
		}
	}
	return true
}

func (c *MatchCharacter) valid() bool {
	if c.CharacterID == uuid.Nil || c.AccountID == uuid.Nil || !level.Valid(int(c.Level)) || len(c.TimeSlots) == 0 {
		return false
	}
	for _, slot := range c.TimeSlots {
		if !gamecalendar.ValidSlot(slot) {
			return false
		}
	}
	return true
}

func (b MatchBoss) accepts(c *MatchCharacter) bool {
	return b.Enabled && c.Level >= b.MinLevel
}

func (c *MatchCharacter) skipReason(assigned, requireDiscord bool, bosses map[uuid.UUID]MatchBoss) MatchReason {
	switch {
	case assigned:
		return AlreadyAssigned
	case requireDiscord && !c.HasDiscord:
		return DiscordRequired
	case !c.AutoSchedule && !c.ConfirmedThisWeek:
		return NotParticipating
	}
	for _, id := range c.BossIDs {
		if bosses[id].accepts(c) {
			return ""
		}
	}
	return NoEligibleBoss
}

type rankedCharacter struct {
	*MatchCharacter
	rank int
}

func candidateOrder(a, b rankedCharacter) int {
	if a.rank != b.rank {
		return cmp.Compare(a.rank, b.rank)
	}
	if a.Level != b.Level {
		return cmp.Compare(b.Level, a.Level)
	}
	return bytes.Compare(a.CharacterID[:], b.CharacterID[:])
}

type bossPool struct {
	MatchBoss
	candidates []rankedCharacter
	selected   []seatPick
}

func (p *Plan) matchSlot(slot int, available []*MatchCharacter, bosses map[uuid.UUID]MatchBoss, remaining map[uuid.UUID]MatchReason, busy map[uuid.UUID]bool) {
	pools := make(map[uuid.UUID]*bossPool)
	for _, c := range available {
		if _, ok := remaining[c.CharacterID]; !ok || busy[c.AccountID] {
			continue
		}
		for rank, id := range c.BossIDs {
			b := bosses[id]
			if !b.accepts(c) {
				continue
			}
			if pools[id] == nil {
				pools[id] = &bossPool{MatchBoss: b}
			}
			pools[id].candidates = append(pools[id].candidates, rankedCharacter{c, rank})
		}
	}
	for _, pool := range pools {
		slices.SortFunc(pool.candidates, candidateOrder)
	}

	for {
		pool := nextBoss(pools, busy, remaining)
		if pool == nil {
			return
		}
		p.Parties = append(p.Parties, pool.party(slot))
		for _, pick := range pool.selected {
			c := pool.candidates[pick.index]
			delete(remaining, c.CharacterID)
			busy[c.AccountID] = true
		}
	}
}

// 每次分配前都要檢查所有 BOSS，以免共用候選被選走後，漏記曾經人數足夠卻缺職業的情況。
func nextBoss(pools map[uuid.UUID]*bossPool, busy map[uuid.UUID]bool, remaining map[uuid.UUID]MatchReason) *bossPool {
	var best *bossPool
	for id, pool := range pools {
		if !pool.prepare(busy, remaining) {
			delete(pools, id)
			continue
		}
		rank := pool.candidates[0].rank
		if best == nil || rank < best.candidates[0].rank ||
			(rank == best.candidates[0].rank && bytes.Compare(id[:], best.RaidTargetID[:]) < 0) {
			best = pool
		}
	}
	return best
}

func (pool *bossPool) prepare(busy map[uuid.UUID]bool, remaining map[uuid.UUID]MatchReason) bool {
	before := len(pool.candidates)
	pool.candidates = slices.DeleteFunc(pool.candidates, func(c rankedCharacter) bool {
		return busy[c.AccountID]
	})
	if len(pool.candidates) == before && pool.selected != nil {
		return true
	}
	selected, reason := pool.selectMembers()
	if reason == JobRequirementsUnmet {
		for _, c := range pool.candidates {
			remaining[c.CharacterID] = reason
		}
	}
	pool.selected = selected
	return reason == ""
}

type seatPick struct {
	index int // 依志願、等級與角色 ID 排序後的候選位置
	rule  int // -1 代表自由席
}

func (pool *bossPool) hasAccount(selected []seatPick, accountID uuid.UUID) bool {
	for _, pick := range selected {
		if pool.candidates[pick.index].AccountID == accountID {
			return true
		}
	}
	return false
}

type seatOptions struct {
	picks    []seatPick
	accounts int
}

// 指定席依全部合格帳號數排序。回溯只需前 N 個帳號各自最優的角色，其他 N-1 席不可能占完這 N 個帳號。
func (pool *bossPool) options(rule int) seatOptions {
	picks := make([]seatPick, 0, pool.MaxMembers)
	seen := make(map[uuid.UUID]bool)
	for i, c := range pool.candidates {
		if seen[c.AccountID] || (rule >= 0 && !jobclass.Matches(pool.JobSlots[rule].JobClassIDs, c.JobClassID)) {
			continue
		}
		seen[c.AccountID] = true
		if len(picks) < int(pool.MaxMembers) {
			picks = append(picks, seatPick{index: i, rule: rule})
		}
		if rule < 0 && len(picks) == int(pool.MaxMembers) {
			break
		}
	}
	return seatOptions{picks: picks, accounts: len(seen)}
}

func (pool *bossPool) selectMembers() ([]seatPick, MatchReason) {
	free := pool.options(-1).picks
	if len(free) < int(pool.MinMembers) {
		return nil, InsufficientCandidates
	}
	if len(pool.JobSlots) == 0 {
		return free, ""
	}
	var required []seatOptions
	for i, rule := range pool.JobSlots {
		options := pool.options(i)
		if options.accounts < int(rule.Count) || len(required)+int(rule.Count) > len(free) {
			return nil, JobRequirementsUnmet
		}
		for range rule.Count {
			required = append(required, options)
		}
	}
	slices.SortStableFunc(required, func(a, b seatOptions) int { return cmp.Compare(a.accounts, b.accounts) })
	selected := pool.bestLineup(required, free)
	if selected == nil {
		return nil, JobRequirementsUnmet
	}
	return selected, ""
}

// 必要席位排好後，其餘帳號都能補自由席，能成團的人數就是可用帳號數與人數上限的較小值。
// 不同職業條件可能重疊，須比較整隊排名，不能在找到第一個可行組合時就停止。
func (pool *bossPool) bestLineup(required []seatOptions, free []seatPick) []seatPick {
	var best []seatPick
	byRank := func(a, b seatPick) int { return cmp.Compare(a.index, b.index) }
	var visit func([]seatPick)
	visit = func(picks []seatPick) {
		// 暫時把剩餘席位都當自由席。連這樣補滿也無法勝過最佳名單時，就不用再試這個分支。
		var lineup [MaxBossMembers]seatPick
		team := append(lineup[:0], picks...)
		for _, option := range free {
			if len(team) == len(free) {
				break
			}
			if !pool.hasAccount(team, pool.candidates[option.index].AccountID) {
				team = append(team, option)
			}
		}
		slices.SortFunc(team, byRank)
		if best != nil && slices.CompareFunc(team, best, byRank) >= 0 {
			return
		}
		if len(picks) == len(required) {
			best = append(best[:0], team...)
			return
		}
		for _, option := range required[len(picks)].picks {
			if !pool.hasAccount(picks, pool.candidates[option.index].AccountID) {
				visit(append(picks, option))
			}
		}
	}
	visit(make([]seatPick, 0, len(required)))
	return best
}

func (pool *bossPool) party(slot int) PlannedParty {
	party := PlannedParty{
		BossID: pool.RaidTargetID, TimeSlot: slot,
		MinLevel: pool.MinLevel, MinMembers: pool.MinMembers,
		LeaderCharacterID: pool.candidates[pool.selected[0].index].CharacterID,
		Slots:             make([]PlannedSlot, pool.MaxMembers),
	}
	// 額外的指定職業席用完後，同職業仍可補自由席。
	extra := make([]int16, len(pool.JobSlots))
	for i, rule := range pool.JobSlots {
		extra[i] = rule.MaxCount - rule.Count
	}
	for i, pick := range pool.selected {
		c := pool.candidates[pick.index]
		seat := PlannedSlot{CharacterID: c.CharacterID, Required: pick.rule >= 0}
		if pick.rule < 0 {
			for j, rule := range pool.JobSlots {
				if extra[j] > 0 && jobclass.Matches(rule.JobClassIDs, c.JobClassID) {
					extra[j]--
					pick.rule = j
					break
				}
			}
		}
		if pick.rule >= 0 {
			seat.JobClassIDs = slices.Clone(pool.JobSlots[pick.rule].JobClassIDs)
		}
		party.Slots[i] = seat
	}
	return party
}
