// 用途：選擇公會配對週期、篩選啟用的 BOSS，並套用限本次生效的成團條件。

package domain

import (
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
)

// MatchWeek 指定手動配對與草案查詢的目標週。
type MatchWeek string

const (
	WeekCurrent MatchWeek = "CURRENT"
	WeekNext    MatchWeek = "NEXT"
)

// Valid 回報週期是否為本週或下週。
func (w MatchWeek) Valid() bool {
	return w == WeekCurrent || w == WeekNext
}

// ParseMatchWeek 未指定週期時沿用下週配對。
func ParseMatchWeek(raw string) (MatchWeek, error) {
	if raw == "" {
		return WeekNext, nil
	}
	week := MatchWeek(raw)
	if !week.Valid() {
		return "", ErrInvalid
	}
	return week, nil
}

// ValidateMatchHistoryStatus 公會成員只能查詢已生成隊伍的配對紀錄。
func ValidateMatchHistoryStatus(raw string) error {
	if MatchStatus(raw) != MatchGenerated {
		return ErrInvalid
	}
	return nil
}

// MatchOptions 限本次配對，空的 BossIDs 代表所有啟用的 BOSS。
type MatchOptions struct {
	BossIDs   []uuid.UUID
	Overrides []BossOverride
}

// BossOverride 省略的條件沿用原設定，職業需求傳空清單則本次不限職業。
type BossOverride struct {
	BossID     uuid.UUID
	MinMembers opt.Optional[int16]
	MinLevel   opt.Optional[int16]
	JobSlots   *[]JobSlotInput
}

// Apply 只篩選 BOSS，不重排角色志願。configs 中的 Enabled 已涵蓋公會及目錄設定。
func (o MatchOptions) Apply(configs []ValidatedBossConfig, validJobs map[int16]bool) ([]MatchBoss, error) {
	selected := make(map[uuid.UUID]bool, len(o.BossIDs))
	for _, id := range o.BossIDs {
		if id == uuid.Nil || selected[id] {
			return nil, ErrInvalid
		}
		selected[id] = true
	}

	bosses := make([]MatchBoss, 0, len(configs))
	index := make(map[uuid.UUID]int, len(configs))
	for _, cfg := range configs {
		id := cfg.RaidTargetID
		if !cfg.Enabled || (len(selected) > 0 && !selected[id]) {
			continue
		}
		if _, exists := index[id]; exists || id == uuid.Nil {
			return nil, ErrInvalid
		}
		index[id] = len(bosses)
		bosses = append(bosses, MatchBoss{ValidatedBossConfig: cfg})
	}
	if len(selected) > 0 && len(selected) != len(bosses) {
		return nil, ErrInvalid
	}
	for i, change := range o.Overrides {
		at, ok := index[change.BossID]
		if !ok {
			return nil, ErrInvalid
		}
		// 每個入選目標只能覆寫一次。
		delete(index, change.BossID)
		if err := change.apply(i, &bosses[at], validJobs); err != nil {
			return nil, err
		}
	}
	return bosses, nil
}

func (o BossOverride) apply(i int, boss *MatchBoss, validJobs map[int16]bool) error {
	if !o.MinMembers.IsSet() && !o.MinLevel.IsSet() && o.JobSlots == nil {
		return ErrInvalid
	}
	if o.MinMembers.IsSet() {
		n, ok := o.MinMembers.Value()
		if !ok || n < 1 || n > boss.MaxMembers {
			return ErrInvalid
		}
		boss.MinMembers = n
	}
	if o.MinLevel.IsSet() {
		minLevel, ok := o.MinLevel.Value()
		if !ok || !level.Valid(int(minLevel)) {
			return ErrInvalid
		}
		boss.MinLevel = minLevel
	}
	if o.JobSlots != nil {
		slots, err := validateJobSlots(i, boss.MaxMembers, *o.JobSlots, validJobs)
		if err != nil {
			return invalidField(fmt.Sprintf("overrides[%d].job_slots", i), "配對的職業需求不符合設定規則")
		}
		boss.JobSlots = slots
	}
	return nil
}
