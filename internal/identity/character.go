// 用途：角色管理、切換目前角色與更新 PIN 的寫入用例：
// CreateCharacter（建立會員角色；帳號沒有啟用角色時成為主角色與目前角色）、UpdateCharacter（更新角色資料或停用／啟用）、
// DeleteCharacter（軟刪除角色）、SwitchSessionCharacter（切換目前使用角色並設為主角色）、
// UpdatePIN（設定或變更會員 PIN，成功後撤銷帳號所有 session）。

package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/iconfile"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// CreateCharacterInput 是建立會員角色的輸入。
type CreateCharacterInput struct {
	PlayerCode string
	Name       string
	JobClassID int16
	Level      int
	IconBase64 *string
	// ImageQuotaSubject 是圖示上傳額度的來源 IP 識別值。
	ImageQuotaSubject string
}

// UpdateCharacterInput 是部分更新角色的輸入，使用三態 Optional 區分省略、null 與新值。
type UpdateCharacterInput struct {
	CharacterID uuid.UUID
	Name        opt.Optional[string]
	PlayerCode  opt.Optional[string]
	JobClassID  opt.Optional[int16]
	Level       opt.Optional[int]
	IsActive    opt.Optional[bool]
	IconBase64  opt.Optional[string]
	// ImageQuotaSubject 是圖示上傳額度的來源 IP 識別值。
	ImageQuotaSubject string
}

// CreateCharacter 建立新的會員角色。帳號沒有任何啟用角色時，新角色成為主要角色，也成為目前 session 的目前角色；
// 否則不改變主要角色與目前角色。
func (m *Module) CreateCharacter(ctx context.Context, p principal.Principal, in CreateCharacterInput) (Character, error) {
	if !p.HasSession() {
		return Character{}, apperr.ErrSessionRequired
	}
	playerCode, err := normalizePlayerCode(in.PlayerCode)
	if err != nil {
		return Character{}, err
	}
	prof, err := validateRequiredProfile(&in.Name, &in.JobClassID, &in.Level)
	if err != nil {
		return Character{}, err
	}
	icon, err := iconfile.Prepare(ctx, in.IconBase64, m.imageQuota, in.ImageQuotaSubject, ErrProfileInvalid)
	if err != nil {
		return Character{}, err
	}
	ids, err := newIDs(1)
	if err != nil {
		return Character{}, err
	}
	characterID := ids[0]

	var (
		out             Character
		selectedCurrent bool
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = Character{}
		selectedCurrent = false

		q := sqlcgen.New(tx)
		acc, err := lockCaller(ctx, q, p)
		if err != nil {
			return err
		}
		if err := canManageMemberCharacters(principal.Kind(acc.Kind)); err != nil {
			return err
		}
		chars, err := q.ListCharactersByAccountForUpdate(ctx, p.AccountID)
		if err != nil {
			return fmt.Errorf("identity.CreateCharacter: 鎖定角色失敗: %w", err)
		}
		if err := checkPlayerCodeAvailable(ctx, q, &playerCode); err != nil {
			return err
		}
		firstActive := !hasActiveCharacter(chars)
		now := m.clock.Now()
		err = q.CreateCharacter(ctx, sqlcgen.CreateCharacterParams{
			ID:         characterID,
			AccountID:  p.AccountID,
			PlayerCode: &playerCode,
			Name:       prof.name,
			JobClassID: prof.jobClassID,
			Level:      prof.level,
			IsPrimary:  firstActive,
			CreatedAt:  now,
		})
		if mapped := mapCharacterConstraintErr(err); mapped != nil {
			return mapped
		}
		if err != nil {
			return fmt.Errorf("identity.CreateCharacter: 建立角色失敗: %w", err)
		}
		selectedCurrent = firstActive
		out = Character{
			ID:         characterID,
			AccountID:  p.AccountID,
			PlayerCode: &playerCode,
			Name:       prof.name,
			JobClassID: prof.jobClassID,
			Level:      prof.level,
			IsPrimary:  firstActive,
			IsActive:   true,
			CreatedAt:  now,
			UpdatedAt:  now,
		}
		if icon != nil {
			if _, err := writeCharacterIcon(ctx, q, characterID, icon); err != nil {
				return err
			}
			return loadIconVersion(ctx, q, &out)
		}
		return nil
	})
	if err != nil {
		return Character{}, err
	}
	if selectedCurrent {
		// 角色已建立，選角失敗仍回報成功，之後可再切換。
		if _, err := m.sessions.selectCharacter(context.WithoutCancel(ctx), p, out.ID, out.CreatedAt); err != nil {
			m.logger.WarnContext(ctx, "設定第一個角色為目前角色失敗",
				slog.String("account_id", p.AccountID.String()), slog.Any("error", err))
		}
	}
	return out, nil
}

