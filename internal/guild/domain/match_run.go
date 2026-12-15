// 用途：定義配對紀錄狀態，依實際建隊名單彙整公會與個人應收到的即時事件。

package domain

import "github.com/google/uuid"

const (
	MatchManual    = "MANUAL"
	MatchScheduled = "SCHEDULED"
	MatchDraft     = "DRAFT"
	MatchGenerated = "GENERATED"
	MatchCancelled = "CANCELLED"
)

// MatchCompleted 只在確實建立隊伍時產生。
type MatchCompleted struct {
	GuildID, RunID uuid.UUID
	PartyCount     int
	Assignments    []MatchAssignment
}

type MatchAssignment struct {
	AccountID, PartyID uuid.UUID
	CharacterIDs       []uuid.UUID
}

func (MatchCompleted) isGuildEvent() {}

// Completion 按隊伍與席位順序彙整，讓同一帳號在同隊的多個角色共用一則通知。
func (p Plan) Completion(guildID, runID uuid.UUID, partyIDs []uuid.UUID, roster map[uuid.UUID]MatchCharacter) (MatchCompleted, error) {
	if len(p.Parties) == 0 || len(p.Parties) != len(partyIDs) {
		return MatchCompleted{}, ErrInvalid
	}
	event := MatchCompleted{GuildID: guildID, RunID: runID, PartyCount: len(partyIDs)}
	for i, team := range p.Parties {
		indices := make(map[uuid.UUID]int)
		for _, slot := range team.Slots {
			if slot.CharacterID == uuid.Nil {
				continue
			}
			account := roster[slot.CharacterID].AccountID
			if account == uuid.Nil {
				return MatchCompleted{}, ErrMatchIneligible
			}
			index, ok := indices[account]
			if !ok {
				index = len(event.Assignments)
				indices[account] = index
				event.Assignments = append(event.Assignments, MatchAssignment{AccountID: account, PartyID: partyIDs[i]})
			}
			a := &event.Assignments[index]
			a.CharacterIDs = append(a.CharacterIDs, slot.CharacterID)
		}
	}
	return event, nil
}
