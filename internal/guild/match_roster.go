// 用途：在公會配對建隊前依序鎖定帳號、角色和會員，防止預讀名冊與實際資格不一致。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

type matchKeys struct {
	accounts   []uuid.UUID
	characters []uuid.UUID
	owners     map[uuid.UUID]uuid.UUID
}

func (keys *matchKeys) add(id, account uuid.UUID) {
	if keys.owners == nil {
		keys.owners = make(map[uuid.UUID]uuid.UUID)
	}
	keys.owners[id] = account
	keys.accounts = append(keys.accounts, account)
	keys.characters = append(keys.characters, id)
}

// 配對偏好不是手動換人的先決條件。預讀目前屬於這個公會的角色，不鎖定其他公會的帳號。
func draftKeys(ctx context.Context, q *sqlcgen.Queries, guildID, runID, actor uuid.UUID, overrides []domain.PartyOverride) (matchKeys, error) {
	raw, err := q.FindMatchPlanForLock(ctx, sqlcgen.FindMatchPlanForLockParams{GuildID: guildID, RunID: runID, AccountID: actor})
	if db.IsNoRows(err) {
		return matchKeys{}, nil
	}
	if err != nil {
		return matchKeys{}, fmt.Errorf("guild: 預讀草案名冊失敗: %w", err)
	}
	plan, err := decodeMatchPlan(raw)
	if err != nil {
		return matchKeys{}, err
	}
	var candidates []uuid.UUID
	for _, team := range plan.Parties {
		for _, slot := range team.Slots {
			if slot.CharacterID != uuid.Nil {
				candidates = append(candidates, slot.CharacterID)
			}
		}
	}
	for _, change := range overrides {
		candidates = append(candidates, change.CharacterIDs...)
	}
	rows, err := q.ListMatchRosterKeys(ctx, sqlcgen.ListMatchRosterKeysParams{GuildID: guildID, CharacterIds: candidates})
	if err != nil {
		return matchKeys{}, fmt.Errorf("guild: 預讀草案角色歸屬失敗: %w", err)
	}
	var keys matchKeys
	for _, row := range rows {
		keys.add(row.CharacterID, row.AccountID)
	}
	return keys, nil
}

// 在取得公會鎖後用同一批原始鍵核對歸屬與職務。已離會、停用、轉移帳號的角色不在有效名冊中。
func (m *Module) matchRoster(ctx context.Context, tx db.Tx, guildID uuid.UUID, keys matchKeys, chars []identity.Character, requireDiscord bool) (map[uuid.UUID]domain.MatchCharacter, map[uuid.UUID]domain.Role, error) {
	rows, err := sqlcgen.New(tx).ListMemberRolesForShare(ctx, sqlcgen.ListMemberRolesForShareParams{GuildID: guildID, AccountIds: keys.accounts})
	if err != nil {
		return nil, nil, fmt.Errorf("guild: 查詢配對會員失敗: %w", err)
	}
	roles := make(map[uuid.UUID]domain.Role, len(rows))
	for _, r := range rows {
		roles[r.AccountID] = domain.Role(r.Role)
	}
	linked, err := m.discordAccounts(ctx, tx, keys.accounts, requireDiscord)
	if err != nil {
		return nil, nil, err
	}
	roster := make(map[uuid.UUID]domain.MatchCharacter, len(chars))
	for _, c := range chars {
		if !c.IsActive || keys.owners[c.ID] != c.AccountID || !roles[c.AccountID].Valid() {
			continue
		}
		roster[c.ID] = domain.MatchCharacter{
			NormalizedPreference: domain.NormalizedPreference{CharacterID: c.ID}, AccountID: c.AccountID,
			Level: c.Level, JobClassID: c.JobClassID, HasDiscord: linked[c.AccountID],
		}
	}
	return roster, roles, nil
}