// UpdateCharacter 部分更新指定角色；訪客僅可更新自己角色的名稱、職業、等級與頭像，會員可額外修改玩家代碼與停用狀態。
func (m *Module) UpdateCharacter(ctx context.Context, p principal.Principal, in UpdateCharacterInput) (Character, error) {
	if !p.HasSession() {
		return Character{}, apperr.ErrSessionRequired
	}
	var icon *iconfile.Image
	if raw, ok := in.IconBase64.Value(); ok {
		if _, err := validateCharacterPatch(in.Name, in.PlayerCode, in.JobClassID, in.Level, in.IsActive); err != nil {
			return Character{}, err
		}
		var err error
		icon, err = iconfile.Prepare(ctx, &raw, m.imageQuota, in.ImageQuotaSubject, ErrProfileInvalid)
		if err != nil {
			return Character{}, err
		}
	}

	var (
		out         Character
		deactivated bool
	)
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = Character{}
		deactivated = false

		q := sqlcgen.New(tx)
		acc, err := lockCharacterEditor(ctx, q, p)
		if err != nil {
			return err
		}
		if err := canUpdateCharacterFields(principal.Kind(acc.Kind), in.PlayerCode.IsSet(), in.IsActive.IsSet()); err != nil {
			return err
		}
		patch, err := validateCharacterPatch(in.Name, in.PlayerCode, in.JobClassID, in.Level, in.IsActive)
		if err != nil {
			return err
		}
		chars, err := q.ListCharactersByAccountForUpdate(ctx, p.AccountID)
		if err != nil {
			return fmt.Errorf("identity.UpdateCharacter: 鎖定角色失敗: %w", err)
		}
		target, found := findCharacterInSlice(chars, in.CharacterID)
		if !found || target.RemovedAt != nil {
			return ErrCharacterNotFound
		}

		now := m.clock.Now()
		newPlayerCode := patch.playerCode.Apply(target.PlayerCode)
		// 舊會員仍可停用角色；編輯資料或重新啟用時才需要補碼。
		reactivating, _ := patch.isActive.Value()
		editing := patch.name.IsSet() || patch.jobClassID.IsSet() || patch.level.IsSet() || in.IconBase64.IsSet()
		if principal.Kind(acc.Kind) == principal.KindMember && newPlayerCode == nil && (reactivating || editing) {
			return missingPlayerCode()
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
		var iconChanged bool
		if in.IconBase64.IsSet() {
			iconChanged, err = writeCharacterIcon(ctx, q, target.ID, icon)
			if err != nil {
				return err
			}
		}
		if !iconChanged && !deactivated && characterUnchanged(target, newPlayerCode, newName, newJobClassID, newLevel, newIsPrimary, newDeletedAt) {
			out = characterFromRow(target)
			return loadIconVersion(ctx, q, &out)
		}

		if !equalStringPtr(target.PlayerCode, newPlayerCode) {
			if err := checkPlayerCodeAvailable(ctx, q, newPlayerCode); err != nil {
				return err
			}
		}
		updated, err := q.UpdateCharacter(ctx, sqlcgen.UpdateCharacterParams{
			PlayerCode: newPlayerCode,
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
			if err := m.finishCharacterDeactivation(ctx, tx, target, otherActive); err != nil {
				return err
			}
		}
		out = characterFromRow(updated)
		if err := loadIconVersion(ctx, q, &out); err != nil {
			return err
		}
		return m.enqueueCharacterUpdated(ctx, tx, out)
	})
	if err != nil {
		return Character{}, err
	}
	if deactivated {
		m.clearSessionCharacter(ctx, p.AccountID, in.CharacterID)
	}
	return out, nil
}

