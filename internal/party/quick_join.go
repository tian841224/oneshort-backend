// 用途：依大廳篩選及工作階段的目前角色，選出可直接入席的公開即時隊伍。
package party

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// QuickJoinResult 是實際加入的隊伍與分配到的席位。
type QuickJoinResult struct {
	PartyID uuid.UUID `json:"party_id"`
	SlotID  uuid.UUID `json:"slot_id"`
}

// QuickJoin 只接受公開大廳的條件。帳號已有任一角色在即時隊伍時，不換房也不增派角色。
func (m *Module) QuickJoin(ctx context.Context, p principal.Principal, f ListFilter) (QuickJoinResult, error) {
	if !p.HasSession() {
		return QuickJoinResult{}, apperr.ErrSessionRequired
	}
	if f.Mine || f.GuildID != nil {
		return QuickJoinResult{}, apperr.ErrValidation
	}
	if err := m.validateFilter(ctx, f); err != nil {
		return QuickJoinResult{}, err
	}
	var out QuickJoinResult
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		if fresh.CharacterID == uuid.Nil {
			return identity.ErrCurrentCharacterRequired
		}
		char, err := m.identity.LockCharacterShared(ctx, tx, fresh.CharacterID)
		if err != nil {
			return err
		}
		if char.AccountID != fresh.AccountID || char.DeletedAt != nil {
			return identity.ErrCharacterUnavailable
		}
		q := sqlcgen.New(tx)
		// 尚未選房，排他檢查不排除任何隊伍。
		if err := checkActivity(ctx, q, uuid.Nil, fresh.AccountID); err != nil {
			return err
		}
		actor, err := m.applicantIdentity(ctx, tx, fresh, true)
		if err != nil {
			return err
		}
		filter := sqlcgen.ListQuickJoinCandidatesParams{
			CharacterJob: char.JobClassID, CharacterLevel: char.Level, Linked: actor.DiscordLinked,
			Status: ptrString(f.Status), Kind: ptrString(f.Kind), Type: ptrString(f.Type),
			TargetName: f.TargetName, JobClassID: f.JobClassID, Level: f.Level,
			AccountID: fresh.AccountID, KickLimit: kickLimit,
		}
		ids, err := q.ListQuickJoinCandidates(ctx, filter)
		if err != nil {
			return fmt.Errorf("party.QuickJoin: 查詢候選隊伍失敗: %w", err)
		}
		if len(ids) == 0 {
			return ErrNoCompatibleSlot
		}
		if err := q.SaveQuickJoinLocks(ctx); err != nil {
			return err
		}
		for _, id := range ids {
			filter.PartyID = &id
			result, err := m.tryQuickJoin(ctx, tx, actor, char, filter)
			if err == nil {
				out = result
				return nil
			}
			if !errors.Is(err, ErrNoCompatibleSlot) && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrKickLimitReached) {
				return err
			}
			// 保留帳號與角色鎖，釋放這一輪的隊伍鎖，避免下一間的 ID 較小而逆序上鎖。
			if err := q.ResetQuickJoinLocks(ctx); err != nil {
				return err
			}
		}
		return ErrNoCompatibleSlot
	})
	if err != nil {
		return QuickJoinResult{}, err
	}
	return out, nil
}

func (m *Module) tryQuickJoin(ctx context.Context, tx db.Tx, actor domain.ApplicantIdentity, char identity.Character, filter sqlcgen.ListQuickJoinCandidatesParams) (QuickJoinResult, error) {
	q := sqlcgen.New(tx)
	id := *filter.PartyID
	affected, err := affectedParties(ctx, q, id, []uuid.UUID{char.AccountID}, true)
	if err != nil {
		return QuickJoinResult{}, err
	}
	room, err := m.lockPartySet(ctx, tx, affected, id, char.AccountID)
	if err != nil {
		return QuickJoinResult{}, err
	}
	if !room.Policy.QuickJoinAllowed(domain.Status(room.Status), room.RequiresPassword, room.RequiresApproval) {
		return QuickJoinResult{}, ErrNoCompatibleSlot
	}
	if err := room.Policy.CheckApplicant(actor, room.AllowUnlinked); err != nil {
		return QuickJoinResult{}, ErrNoCompatibleSlot
	}
	// 等鎖時目標、席位或入隊限制可能改變。重讀必須使用原篩選，不能只檢查有空位。
	matches, err := q.ListQuickJoinCandidates(ctx, filter)
	if err != nil {
		return QuickJoinResult{}, err
	}
	if len(matches) == 0 {
		return QuickJoinResult{}, ErrNoCompatibleSlot
	}
	if err := checkKickLimit(ctx, q, id, char.AccountID); err != nil {
		return QuickJoinResult{}, err
	}
	if err := ensureAffectedUnchanged(ctx, q, affected, id, char.AccountID); err != nil {
		return QuickJoinResult{}, err
	}
	memberID, err := uuid.NewV7()
	if err != nil {
		return QuickJoinResult{}, fmt.Errorf("party.QuickJoin: 產生成員 ID 失敗: %w", err)
	}
	slotID, err := m.acceptApplication(ctx, tx, acceptRequest{
		party: room, policy: room.Policy, affected: affected, memberID: memberID, applicant: applicantOf(char), auto: true,
	})
	if err != nil {
		return QuickJoinResult{}, err
	}
	return QuickJoinResult{PartyID: id, SlotID: slotID}, nil
}
