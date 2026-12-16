// 用途：角色管理、切換目前角色與更新 PIN 的寫入用例：
// CreateCharacter（建立會員角色）、UpdateCharacter（更新角色資料或停用／啟用）、
// DeleteCharacter（軟刪除角色）、SwitchSessionCharacter（切換目前使用角色並設為主角色）、
// UpdatePIN（設定或覆蓋會員 PIN）。

package identity

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// CreateCharacterInput 是建立會員角色的輸入。
type CreateCharacterInput struct {
	Code       string
	Name       string
	JobClassID int16
	Level      int
}

// UpdateCharacterInput 是部分更新角色的輸入，使用三態 Optional 區分省略、null 與新值。
type UpdateCharacterInput struct {
	CharacterID uuid.UUID
	Name        opt.Optional[string]
	Code        opt.Optional[string]
	JobClassID  opt.Optional[int16]
	Level       opt.Optional[int]
	IsActive    opt.Optional[bool]
}

// CreateCharacter 建立新的會員角色（不設為主要角色）。
func (m *Module) CreateCharacter(ctx context.Context, p principal.Principal, in CreateCharacterInput) (Character, error) {
	if !p.HasSession() {
		return Character{}, apperr.ErrSessionRequired
	}
	code, err := NormalizeCode(in.Code)
	if err != nil {
		return Character{}, err
	}
	prof, err := validateRequiredProfile(&in.Name, &in.JobClassID, &in.Level)
	if err != nil {
		return Character{}, err
	}
	ids, err := newIDs(1)
	if err != nil {
		return Character{}, err
	}
	characterID := ids[0]

	var (
		out          Character
		staleSession uuid.UUID
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = Character{}
		staleSession = uuid.Nil

		q := sqlcgen.New(tx)
		acc, _, stale, err := m.lockAccountAndVerifySession(ctx, q, p)
		if err != nil {
			staleSession = stale
			return err
		}
		if err := canManageMemberCharacters(principal.Kind(acc.Kind)); err != nil {
			return err
		}
		now := m.clock.Now()
		err = q.CreateCharacter(ctx, sqlcgen.CreateCharacterParams{
			ID:         characterID,
			AccountID:  p.AccountID,
			Code:       &code,
			Name:       prof.name,
			JobClassID: prof.jobClassID,
			Level:      prof.level,
			CreatedAt:  now,
		})
		if mapped := mapCharacterConstraintErr(err); mapped != nil {
			return mapped
		}
		if err != nil {
			return fmt.Errorf("identity.CreateCharacter: 建立角色失敗: %w", err)
		}
		out = Character{
			ID:         characterID,
			AccountID:  p.AccountID,
			Code:       &code,
			Name:       prof.name,
			JobClassID: prof.jobClassID,
			Level:      prof.level,
			IsPrimary:  false,
			IsActive:   true,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		return nil
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return Character{}, err
	}
	return out, nil
}

// UpdateCharacter 部分更新指定角色；訪客僅可更新自己角色的名稱、職業與等級，會員可額外修改代碼與停用狀態。
func (m *Module) UpdateCharacter(ctx context.Context, p principal.Principal, in UpdateCharacterInput) (Character, error) {
	if !p.HasSession() {
		return Character{}, apperr.ErrSessionRequired
	}

	var (
		out                Character
		staleSession       uuid.UUID
		invalidateSessions bool
	)
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = Character{}
		staleSession = uuid.Nil
		invalidateSessions = false

		q := sqlcgen.New(tx)
		acc, _, stale, err := m.lockCharacterEditor(ctx, q, p)
		if err != nil {
			staleSession = stale
			return err
		}
		if err := canUpdateCharacterFields(principal.Kind(acc.Kind), in.Code.IsSet(), in.IsActive.IsSet()); err != nil {
			return err
		}
		patch, err := validateCharacterPatch(in.Name, in.Code, in.JobClassID, in.Level, in.IsActive)
		if err != nil {
			return err
		}
		chars, err := q.ListCharactersByAccountForUpdate(ctx, p.AccountID)
		if err != nil {
			return fmt.Errorf("identity.UpdateCharacter: 鎖定角色失敗: %w", err)
		}
		target, found := findCharacterInSlice(chars, in.CharacterID)
		if !found {
			return ErrCharacterNotFound
		}

		now := m.clock.Now()
		newCode := target.Code
		if v, ok := patch.code.Value(); ok {
			newCode = &v
		}
		newName := target.Name
		if v, ok := patch.name.Value(); ok {
			newName = v
		}
		newJobClassID := target.JobClassID
		if v, ok := patch.jobClassID.Value(); ok {
			newJobClassID = v
		}
		newLevel := target.Level
		if v, ok := patch.level.Value(); ok {
			newLevel = v
		}
		newIsPrimary := target.IsPrimary
		newDeletedAt := target.DeletedAt
		deactivated := false
		var otherActive int
		if active, ok := patch.isActive.Value(); ok {
			if !active && target.DeletedAt == nil {
				otherActive = countOtherActiveCharacters(chars, target.ID)
				if err := canDeactivateCharacter(target.IsPrimary, otherActive); err != nil {
					return err
				}
				newDeletedAt = &now
				newIsPrimary = false
				deactivated = true
			} else if active && target.DeletedAt != nil {
				// 重新啟用角色不自動設為主角色，避免違反每帳號最多一個未刪除主角色的唯一約束。
				newDeletedAt = nil
				newIsPrimary = false
			}
		}
		if !deactivated && characterUnchanged(target, newCode, newName, newJobClassID, newLevel, newIsPrimary, newDeletedAt) {
			out = characterFromRow(target)
			return nil
		}

		updated, err := q.UpdateCharacter(ctx, sqlcgen.UpdateCharacterParams{
			Code:       newCode,
			Name:       newName,
			JobClassID: newJobClassID,
			Level:      newLevel,
			IsPrimary:  newIsPrimary,
			UpdatedAt:  now,
			DeletedAt:  newDeletedAt,
			ID:         target.ID,
			AccountID:  p.AccountID,
		})
		if mapped := mapCharacterConstraintErr(err); mapped != nil {
			return mapped
		}
		if err != nil {
			return fmt.Errorf("identity.UpdateCharacter: 更新角色失敗: %w", err)
		}
		if deactivated {
			invalidateSessions, err = m.finishCharacterDeactivation(ctx, tx, target, otherActive)
			if err != nil {
				return err
			}
		}
		out = characterFromRow(updated)
		return m.enqueueCharacterUpdated(ctx, tx, out)
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return Character{}, err
	}
	if invalidateSessions {
		m.forgetAndBroadcastAccountInvalidated(ctx, p.AccountID)
	}
	return out, nil
}

