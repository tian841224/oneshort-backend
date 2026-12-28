// 用途：管理者修改隊伍設定。預約改即時時一併取得所有成員的活動排他，並取消受影響的申請。

package party

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// UpdateParty 在持有隊伍鎖的交易中驗證並套用變更，回傳該次寫入的詳情。
func (m *Module) UpdateParty(ctx context.Context, p principal.Principal, id uuid.UUID, patch domain.SettingsPatch) (Detail, error) {
	if !p.HasSession() {
		return Detail{}, apperr.ErrSessionRequired
	}
	var out Detail
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		// 先估計是否會轉即時以決定是否預先鎖定成員；實際判斷與所有時間欄位都以取得鎖後讀到的時間為準。
		prepareStart := patch.StartsNow(m.clock.Now())
		set := startSet{partyIDs: []uuid.UUID{id}}
		var err error
		if prepareStart {
			if _, err := precheckManagement(ctx, q, id, p, manageParty); err != nil {
				return err
			}
			set, err = loadStartSet(ctx, q, id)
			if err != nil {
				return err
			}
		}
		fresh, err := m.identity.LockSessionWithAccounts(ctx, tx, p, set.accounts)
		if err != nil {
			return err
		}
		if len(set.characterIDs) > 0 {
			chars, err := m.identity.LockCharacters(ctx, tx, set.characterIDs)
			if err != nil {
				return err
			}
			if len(chars) != len(set.characterIDs) {
				return ErrConcurrentChange
			}
		}
		locked, err := m.lockPartySet(ctx, tx, set.partyIDs, id, fresh.AccountID)
		if err != nil {
			return err
		}
		if _, err := locked.authorizeManagement(ctx, q, fresh.AccountID, manageParty); err != nil {
			return err
		}
		row, err := q.GetParty(ctx, id)
		if err != nil {
			return err
		}
		before, err := m.settingsSnapshot(row)
		if err != nil {
			return err
		}
		now := m.clock.Now()
		after, err := patch.Apply(before, now)
		if err != nil {
			return err
		}
		if patch.Type.IsSet() || patch.TargetRaidID.IsSet() || patch.TargetMapID.IsSet() || patch.TargetCustomName.IsSet() {
			if err := m.checkTargetReferences(ctx, tx, after); err != nil {
				return err
			}
		}
		if before.Timing != after.Timing {
			// 若等待期間才到達指定的開始時間，必須重新取得轉即時所需的帳號與隊伍鎖。
			if !prepareStart {
				return ErrConcurrentChange
			}
			if err := m.startParty(ctx, tx, q, id, set, now); err != nil {
				return err
			}
		}
		if err := m.saveSettings(ctx, tx, q, before, after, row.PasswordCiphertext, now); err != nil {
			return err
		}
		if _, err := m.finishPartyChange(ctx, tx, locked, patch.Hidden.Apply(nil), now); err != nil {
			return err
		}
		out, err = m.getParty(ctx, q, fresh, id)
		return err
	})
	if err != nil {
		return Detail{}, err
	}
	return out, nil
}

func (m *Module) settingsSnapshot(r sqlcgen.GetPartyRow) (domain.Snapshot, error) {
	s := domain.Snapshot{
		ID: r.ID, Kind: domain.Kind(r.Kind), Scope: domain.Scope(r.Scope), GuildID: r.GuildID, Timing: domain.Timing(r.Timing),
		ScheduledAt: r.ScheduledAt, ActiveUntil: r.ActiveUntil, Type: domain.Type(r.Type),
		TargetRaidID: r.TargetRaidID, TargetMapID: r.TargetMapID, TargetCustomName: r.TargetCustomName,
		Title: r.Title, Note: r.Note, Channel: r.Channel, RequiresPassword: r.RequiresPassword,
		RequiresApproval: r.RequiresApproval, AllowUnlinked: r.AllowUnlinked,
	}
	if r.RequiresPassword {
		pw, err := m.passwordKeys.Decrypt(r.PasswordCiphertext, r.ID[:])
		if err != nil {
			return domain.Snapshot{}, fmt.Errorf("party.UpdateParty: 解密隊伍密碼失敗: %w", err)
		}
		s.Password = string(pw)
	}
	return s, nil
}

