// 用途：確認配對草案時，依最新資格驗證手動調整的隊伍，並處理已在其他隊伍佔席的角色。

package domain

import (
	"slices"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/jobclass"
)

// PartyOverride 以草案中從零開始的隊伍索引替換整隊名單，空席填空 UUID。
type PartyOverride struct {
	PartyIndex        int
	LeaderCharacterID uuid.UUID
	CharacterIDs      []uuid.UUID
}

// ConfirmationFacts 使用現任會員的啟用角色。FirstSlot 是本週期第一個尚未開打的時段編號。
type ConfirmationFacts struct {
	Characters           map[uuid.UUID]MatchCharacter
	EnabledBosses        map[uuid.UUID]bool
	AssignedCharacterIDs []uuid.UUID
	RequireDiscord       bool
	FirstSlot            int
}

// ConfirmMatchPlan 只套用隊長及席位人選。手動指派不受角色偏好、參加意願或同帳號限制。
// 略過已開打及排除佔席後無法成團的隊伍。其餘資格不符時拒絕整份草案。
func ConfirmMatchPlan(draft []PlannedParty, overrides []PartyOverride, facts ConfirmationFacts) ([]PlannedParty, error) {
	changes := make(map[int]PartyOverride, len(overrides))
	for _, change := range overrides {
		i := change.PartyIndex
		if _, exists := changes[i]; exists || i < 0 || i >= len(draft) || len(change.CharacterIDs) != len(draft[i].Slots) {
			return nil, ErrInvalid
		}
		changes[i] = change
	}

	assigned := make(map[uuid.UUID]bool, len(facts.AssignedCharacterIDs))
	for _, id := range facts.AssignedCharacterIDs {
		assigned[id] = true
	}
	result := make([]PlannedParty, 0, len(draft))
	for i, party := range draft {
		if party.TimeSlot < facts.FirstSlot {
			continue
		}
		party.Slots = slices.Clone(party.Slots)
		for j := range party.Slots {
			party.Slots[j].JobClassIDs = slices.Clone(party.Slots[j].JobClassIDs)
		}
		if change, ok := changes[i]; ok {
			party.LeaderCharacterID = change.LeaderCharacterID
			for j, id := range change.CharacterIDs {
				party.Slots[j].CharacterID = id
			}
		}
		keep, err := party.confirm(facts, assigned)
		if err != nil {
			return nil, err
		}
		if keep {
			result = append(result, party)
		}
	}
	return result, nil
}

func (p *PlannedParty) confirm(facts ConfirmationFacts, assigned map[uuid.UUID]bool) (bool, error) {
	if !p.validRoster() {
		return false, ErrInvalid
	}
	if !facts.EnabledBosses[p.BossID] {
		return false, ErrMatchIneligible
	}
	var count int
	var missingRequired bool
	for i, slot := range p.Slots {
		id := slot.CharacterID
		if id == uuid.Nil {
			continue
		}
		if assigned[id] {
			p.Slots[i].CharacterID = uuid.Nil
			missingRequired = missingRequired || slot.Required
			continue
		}
		c, ok := facts.Characters[id]
		if !ok || c.Level < p.MinLevel || (facts.RequireDiscord && !c.HasDiscord) || !jobclass.Matches(slot.JobClassIDs, c.JobClassID) {
			return false, ErrMatchIneligible
		}
		// 接任順序取自移動席位前的名單。
		if assigned[p.LeaderCharacterID] {
			p.LeaderCharacterID = id
		}
		count++
	}
	if count < int(p.MinMembers) {
		return false, nil
	}
	return !missingRequired || p.refillRequired(facts.Characters), nil
}

// 幹部送出的名單本身就要能成團，以免藉由空席避開最低人數或必要職業。
func (p PlannedParty) validRoster() bool {
	if p.MinMembers < 1 || len(p.Slots) > MaxBossMembers {
		return false
	}
	seen := make(map[uuid.UUID]bool, len(p.Slots))
	for _, slot := range p.Slots {
		id := slot.CharacterID
		if id == uuid.Nil {
			if slot.Required {
				return false
			}
			continue
		}
		if seen[id] {
			return false
		}
		seen[id] = true
	}
	return seen[p.LeaderCharacterID] && len(seen) >= int(p.MinMembers)
}

// 必要職業可能重疊。全隊最多六席，逐一嘗試讓所有留隊角色入座，取移動人數最少的配置。
func (p *PlannedParty) refillRequired(characters map[uuid.UUID]MatchCharacter) bool {
	seats := make([]uuid.UUID, len(p.Slots))
	var best []uuid.UUID
	minMoves := len(seats) + 1
	var place func(int, int)
	place = func(i, moves int) {
		if moves >= minMoves {
			return
		}
		if i == len(seats) {
			for j, slot := range p.Slots {
				if slot.Required && seats[j] == uuid.Nil {
					return
				}
			}
			best = slices.Clone(seats)
			minMoves = moves
			return
		}
		id := p.Slots[i].CharacterID
		if id == uuid.Nil {
			place(i+1, moves)
			return
		}
		for j, slot := range p.Slots {
			if seats[j] != uuid.Nil || !jobclass.Matches(slot.JobClassIDs, characters[id].JobClassID) {
				continue
			}
			seats[j] = id
			if i == j {
				place(i+1, moves)
			} else {
				place(i+1, moves+1)
			}
			seats[j] = uuid.Nil
		}
	}
	place(0, 0)
	for i, id := range best {
		p.Slots[i].CharacterID = id
	}
	return best != nil
}