// DeleteCharacter 不可逆軟刪除會員角色、釋放玩家代碼並清除圖示，不影響帳號登入。
func (m *Module) DeleteCharacter(ctx context.Context, p principal.Principal, characterID uuid.UUID) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}

	deactivated := false
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		deactivated = false

		q := sqlcgen.New(tx)
		acc, err := lockCharacterEditor(ctx, q, p)
		if err != nil {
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
		if target.RemovedAt != nil {
			return nil
		}
		var otherActive int
		if target.DeletedAt == nil {
			otherActive = countOtherActiveCharacters(chars, target.ID)
			if err := canDeactivateCharacter(target.IsPrimary, otherActive); err != nil {
				return err
			}
		}
		now := m.clock.Now()
		n, err := q.SoftDeleteCharacter(ctx, sqlcgen.SoftDeleteCharacterParams{
			DeletedAt: now,
			ID:        target.ID,
			AccountID: p.AccountID,
		})
		if err != nil {
			return fmt.Errorf("identity.DeleteCharacter: 刪除角色失敗: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("identity.DeleteCharacter: 刪除角色預期影響 1 筆，實際為 %d 筆", n)
		}
		if _, err := q.DeleteCharacterIcon(ctx, target.ID); err != nil {
			return fmt.Errorf("identity.DeleteCharacter: 清除角色圖示失敗: %w", err)
		}
		if target.DeletedAt == nil {
			if err := m.finishCharacterDeactivation(ctx, tx, target, otherActive); err != nil {
				return err
			}
			deactivated = true
			target.DeletedAt = &now
		}
		target.RemovedAt = &now
		target.PlayerCode = nil
		deleted := characterFromRow(target)
		deleted.IsPrimary = false
		deleted.IsActive = false
		return m.enqueueCharacterUpdated(ctx, tx, deleted)
	})
	if err != nil {
		return err
	}
	if deactivated {
		m.clearSessionCharacter(ctx, p.AccountID, characterID)
	}
	return nil
}

// 私訊依帳號共用，停用最後一個角色才一起離開，即使沒有 session 選著該角色。
func (m *Module) finishCharacterDeactivation(ctx context.Context, tx db.Tx, target sqlcgen.IdentityCharacter, otherActive int) error {
	if otherActive == 0 && m.messaging != nil {
		if err := m.messaging.LeaveDirectRooms(ctx, tx, target.AccountID); err != nil {
			return fmt.Errorf("identity: 停用最後一個角色時離開私訊失敗: %w", err)
		}
	}
	return nil
}

// clearSessionCharacter 在角色停用提交後取消選角。失敗只記 log：讀寫時都會用資料庫確認角色仍啟用。
func (m *Module) clearSessionCharacter(ctx context.Context, accountID, characterID uuid.UUID) {
	if err := m.sessions.clearCharacter(context.WithoutCancel(ctx), accountID, characterID); err != nil {
		m.logger.WarnContext(ctx, "清除停用角色的選角失敗",
			slog.String("account_id", accountID.String()), slog.Any("error", err))
	}
}

// SwitchSessionCharacter 把角色設為帳號的主要角色，提交後切換目前 session 使用的角色。
// 只完成前半時回錯誤，重送同一個請求即可補完。
func (m *Module) SwitchSessionCharacter(ctx context.Context, p principal.Principal, characterID uuid.UUID) (Character, error) {
	if !p.HasSession() {
		return Character{}, apperr.ErrSessionRequired
	}

	var (
		out        Character
		selectedAt time.Time
	)
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = Character{}

		q := sqlcgen.New(tx)
		acc, err := lockCaller(ctx, q, p)
		if err != nil {
			return err
		}
		chars, err := q.ListCharactersByAccountForUpdate(ctx, p.AccountID)
		if err != nil {
			return fmt.Errorf("identity.SwitchSessionCharacter: 鎖定角色失敗: %w", err)
		}
		target, found := findCharacterInSlice(chars, characterID)
		if !found || target.RemovedAt != nil {
			return ErrCharacterNotFound
		}
		if err := canSelectCharacter(target.DeletedAt != nil); err != nil {
			return err
		}
		if principal.Kind(acc.Kind) == principal.KindMember && target.PlayerCode == nil {
			return missingPlayerCode()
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
		selectedAt = now
		out = characterFromRow(updated)
		return loadIconVersion(ctx, q, &out)
	})
	if err != nil {
		return Character{}, err
	}
	selected, err := m.sessions.selectCharacter(context.WithoutCancel(ctx), p, characterID, selectedAt)
	if err != nil {
		return Character{}, err
	}
	if !selected {
		return Character{}, apperr.ErrSessionRequired
	}
	return out, nil
}

