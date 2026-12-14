// 用途：公會隊伍的資格預查、交易內公會與成員鎖定。

package party

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// partyGuildOfficer 只用於讀取或已持有公會鎖的交易。
func partyGuildOfficer(ctx context.Context, q *sqlcgen.Queries, policy domain.Policy, guildID *uuid.UUID, accountID uuid.UUID) (bool, error) {
	if !policy.ValidGuildID(guildID) {
		return false, ErrNotFound
	}
	if !policy.RequiresGuild() {
		return false, nil
	}
	role, err := q.FindPartyGuildRole(ctx, sqlcgen.FindPartyGuildRoleParams{GuildID: *guildID, AccountID: accountID})
	if db.IsNoRows(err) {
		return false, ErrNotFound
	}
	if err != nil {
		return false, err
	}
	return policy.GuildOfficer(role), nil
}

// lockPartyGuild 預讀所屬公會，在鎖定隊伍前取得公會與成員共用鎖。
func (m *Module) lockPartyGuild(ctx context.Context, tx db.Tx, partyID, actorID uuid.UUID, others ...uuid.UUID) (*uuid.UUID, bool, error) {
	row, err := sqlcgen.New(tx).GetPartyForApply(ctx, partyID)
	if db.IsNoRows(err) {
		return nil, false, ErrNotFound
	}
	if err != nil {
		return nil, false, err
	}
	officer, err := m.lockGuildAccess(ctx, tx, policyOf(row.Kind, row.Scope, row.Timing), row.GuildID, actorID, others...)
	return row.GuildID, officer, err
}

func (m *Module) lockGuildAccess(ctx context.Context, tx db.Tx, policy domain.Policy, guildID *uuid.UUID, actorID uuid.UUID, others ...uuid.UUID) (bool, error) {
	if !policy.ValidGuildID(guildID) {
		return false, ErrNotFound
	}
	if !policy.RequiresGuild() {
		return false, nil
	}
	ids := append([]uuid.UUID{actorID}, others...)
	roles, err := m.guild.LockMemberRole(ctx, tx, *guildID, ids...)
	if err != nil {
		return false, err
	}
	for _, id := range ids {
		if !policy.CanView(guildID, roles[id] != "") {
			return false, ErrNotFound
		}
	}
	return policy.GuildOfficer(roles[actorID]), nil
}
