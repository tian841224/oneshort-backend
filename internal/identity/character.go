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
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// CreateCharacterInput 是建立會員角色的輸入。
type CreateCharacterInput struct {
	Code       string
	PlayerCode string
	Name       string
	JobClassID int16
	Level      int
	// AvatarURL 是頭像連結；nil 表示不設定。
	AvatarURL *string
	// ImageQuotaSubject 是讀取頭像連結前扣 media_preview 額度的對象，由 handler 依來源 IP 算出。
	ImageQuotaSubject string
}

// UpdateCharacterInput 是部分更新角色的輸入，使用三態 Optional 區分省略、null 與新值。
type UpdateCharacterInput struct {
	CharacterID uuid.UUID
	Name        opt.Optional[string]
	Code        opt.Optional[string]
	PlayerCode  opt.Optional[string]
	JobClassID  opt.Optional[int16]
	Level       opt.Optional[int]
	IsActive    opt.Optional[bool]
	AvatarURL   opt.Optional[string]
	// ImageQuotaSubject 是讀取新頭像連結前扣 media_preview 額度的對象，由 handler 依來源 IP 算出。
	ImageQuotaSubject string
}

// CreateCharacter 建立新的會員角色。帳號沒有任何啟用角色時，新角色成為主要角色，也成為目前 session 的目前角色；
// 否則不改變主要角色與目前角色。
func (m *Module) CreateCharacter(ctx context.Context, p principal.Principal, in CreateCharacterInput) (Character, error) {
	if !p.HasSession() {
		return Character{}, apperr.ErrSessionRequired
	}
	code, err := NormalizeCode(in.Code)
	if err != nil {
		return Character{}, err
	}
	playerCode, err := normalizePlayerCode(in.PlayerCode)
	if err != nil {
		return Character{}, err
	}
	prof, err := validateRequiredProfile(&in.Name, &in.JobClassID, &in.Level)
	if err != nil {
		return Character{}, err
	}
	if in.AvatarURL != nil {
		if err := validateAvatarURL(*in.AvatarURL); err != nil {
			return Character{}, err
		}
		if err := m.fetchAvatarURL(ctx, *in.AvatarURL, in.ImageQuotaSubject); err != nil {
			return Character{}, err
		}
	}
	ids, err := newIDs(1)
	if err != nil {
		return Character{}, err
	}
	characterID := ids[0]

	var (
		out             Character
		staleSession    uuid.UUID
		selectedCurrent bool
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = Character{}
		staleSession = uuid.Nil
		selectedCurrent = false

		q := sqlcgen.New(tx)
		acc, _, stale, err := m.lockAccountAndVerifySession(ctx, q, p)
		if err != nil {
			staleSession = stale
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
			Code:       &code,
			PlayerCode: &playerCode,
			Name:       prof.name,
			JobClassID: prof.jobClassID,
			Level:      prof.level,
			IsPrimary:  firstActive,
			CreatedAt:  now,
			AvatarUrl:  in.AvatarURL,
		})
		if mapped := mapCharacterConstraintErr(err); mapped != nil {
			return mapped
		}
		if err != nil {
			return fmt.Errorf("identity.CreateCharacter: 建立角色失敗: %w", err)
		}
		if firstActive {
			n, err := q.UpdateSessionCurrentCharacter(ctx, sqlcgen.UpdateSessionCurrentCharacterParams{
				CharacterID: &characterID,
				ID:          p.SessionID,
				AccountID:   p.AccountID,
				Now:         now,
			})
			if err != nil {
				return fmt.Errorf("identity.CreateCharacter: 設定目前角色失敗: %w", err)
			}
			if n != 1 {
				staleSession = p.SessionID
				return apperr.ErrSessionRequired
			}
			selectedCurrent = true
		}
		out = Character{
			ID:         characterID,
			AccountID:  p.AccountID,
			Code:       &code,
			PlayerCode: &playerCode,
			Name:       prof.name,
			JobClassID: prof.jobClassID,
			Level:      prof.level,
			IsPrimary:  firstActive,
			IsActive:   true,
			AvatarURL:  in.AvatarURL,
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
	if selectedCurrent {
		m.forgetAndBroadcastAccountInvalidated(ctx, p.AccountID)
	}
	return out, nil
}

// UpdateCharacter 部分更新指定角色；訪客僅可更新自己角色的名稱、職業、等級與頭像，會員可額外修改代碼與停用狀態。
// 頭像連結與目前已儲存的值相同時不重新讀取也不扣額度，讓已儲存的連結失效後仍能修改其他欄位。
func (m *Module) UpdateCharacter(ctx context.Context, p principal.Principal, in UpdateCharacterInput) (Character, error) {
	if !p.HasSession() {
		return Character{}, apperr.ErrSessionRequired
	}
	if v, ok := in.AvatarURL.Value(); ok {
		if err := validateAvatarURL(v); err != nil {
			return Character{}, err
		}
		unchanged, err := m.avatarUnchanged(ctx, p.AccountID, in.CharacterID, v)
		if err != nil {
			return Character{}, err
		}
		if !unchanged {
			// 先檢查其他欄位，不合法時不扣額度也不連外；交易內仍以鎖定後的資料重新驗證。
			if _, err := validateCharacterPatch(in.Name, in.Code, in.PlayerCode, in.JobClassID, in.Level, in.IsActive); err != nil {
				return Character{}, err
			}
			if err := m.fetchAvatarURL(ctx, v, in.ImageQuotaSubject); err != nil {
				return Character{}, err
			}
		}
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
		if err := canUpdateCharacterFields(principal.Kind(acc.Kind), in.Code.IsSet() || in.PlayerCode.IsSet(), in.IsActive.IsSet()); err != nil {
			return err
		}
		patch, err := validateCharacterPatch(in.Name, in.Code, in.PlayerCode, in.JobClassID, in.Level, in.IsActive)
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
		newPlayerCode := patch.playerCode.Apply(target.PlayerCode)
		// 舊會員仍可停用角色；編輯資料或重新啟用時才需要補碼。
		reactivating, _ := patch.isActive.Value()
		editing := patch.name.IsSet() || patch.code.IsSet() || patch.jobClassID.IsSet() || patch.level.IsSet() || in.AvatarURL.IsSet()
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
		newAvatarURL := in.AvatarURL.Apply(target.AvatarUrl)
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
		if !deactivated && characterUnchanged(target, newCode, newPlayerCode, newName, newJobClassID, newLevel, newIsPrimary, newDeletedAt, newAvatarURL) {
			out = ownedCharacterFromRow(target)
			return nil
		}

		if !equalStringPtr(target.PlayerCode, newPlayerCode) {
			if err := checkPlayerCodeAvailable(ctx, q, newPlayerCode); err != nil {
				return err
			}
		}
		updated, err := q.UpdateCharacter(ctx, sqlcgen.UpdateCharacterParams{
			Code:       newCode,
			PlayerCode: newPlayerCode,
			Name:       newName,
			JobClassID: newJobClassID,
			Level:      newLevel,
			IsPrimary:  newIsPrimary,
			UpdatedAt:  now,
			DeletedAt:  newDeletedAt,
			AvatarUrl:  newAvatarURL,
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
		out = ownedCharacterFromRow(updated)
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

// DeleteCharacter 軟刪除會員角色並釋放玩家代碼，保留快速登入的角色代碼。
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
		if target.DeletedAt != nil && target.PlayerCode == nil {
			return nil
		}
		otherActive := countOtherActiveCharacters(chars, target.ID)
		if err := canDeactivateCharacter(target.IsPrimary, otherActive); err != nil {
			return err
		}
		now := m.clock.Now()
		n, err := q.SoftDeleteCharacter(ctx, sqlcgen.SoftDeleteCharacterParams{
			DeletedAt: now,
			ID:        target.ID,
			AccountID: p.AccountID,
		})
		if err != nil {
			return fmt.Errorf("identity.DeleteCharacter: 停用角色失敗: %w", err)
		}
		if n != 1 {
			return fmt.Errorf("identity.DeleteCharacter: 停用角色預期影響 1 筆，實際為 %d 筆", n)
		}
		if target.DeletedAt == nil {
			invalidateSessions, err = m.finishCharacterDeactivation(ctx, tx, target, otherActive)
			if err != nil {
				return err
			}
			target.DeletedAt = &now
		}
		target.PlayerCode = nil
		deleted := characterFromRow(target)
		deleted.IsPrimary = false
		deleted.IsActive = false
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
		acc, _, stale, err := m.lockAccountAndVerifySession(ctx, q, p)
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
		out = ownedCharacterFromRow(updated)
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

// errPINSetConcurrently 表示交易外讀到帳號沒有 PIN，取得帳號鎖時已被其他請求設定。
var errPINSetConcurrently = errors.New("identity: PIN 已被並發設定")

// UpdatePINInput 是設定或變更 PIN 的輸入。帳號已有 PIN 時必須提供 CurrentPIN；IP 用於 PIN 錯誤節流。
type UpdatePINInput struct {
	PIN        string
	CurrentPIN *string
	IP         netip.Addr
}

// UpdatePIN 設定或變更會員帳號的快速登入 PIN，回傳是否撤銷了帳號的 session。
// 帳號已有 PIN 時先驗證舊 PIN（套用與快速登入共用的 PIN 錯誤節流），成功後撤銷帳號所有 session（包含目前這個），必須重新登入；
// 第一次設定不需要舊 PIN，也不撤銷 session。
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
		SessionID: p.SessionID, AccountID: p.AccountID, Now: m.clock.Now(),
	})
	if db.IsNoRows(err) {
		m.ForgetSession(p.SessionID)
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
	}
	// 舊 PIN 驗證通過（或第一次設定）後才雜湊新 PIN，錯誤的舊 PIN 不消耗雜湊成本。
	pinHash, err := crypto.HashPIN(in.PIN, m.pinPepper)
	if err != nil {
		return false, err
	}

	var (
		staleSession     uuid.UUID
		revokedSessions  []uuid.UUID
		recheckPINFailed bool
		changed          bool
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		staleSession = uuid.Nil
		revokedSessions = nil
		recheckPINFailed = false
		changed = false

		q := sqlcgen.New(tx)
		acc, _, stale, err := m.lockAccountAndVerifySession(ctx, q, p)
		if err != nil {
			staleSession = stale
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
		// 以取得帳號鎖後的狀態判斷：原本就有 PIN 才是變更，須重新登入；第一次設定保留 session。
		if acc.PinHash == nil {
			return nil
		}
		now := m.clock.Now()
		revokedSessions, err = q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
			AccountID: p.AccountID, RevokedAt: &now,
		})
		if err != nil {
			return fmt.Errorf("identity.UpdatePIN: 撤銷帳號 session 失敗: %w", err)
		}
		changed = true
		return nil
	})
	keepAttempt = recheckPINFailed
	if errors.Is(err, errPINSetConcurrently) {
		return false, err
	}
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		if recheckPINFailed {
			return false, m.recordFailedPINAttempt(ctx, attempt, ipKey, p.AccountID)
		}
		return false, err
	}
	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if verifiedHash != "" {
		m.pinThrottle.resetSourceAccount(ctx, ipKey, p.AccountID)
	}
	return changed, nil
}