// errPINSetConcurrently 表示交易外讀到帳號沒有 PIN，取得帳號鎖時已被其他請求設定。
var errPINSetConcurrently = errors.New("identity: PIN 已被並發設定")

// UpdatePINInput 是設定或變更 PIN 的輸入。第一次設定必須提供 AccountName，之後不可變更；
// 帳號已有 PIN 時必須提供 CurrentPIN。IP 用於 PIN 錯誤節流。
type UpdatePINInput struct {
	AccountName *string
	PIN         string
	CurrentPIN  *string
	IP          netip.Addr
}

// UpdatePIN 設定或變更會員帳號的快速登入 PIN，回傳是否撤銷了帳號的 session。
// 帳號已有 PIN 時先驗證舊 PIN（套用與快速登入共用的 PIN 錯誤節流），通過後撤銷帳號所有 session（包含目前這個），必須重新登入；
// 第一次設定時一併設定註冊帳號，不需要舊 PIN，也不撤銷 session。
func (m *Module) UpdatePIN(ctx context.Context, p principal.Principal, in UpdatePINInput) (bool, error) {
	changed, err := m.updatePIN(ctx, p, in)
	if errors.Is(err, errPINSetConcurrently) {
		// 交易外讀到沒有 PIN、取得帳號鎖時已被並發設定，這次沒有預扣節流；重跑一次，交易外會讀到新的雜湊並先預扣再驗證。
		changed, err = m.updatePIN(ctx, p, in)
		if errors.Is(err, errPINSetConcurrently) {
			return false, fmt.Errorf("identity.UpdatePIN: 重跑時 PIN 仍被並發變更: %w", err)
		}
	}
	return changed, err
}