// DeleteCharacter 軟刪除會員角色；重複刪除已停用的角色具冪等性。
func (m *Module) DeleteCharacter(ctx context.Context, p principal.Principal, characterID uuid.UUID) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}

	var (
		staleSession       uuid.UUID
		invalidateSessions bool
	)
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		staleSession = uuid.Nil
		invalidateSessions = false

		q := sqlcgen.New(tx)
		acc, _, stale, err := m.lockCharacterEditor(ctx, q, p)
		if err != nil {
			staleSession = stale
			return err
		}
		if err := canManageMemberCharacters(principal.Kind(acc.Kind)); err != nil {
			return err
		}
		chars, err := q.ListCharactersByAccountForUpdate(ctx, p.AccountID)
		if err != nil {
			return fmt.Errorf("identity.DeleteCharacter: 鎖定角色失敗: %w", err)
		}
		target, found := findCharacterInSlice(chars, characterID)
		if !found {
			return ErrCharacterNotFound
		}
		if target.DeletedAt != nil {
			return nil
		}
		otherActive := countOtherActiveCharacters(chars, target.ID)
		if err := canDeactivateCharacter(target.IsPrimary, otherActive); err != nil {
			return err
		}
		now := m.clock.Now()
		n, err := q.SoftDeleteCharacter(ctx, sqlcgen.SoftDeleteCharacterParams{
			DeletedAt: &now,
			ID:        target.ID,
			AccountID: p.AccountID,
		})
		if err != nil {
			return fmt.Errorf("identity.DeleteCharacter: 停用角色失敗: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("identity.DeleteCharacter: 停用角色預期影響 1 筆，實際為 %d 筆", n)
		}
		invalidateSessions, err = m.finishCharacterDeactivation(ctx, tx, target, otherActive)
		if err != nil {
			return err
		}
		deleted := characterFromRow(target)
		deleted.IsPrimary = false
		deleted.IsActive = false
		deleted.DeletedAt = &now
		return m.enqueueCharacterUpdated(ctx, tx, deleted)
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return err
	}
	if invalidateSessions {
		m.forgetAndBroadcastAccountInvalidated(ctx, p.AccountID)
	}
	return nil
}