// fetchAvatarURL 在交易外實際讀取一次已通過格式檢查的頭像連結，確認可以顯示。
// 讀取前先扣 media_preview 額度（與預覽共用）；沒有注入限流器的部分組裝不扣額度。
func (m *Module) fetchAvatarURL(ctx context.Context, raw, quotaSubject string) error {
	if m.imageQuota != nil {
		d, err := m.imageQuota.Allow(ctx, ratelimit.MediaPreview, quotaSubject)
		if err != nil {
			return fmt.Errorf("identity: 頭像讀取限流判斷失敗: %w", err)
		}
		if !d.Allowed {
			return apperr.ErrRateLimited.WithRetryAfter(d.RetryAfter)
		}
	}
	if _, err := m.images.Fetch(ctx, raw); err != nil {
		m.logger.DebugContext(ctx, "頭像連結讀取失敗", slog.Bool("too_large", errors.Is(err, imagefetch.ErrTooLarge)))
		return avatarFetchError(err)
	}
	return nil
}

// avatarUnchanged 回報 raw 是否與帳號自己的角色目前儲存的頭像相同；找不到角色時回 false，由寫入交易回報錯誤。
func (m *Module) avatarUnchanged(ctx context.Context, accountID, characterID uuid.UUID, raw string) (bool, error) {
	chars, err := sqlcgen.New(m.pool).ListCharactersByAccount(ctx, accountID)
	if err != nil {
		return false, fmt.Errorf("identity.UpdateCharacter: 讀取目前的頭像失敗: %w", err)
	}
	target, found := findCharacterInSlice(chars, characterID)
	return found && target.AvatarUrl != nil && *target.AvatarUrl == raw, nil
}

// 角色異動不改帳號主鍵，只取 NO KEY UPDATE，不擋住其他交易對帳號的外鍵檢查。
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
	if db.IsUniqueViolation(err, "characters_code_uq") {
		return ErrCodeTaken
	}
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
	code, playerCode *string,
	name string,
	jobClassID int16,
	lvl int16,
	isPrimary bool,
	deletedAt *time.Time,
	avatarURL *string,
) bool {
	return equalStringPtr(target.Code, code) &&
		equalStringPtr(target.PlayerCode, playerCode) &&
		equalStringPtr(target.AvatarUrl, avatarURL) &&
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