func (m *Module) updatePIN(ctx context.Context, p principal.Principal, in UpdatePINInput) (bool, error) {
	if !p.HasSession() {
		return false, apperr.ErrSessionRequired
	}
	if err := validatePIN(in.PIN); err != nil {
		return false, err
	}

	// 舊 PIN 的節流、驗證都在交易外完成，錯誤嘗試不開啟寫入交易。
	ipKey := httpx.ClientKey(in.IP)
	currentHash, err := sqlcgen.New(m.pool).FindPINUpdateTarget(ctx, sqlcgen.FindPINUpdateTargetParams{
		AccountID: p.AccountID, Kind: string(p.Kind),
	})
	if db.IsNoRows(err) {
		return false, apperr.ErrSessionRequired
	}
	if err != nil {
		return false, fmt.Errorf("identity.UpdatePIN: 讀取目前 PIN 失敗: %w", err)
	}
	var (
		attempt      pinAttempt
		keepAttempt  bool
		verifiedHash string
	)
	if currentHash != nil {
		if err := validateCurrentPIN(in.CurrentPIN); err != nil {
			return false, err
		}
		att, wait, layer, allowed := m.pinThrottle.reserve(ctx, ipKey, p.AccountID)
		if !allowed {
			m.observePINThrottled(layer)
			m.logger.WarnContext(ctx, "變更 PIN 因 PIN 錯誤節流被拒絕",
				slog.String("account_id", p.AccountID.String()),
				slog.String("ip", ipKey),
				slog.String("throttled_layer", layer),
			)
			return false, ErrTooManyAttempts.WithRetryAfter(wait)
		}
		attempt = att
		// 舊 PIN 驗證通過後，任何結束方式（含錯誤與 panic）都退回預扣
		keepAttempt = true
		defer func() {
			if !keepAttempt {
				m.pinThrottle.release(ctx, attempt)
			}
		}()
		matched, err := crypto.VerifyPIN(*in.CurrentPIN, m.pinPepper, *currentHash)
		if err != nil {
			return false, err
		}
		if !matched {
			return false, m.recordFailedPINAttempt(ctx, attempt, ipKey, p.AccountID)
		}
		verifiedHash = *currentHash
		keepAttempt = false
		if in.AccountName != nil {
			return false, invalidAccountName("設定後不能變更")
		}
	}
	// 舊 PIN 驗證通過（或第一次設定）後才雜湊新 PIN，錯誤的舊 PIN 不消耗雜湊成本。
	pinHash, err := crypto.HashPIN(in.PIN, m.pinPepper)
	if err != nil {
		return false, err
	}
	// 變更 PIN 前先撤銷全部登入：反過來做的話，PIN 已變更而 Redis 剛好中斷，用舊 PIN 登入的裝置會繼續有效。
	if verifiedHash != "" {
		revoked, err := m.sessions.revoke(context.WithoutCancel(ctx), p.AccountID, uuid.Nil)
		if err != nil {
			return false, err
		}
		m.closeRevoked(context.WithoutCancel(ctx), revoked)
		if !slices.Contains(revoked, p.SessionID) {
			return false, apperr.ErrSessionRequired
		}
	}

	var (
		recheckPINFailed bool
		changed          bool
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		recheckPINFailed = false
		changed = false

		q := sqlcgen.New(tx)
		acc, err := lockCaller(ctx, q, p)
		if err != nil {
			return err
		}
		if err := canUpdatePIN(principal.Kind(acc.Kind)); err != nil {
			return err
		}
		// 交易外讀到沒有 PIN、取得帳號鎖時已被並發設定：這次沒有預扣節流，交由呼叫端重跑。
		if acc.PinHash != nil && verifiedHash == "" {
			return errPINSetConcurrently
		}
		// 交易外已驗過舊 PIN 並預扣節流，之後 PIN 被並發變更時以最新雜湊重驗（節流在交易外更新）。
		if acc.PinHash != nil && *acc.PinHash != verifiedHash {
			matched, err := crypto.VerifyPIN(*in.CurrentPIN, m.pinPepper, *acc.PinHash)
			if err != nil {
				return err
			}
			if !matched {
				recheckPINFailed = true
				return ErrInvalidCredentials
			}
		}
		if acc.PinHash == nil {
			return setAccountLogin(ctx, q, p.AccountID, in.AccountName, pinHash)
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
		changed = true
		return nil
	})
	keepAttempt = recheckPINFailed
	if errors.Is(err, errPINSetConcurrently) {
		return false, err
	}
	if err != nil {
		if recheckPINFailed {
			return false, m.recordFailedPINAttempt(ctx, attempt, ipKey, p.AccountID)
		}
		return false, err
	}
	if verifiedHash != "" {
		m.pinThrottle.resetSourceAccount(ctx, ipKey, p.AccountID)
		// 第一次撤銷後、新 PIN 提交前，可能有人用舊 PIN 登入並通過複查，所以再撤銷一次。
		// 失敗時新 PIN 已生效，仍回錯誤，不讓使用者以為其他裝置都已登出。
		if err := m.revokeSessions(ctx, p.AccountID, uuid.Nil); err != nil {
			return false, err
		}
	}
	return changed, nil
}

// setAccountLogin 為沒有快速登入的會員同時設定註冊帳號與 PIN，撞號時兩者都不寫入，也不撤銷 session。
func setAccountLogin(ctx context.Context, q *sqlcgen.Queries, accountID uuid.UUID, rawName *string, pinHash string) error {
	if rawName == nil {
		return invalidAccountName("第一次設定 PIN 時必須提供")
	}
	accountName, err := NormalizeAccountName(*rawName)
	if err != nil {
		return err
	}
	if err := claimAccountName(ctx, q, accountName); err != nil {
		return err
	}
	n, err := q.SetAccountLogin(ctx, sqlcgen.SetAccountLoginParams{ID: accountID, AccountName: accountName, PinHash: pinHash})
	if mapped := mapAccountNameConstraintErr(err); mapped != nil {
		return mapped
	}
	if err != nil {
		return fmt.Errorf("identity.UpdatePIN: 設定註冊帳號失敗: %w", err)
	}
	if n != 1 {
		return fmt.Errorf("identity.UpdatePIN: 設定註冊帳號預期影響 1 筆，實際為 %d 筆", n)
	}
	return nil
}

// writeCharacterIcon 僅在鎖定所屬角色後呼叫。重複上傳或清除不存在的圖示不觸發角色更新。
func writeCharacterIcon(ctx context.Context, q *sqlcgen.Queries, id uuid.UUID, icon *iconfile.Image) (bool, error) {
	var n int64
	var err error
	if icon == nil {
		n, err = q.DeleteCharacterIcon(ctx, id)
	} else {
		n, err = q.PutCharacterIcon(ctx, sqlcgen.PutCharacterIconParams{
			CharacterID: id, ContentType: icon.ContentType, Data: icon.Data,
		})
	}
	if err != nil {
		return false, fmt.Errorf("identity: 寫入角色圖示失敗: %w", err)
	}
	return n != 0, nil
}