// 私訊依帳號共用，停用最後一個角色才一起離開，即使沒有 session 選著該角色。
func (m *Module) finishCharacterDeactivation(ctx context.Context, tx db.Tx, target sqlcgen.IdentityCharacter, otherActive int) (bool, error) {
	cleared, err := sqlcgen.New(tx).ClearSessionsCurrentCharacter(ctx, sqlcgen.ClearSessionsCurrentCharacterParams{
		AccountID:   target.AccountID,
		CharacterID: &target.ID,
	})
	if err != nil {
		return false, fmt.Errorf("identity: 清除 session 目前角色失敗: %w", err)
	}
	if otherActive == 0 && m.messaging != nil {
		if err := m.messaging.LeaveDirectRooms(ctx, tx, target.AccountID); err != nil {
			return false, fmt.Errorf("identity: 停用最後一個角色時離開私訊失敗: %w", err)
		}
	}
	return cleared > 0, nil
}

// SwitchSessionCharacter 切換目前 session 使用的角色，並同步設為帳號的主要角色。
func (m *Module) SwitchSessionCharacter(ctx context.Context, p principal.Principal, characterID uuid.UUID) (Character, error) {
	if !p.HasSession() {
		return Character{}, apperr.ErrSessionRequired
	}

	var (
		out          Character
		staleSession uuid.UUID
	)
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = Character{}
		staleSession = uuid.Nil

		q := sqlcgen.New(tx)
		_, _, stale, err := m.lockAccountAndVerifySession(ctx, q, p)
		if err != nil {
			staleSession = stale
			return err
		}
		chars, err := q.ListCharactersByAccountForUpdate(ctx, p.AccountID)
		if err != nil {
			return fmt.Errorf("identity.SwitchSessionCharacter: 鎖定角色失敗: %w", err)
		}
		target, found := findCharacterInSlice(chars, characterID)
		if !found {
			return ErrCharacterNotFound
		}
		if err := canSelectCharacter(target.DeletedAt != nil); err != nil {
			return err
		}
		now := m.clock.Now()
		updated := target
		if !target.IsPrimary {
			if err := q.ClearPrimaryCharacter(ctx, sqlcgen.ClearPrimaryCharacterParams{
				UpdatedAt: now,
				AccountID: p.AccountID,
			}); err != nil {
				return fmt.Errorf("identity.SwitchSessionCharacter: 清除主要角色標記失敗: %w", err)
			}
			updated, err = q.SetPrimaryCharacter(ctx, sqlcgen.SetPrimaryCharacterParams{
				UpdatedAt: now,
				ID:        target.ID,
				AccountID: p.AccountID,
			})
			if db.IsNoRows(err) {
				return ErrCharacterUnavailable
			}
			if err != nil {
				return fmt.Errorf("identity.SwitchSessionCharacter: 設定主要角色失敗: %w", err)
			}
		}
		n, err := q.UpdateSessionCurrentCharacter(ctx, sqlcgen.UpdateSessionCurrentCharacterParams{
			CharacterID: &target.ID,
			ID:          p.SessionID,
			AccountID:   p.AccountID,
			Now:         now,
		})
		if err != nil {
			return fmt.Errorf("identity.SwitchSessionCharacter: 更新 session 目前角色失敗: %w", err)
		}
		if n != 1 {
			staleSession = p.SessionID
			return apperr.ErrSessionRequired
		}
		out = characterFromRow(updated)
		return nil
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return Character{}, err
	}
	m.forgetAndBroadcastAccountInvalidated(ctx, p.AccountID)
	return out, nil
}

// UpdatePIN 設定或覆蓋會員帳號的快速登入 PIN；成功後保留所有現有 session。
func (m *Module) UpdatePIN(ctx context.Context, p principal.Principal, rawPIN string) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	if err := validatePIN(rawPIN); err != nil {
		return err
	}
	pinHash, err := crypto.HashPIN(rawPIN, m.pinPepper)
	if err != nil {
		return err
	}

	var staleSession uuid.UUID
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		staleSession = uuid.Nil

		q := sqlcgen.New(tx)
		acc, _, stale, err := m.lockAccountAndVerifySession(ctx, q, p)
		if err != nil {
			staleSession = stale
			return err
		}
		if err := canUpdatePIN(principal.Kind(acc.Kind)); err != nil {
			return err
		}
		n, err := q.UpdateAccountPIN(ctx, sqlcgen.UpdateAccountPINParams{
			PinHash: &pinHash,
			ID:      p.AccountID,
		})
		if err != nil {
			return fmt.Errorf("identity.UpdatePIN: 更新 PIN 失敗: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("identity.UpdatePIN: 預期影響 1 筆，實際為 %d 筆", n)
		}
		return nil
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return err
	}
	return nil
}