func (m *Module) saveSettings(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, before, s domain.Snapshot, ciphertext []byte, now time.Time) error {
	if before.Password != s.Password {
		ciphertext = nil
		if s.RequiresPassword {
			encrypted, err := m.passwordKeys.Encrypt([]byte(s.Password), s.ID[:])
			if err != nil {
				return fmt.Errorf("party.UpdateParty: 加密隊伍密碼失敗: %w", err)
			}
			ciphertext = encrypted
		}
		if err := q.DeletePartyPasswordGrants(ctx, s.ID); err != nil {
			return err
		}
		if policyOf(string(s.Kind), string(s.Scope), string(s.Timing)).VisitorsAllowed() {
			if err := m.resetVisitPasswords(ctx, tx, s.ID, s.RequiresPassword); err != nil {
				return err
			}
		}
	}
	if !before.RequiresApproval && s.RequiresApproval && policyOf(string(s.Kind), string(s.Scope), string(s.Timing)).VisitorsAllowed() {
		if err := m.revokeVisitorChat(ctx, tx, s.ID); err != nil {
			return err
		}
	}
	err := q.UpdatePartySettings(ctx, sqlcgen.UpdatePartySettingsParams{
		ID: s.ID, Timing: string(s.Timing), ScheduledAt: s.ScheduledAt, ActiveUntil: s.ActiveUntil,
		Type: string(s.Type), TargetRaidID: s.TargetRaidID, TargetMapID: s.TargetMapID, TargetCustomName: s.TargetCustomName,
		Title: s.Title, Note: s.Note, Channel: s.Channel, RequiresPassword: s.RequiresPassword, PasswordCiphertext: ciphertext,
		RequiresApproval: s.RequiresApproval, AllowUnlinked: s.AllowUnlinked,
	})
	if err != nil {
		return mapTargetViolation(err, "party.UpdateParty: 更新隊伍失敗")
	}
	// 名稱已隨這次修改更新，通知仍使用申請人認得的原名稱。
	party := messaging.PartyRef{PartyID: s.ID, PartyTitle: before.Title}
	return m.cancelForSettings(ctx, tx, q, party, domain.PendingAfterSettings(before, s), now)
}

func (m *Module) cancelForSettings(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, party messaging.PartyRef, rule domain.PendingRule, now time.Time) error {
	if rule == domain.KeepPending {
		return nil
	}
	rows, err := q.ListPendingApplicants(ctx, party.PartyID)
	if err != nil {
		return err
	}
	if len(rows) == 0 {
		return nil
	}
	keep := map[uuid.UUID]bool{}
	if rule == domain.CancelUnlinked {
		accounts := make([]uuid.UUID, 0, len(rows))
		for _, a := range rows {
			accounts = append(accounts, a.AccountID)
		}
		linked, err := m.identity.ListDiscordAccountIDs(ctx, tx, accounts)
		if err != nil {
			return err
		}
		for _, account := range linked {
			keep[account] = true
		}
	}
	ids := make([]uuid.UUID, 0, len(rows))
	var notes []messaging.Notification
	for _, a := range rows {
		if !keep[a.AccountID] {
			ids = append(ids, a.ID)
			notes = append(notes, autoCancelledNote(a.AccountID, party, a.ID, domain.CancelSettingsChanged))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	cancelled, err := q.CancelApplicationsForSettings(ctx, sqlcgen.CancelApplicationsForSettingsParams{PartyID: party.PartyID, Ids: ids, DecidedAt: &now})
	if err != nil {
		return err
	}
	if len(cancelled) != len(ids) {
		return ErrConcurrentChange
	}
	return m.notify(ctx, tx, notes)
}

type startSet struct {
	actors                           []sqlcgen.ListStartActorsRow
	accounts, characterIDs, partyIDs []uuid.UUID
	members                          []uuid.UUID
}

func loadStartSet(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID) (startSet, error) {
	actors, err := q.ListStartActors(ctx, id)
	if err != nil {
		return startSet{}, err
	}
	set := startSet{actors: actors}
	for _, actor := range actors {
		set.accounts = append(set.accounts, actor.AccountID)
		if actor.IsMember {
			set.characterIDs = append(set.characterIDs, actor.CharacterID)
			set.members = append(set.members, actor.AccountID)
		}
	}
	set.partyIDs, err = affectedParties(ctx, q, id, set.members, true)
	return set, err
}

// 帳號、角色與隊伍全部鎖定後才決定哪些申請失效。成員、申請人或角色歸屬變動都要重算鎖定範圍。
func (m *Module) startParty(ctx context.Context, tx db.Tx, q *sqlcgen.Queries, id uuid.UUID, set startSet, now time.Time) error {
	current, err := loadStartSet(ctx, q, id)
	if err != nil {
		return err
	}
	if !slices.Equal(current.actors, set.actors) || !slices.Equal(current.partyIDs, set.partyIDs) {
		return ErrConcurrentChange
	}
	occupied, err := q.ListOccupiedElsewhere(ctx, sqlcgen.ListOccupiedElsewhereParams{PartyID: id, AccountIds: set.accounts})
	if err != nil {
		return err
	}
	for _, accountID := range set.members {
		if slices.Contains(occupied, accountID) {
			return ErrActivityConflict
		}
	}
	if err := q.MakePartyMembersExclusive(ctx, id); err != nil {
		if db.IsUniqueViolation(err, "party_members_exclusive_uq") {
			return ErrActivityConflict
		}
		return err
	}
	notes, err := cancelOtherApplications(ctx, q, id, set.members, set.partyIDs, now)
	if err != nil {
		return err
	}
	busy, err := cancelConflictingApplications(ctx, q, occupied, []uuid.UUID{id}, now)
	if err != nil {
		return err
	}
	return m.notify(ctx, tx, append(notes, busy...))
}