func loadIconVersion(ctx context.Context, q *sqlcgen.Queries, ch *Character) error {
	if !ch.IsActive {
		return nil
	}
	version, err := q.GetCharacterIconVersion(ctx, ch.ID)
	if db.IsNoRows(err) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("identity: 讀取圖示版本失敗: %w", err)
	}
	ch.IconVersion = &version
	return nil
}

// 角色異動不改帳號主鍵，只取 NO KEY UPDATE，不擋住其他交易對帳號的外鍵檢查。
func lockCharacterEditor(ctx context.Context, q *sqlcgen.Queries, p principal.Principal) (sqlcgen.LockAccountsForUpdateRow, error) {
	accounts, err := lockAccountsNoKeyUpdate(ctx, q, []uuid.UUID{p.AccountID})
	if err != nil {
		return sqlcgen.LockAccountsForUpdateRow{}, err
	}
	return verifyLockedCaller(p, accounts)
}

// lockCaller 鎖定呼叫者的帳號並重驗狀態。
func lockCaller(ctx context.Context, q *sqlcgen.Queries, p principal.Principal) (sqlcgen.LockAccountsForUpdateRow, error) {
	accounts, err := lockAccountsMap(ctx, q, p.AccountID)
	if err != nil {
		return sqlcgen.LockAccountsForUpdateRow{}, err
	}
	return verifyLockedCaller(p, accounts)
}

// verifyLockedCaller 從已鎖定的帳號取回呼叫者。帳號已結束、已合併，或種類與 session 不同時須重新登入：
// 訪客升級成會員後，殘留的訪客 session 不能取得會員權限。
func verifyLockedCaller(p principal.Principal, accounts map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow) (sqlcgen.LockAccountsForUpdateRow, error) {
	acc, ok := accounts[p.AccountID]
	if !ok || acc.GuestExpiredAt != nil || acc.MergedInto != nil || principal.Kind(acc.Kind) != p.Kind {
		return sqlcgen.LockAccountsForUpdateRow{}, apperr.ErrSessionRequired
	}
	return acc, nil
}

func findCharacterInSlice(chars []sqlcgen.IdentityCharacter, id uuid.UUID) (sqlcgen.IdentityCharacter, bool) {
	for _, c := range chars {
		if c.ID == id {
			return c, true
		}
	}
	return sqlcgen.IdentityCharacter{}, false
}

func hasActiveCharacter(chars []sqlcgen.IdentityCharacter) bool {
	for _, c := range chars {
		if c.DeletedAt == nil {
			return true
		}
	}
	return false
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

// checkPlayerCodeAvailable 只在申領新代碼的交易內呼叫。直接等唯一索引拒絕會讓資料庫日誌記下鍵值。
// 等鎖和讀取須分成兩個敘述，才能在 READ COMMITTED 看見前一位申領者已提交的資料。
func checkPlayerCodeAvailable(ctx context.Context, q *sqlcgen.Queries, code *string) error {
	if code == nil {
		return missingPlayerCode()
	}
	if err := q.LockPlayerCodes(ctx, []string{*code}); err != nil {
		return fmt.Errorf("identity: 鎖定玩家代碼失敗: %w", err)
	}
	taken, err := q.IsPlayerCodeTaken(ctx, *code)
	if err != nil {
		return fmt.Errorf("identity: 查詢玩家代碼占用狀態失敗: %w", err)
	}
	if taken {
		return ErrPlayerCodeTaken
	}
	return nil
}

func mapCharacterConstraintErr(err error) error {
	if db.IsUniqueViolation(err, "characters_player_code_uq") {
		return ErrPlayerCodeTaken
	}
	if db.IsForeignKeyViolation(err, "characters_job_class_id_fk") {
		return errUnknownJobClass()
	}
	return nil
}

func characterUnchanged(
	target sqlcgen.IdentityCharacter,
	playerCode *string,
	name string,
	jobClassID int16,
	lvl int16,
	isPrimary bool,
	deletedAt *time.Time,
) bool {
	return equalStringPtr(target.PlayerCode, playerCode) &&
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