// 角色異動不改帳號主鍵。等候私訊房間鎖時，允許會員合併檢查帳號外鍵。
func (m *Module) lockCharacterEditor(ctx context.Context, q *sqlcgen.Queries, p principal.Principal) (sqlcgen.LockAccountsForUpdateRow, *uuid.UUID, uuid.UUID, error) {
	accounts, err := lockAccountsNoKeyUpdate(ctx, q, []uuid.UUID{p.AccountID})
	if err != nil {
		return sqlcgen.LockAccountsForUpdateRow{}, nil, uuid.Nil, err
	}
	return m.verifyLockedCaller(ctx, q, p, accounts)
}

// lockAccountAndVerifySession 鎖定呼叫者的帳號，以取得鎖後的時間重驗 session。
func (m *Module) lockAccountAndVerifySession(
	ctx context.Context,
	q *sqlcgen.Queries,
	p principal.Principal,
) (sqlcgen.LockAccountsForUpdateRow, *uuid.UUID, uuid.UUID, error) {
	accounts, err := lockAccountsMap(ctx, q, p.AccountID)
	if err != nil {
		return sqlcgen.LockAccountsForUpdateRow{}, nil, uuid.Nil, err
	}
	return m.verifyLockedCaller(ctx, q, p, accounts)
}

// verifyLockedCaller 從已鎖定的帳號取回呼叫者，帳號已刪除或 session 過期時一併回傳要清除的快取 ID。
func (m *Module) verifyLockedCaller(
	ctx context.Context,
	q *sqlcgen.Queries,
	p principal.Principal,
	accounts map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow,
) (sqlcgen.LockAccountsForUpdateRow, *uuid.UUID, uuid.UUID, error) {
	acc, ok := accounts[p.AccountID]
	if !ok {
		return sqlcgen.LockAccountsForUpdateRow{}, nil, p.SessionID, apperr.ErrSessionRequired
	}
	characterID, stale, err := m.verifySessionAfterAccountLock(ctx, q, p)
	if err != nil {
		return sqlcgen.LockAccountsForUpdateRow{}, nil, stale, err
	}
	return acc, characterID, uuid.Nil, nil
}

// verifySessionAfterAccountLock 取得帳號鎖後才讀取時間，避免接受等候期間到期的 session。
func (m *Module) verifySessionAfterAccountLock(ctx context.Context, q *sqlcgen.Queries, p principal.Principal) (*uuid.UUID, uuid.UUID, error) {
	session, sessErr := q.FindActiveSessionByID(ctx, sqlcgen.FindActiveSessionByIDParams{
		ID:        p.SessionID,
		AccountID: p.AccountID,
		Now:       m.clock.Now(),
	})
	if db.IsNoRows(sessErr) {
		return nil, p.SessionID, apperr.ErrSessionRequired
	}
	if sessErr != nil {
		return nil, uuid.Nil, fmt.Errorf("identity: 檢查呼叫端 session 失敗: %w", sessErr)
	}
	return session.CurrentCharacterID, uuid.Nil, nil
}

func findCharacterInSlice(chars []sqlcgen.IdentityCharacter, id uuid.UUID) (sqlcgen.IdentityCharacter, bool) {
	for _, c := range chars {
		if c.ID == id {
			return c, true
		}
	}
	return sqlcgen.IdentityCharacter{}, false
}

func countOtherActiveCharacters(chars []sqlcgen.IdentityCharacter, excludeID uuid.UUID) int {
	n := 0
	for _, c := range chars {
		if c.ID != excludeID && c.DeletedAt == nil {
			n++
		}
	}
	return n
}

func mapCharacterConstraintErr(err error) error {
	if db.IsUniqueViolation(err, "characters_code_uq") {
		return ErrCodeTaken
	}
	if db.IsForeignKeyViolation(err, "characters_job_class_id_fk") {
		return errUnknownJobClass()
	}
	return nil
}

func characterUnchanged(
	target sqlcgen.IdentityCharacter,
	code *string,
	name string,
	jobClassID int16,
	lvl int16,
	isPrimary bool,
	deletedAt *time.Time,
) bool {
	return equalStringPtr(target.Code, code) &&
		target.Name == name &&
		target.JobClassID == jobClassID &&
		target.Level == lvl &&
		target.IsPrimary == isPrimary &&
		equalTimePtr(target.DeletedAt, deletedAt)
}

func equalStringPtr(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func equalTimePtr(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
