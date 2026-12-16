// 用途：在帳號合併交易內批次搬移公會會員資格、待審申請及公告署名。

package guild

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

// MergeAccounts 由身分模組鎖定雙方帳號與角色後呼叫。角色尚未搬移，才能按來源帳號清除每週確認。
func (m *Module) MergeAccounts(ctx context.Context, tx db.Tx, sourceID, targetID uuid.UUID) error {
	if tx == nil || sourceID == uuid.Nil || targetID == uuid.Nil || sourceID == targetID {
		return domain.ErrInvalid
	}
	q := sqlcgen.New(tx)
	guilds, err := q.LockMergeGuilds(ctx, sourceID)
	if err != nil {
		return fmt.Errorf("guild: 鎖定合併公會失敗: %w", err)
	}
	if len(guilds) == 0 {
		return nil
	}
	guildIDs := make([]uuid.UUID, 0, len(guilds))
	active := make(map[uuid.UUID]bool, len(guilds))
	for _, guild := range guilds {
		guildIDs = append(guildIDs, guild.ID)
		active[guild.ID] = guild.IsActive
	}
	batch, err := planAccountMerge(ctx, q, guildIDs, sourceID, targetID)
	if err != nil {
		return err
	}
	if len(batch.managed) > 0 {
		if err := m.parties.RevokeGuildManagement(ctx, tx, batch.managed, sourceID); err != nil {
			return err
		}
	}
	if len(batch.members.GuildIds) > 0 {
		if err := transferMemberships(ctx, q, sourceID, batch.members); err != nil {
			return err
		}
	}
	if len(batch.cancel) > 0 {
		if err := q.CancelMergeJoinRequests(ctx, sqlcgen.CancelMergeJoinRequestsParams{
			GuildIds: guildIDs, AccountIds: []uuid.UUID{sourceID, targetID}, RequestIds: batch.cancel, DecidedAt: m.clock.Now().UTC(),
		}); err != nil {
			return fmt.Errorf("guild: 取消重複入會申請失敗: %w", err)
		}
	}
	if len(batch.transfer) > 0 {
		if err := q.TransferMergeJoinRequests(ctx, sqlcgen.TransferMergeJoinRequestsParams{
			GuildIds: guildIDs, SourceID: sourceID, TargetID: targetID, RequestIds: batch.transfer,
		}); err != nil {
			return fmt.Errorf("guild: 移轉入會申請失敗: %w", err)
		}
	}
	announcements, err := q.TransferGuildAnnouncementAuthors(ctx, sqlcgen.TransferGuildAnnouncementAuthorsParams{
		GuildIds: guildIDs, SourceID: sourceID, TargetID: targetID,
	})
	if err != nil {
		return fmt.Errorf("guild: 移轉公告署名失敗: %w", err)
	}
	for _, a := range announcements {
		if active[a.GuildID] {
			batch.events = append(batch.events, domain.AnnouncementUpdated{GuildID: a.GuildID, AnnouncementID: a.ID})
		}
	}
	return m.publish(ctx, tx, batch.events, nil)
}

type accountMergeBatch struct {
	members          sqlcgen.UpsertMergeGuildMembersParams
	managed          []uuid.UUID
	cancel, transfer []uuid.UUID
	events           []domain.Event
}

func planAccountMerge(ctx context.Context, q *sqlcgen.Queries, guildIDs []uuid.UUID, sourceID, targetID uuid.UUID) (accountMergeBatch, error) {
	var batch accountMergeBatch
	accountIDs := []uuid.UUID{sourceID, targetID}
	members, err := q.LockMergeGuildMembers(ctx, sqlcgen.LockMergeGuildMembersParams{GuildIds: guildIDs, AccountIds: accountIDs})
	if err != nil {
		return batch, fmt.Errorf("guild: 鎖定合併成員失敗: %w", err)
	}
	requests, err := q.LockMergeJoinRequests(ctx, sqlcgen.LockMergeJoinRequestsParams{GuildIds: guildIDs, AccountIds: accountIDs})
	if err != nil {
		return batch, fmt.Errorf("guild: 鎖定合併入會申請失敗: %w", err)
	}
	type key struct{ guildID, accountID uuid.UUID }
	byMember := make(map[key]domain.AccountMembership, len(members)+len(requests))
	for _, row := range members {
		byMember[key{row.GuildID, row.AccountID}] = domain.AccountMembership{Role: domain.Role(row.Role), JoinedAt: row.JoinedAt}
	}
	for _, row := range requests {
		k := key{row.GuildID, row.AccountID}
		member := byMember[k]
		member.RequestID = row.ID
		byMember[k] = member
	}
	batch.members.TargetID = targetID
	for _, id := range guildIDs {
		source, target := byMember[key{id, sourceID}], byMember[key{id, targetID}]
		source.AccountID, target.AccountID = sourceID, targetID
		merged := domain.MergeAccounts(id, source, target)
		if merged.Role.Valid() {
			batch.members.GuildIds = append(batch.members.GuildIds, id)
			batch.members.Roles = append(batch.members.Roles, string(merged.Role))
			batch.members.JoinedAts = append(batch.members.JoinedAts, merged.JoinedAt)
		}
		if source.Role.IsOfficerOrHigher() {
			batch.managed = append(batch.managed, id)
		}
		if merged.TransferRequestID != uuid.Nil {
			batch.transfer = append(batch.transfer, merged.TransferRequestID)
		}
		batch.cancel = append(batch.cancel, merged.CancelRequestIDs...)
		batch.events = append(batch.events, merged.Events...)
	}
	return batch, nil
}

func transferMemberships(ctx context.Context, q *sqlcgen.Queries, sourceID uuid.UUID, members sqlcgen.UpsertMergeGuildMembersParams) error {
	if err := q.DeleteMergeGuildMembers(ctx, sqlcgen.DeleteMergeGuildMembersParams{GuildIds: members.GuildIds, SourceID: sourceID}); err != nil {
		return fmt.Errorf("guild: 清除來源會員資格失敗: %w", err)
	}
	if err := q.UpsertMergeGuildMembers(ctx, members); err != nil {
		return fmt.Errorf("guild: 寫入合併會員資格失敗: %w", err)
	}
	if err := q.DeleteMemberWeeklyParticipations(ctx, sqlcgen.DeleteMemberWeeklyParticipationsParams{
		GuildIds: members.GuildIds, AccountID: sourceID,
	}); err != nil {
		return fmt.Errorf("guild: 清除來源每週配對確認失敗: %w", err)
	}
	return checkLeader(ctx, q, members.GuildIds...)
}
