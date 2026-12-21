// 用途：開發環境免 PIN 登入用例 CreateDevSession（POST /dev/sessions）：
// 依角色代碼是否存在，在單一交易內直接登入既有帳號或自動建立測試會員與主角色，並支援切換管理員權限。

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
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// CreateDevSessionInput 是開發環境免 PIN 建立 session 的輸入。
type CreateDevSessionInput struct {
	Code       string
	Name       *string
	JobClassID *int16
	Level      *int
	IsAdmin    *bool
	UserAgent  string
	IP         netip.Addr
}

// DevSessionResult 是開發環境登入成功後的結果。Token 只能放進 cookie，不能寫進 log 或回應 body。
type DevSessionResult struct {
	AccountID         uuid.UUID
	Kind              principal.Kind
	IsAdmin           bool
	Character         QuickLoginCharacter
	Token             string
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// CreateDevSession 在允許開發端點的環境下免 PIN 登入既有角色或自動建立新會員帳號與主角色。
// 只有交易提交成功才回傳結果；失敗時回傳零值與錯誤。
func (m *Module) CreateDevSession(ctx context.Context, p principal.Principal, in CreateDevSessionInput) (DevSessionResult, error) {
	if err := canUseDevSessions(m.allowDevSessions); err != nil {
		return DevSessionResult{}, err
	}
	code, err := NormalizeCode(in.Code)
	if err != nil {
		return DevSessionResult{}, err
	}
	prof, err := validateDevProfile(code, in.Name, in.JobClassID, in.Level)
	if err != nil {
		return DevSessionResult{}, err
	}

	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return DevSessionResult{}, err
	}
	ids, err := newIDs(3)
	if err != nil {
		return DevSessionResult{}, err
	}
	newAccountID, newCharID, newSessionID := ids[0], ids[1], ids[2]

	var (
		out                  DevSessionResult
		revokedSessions      []uuid.UUID
		staleCallerSession   uuid.UUID
		invalidatedAccountID uuid.UUID
		bizErr               error
		targetAccountLogID   uuid.UUID
	)

	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = DevSessionResult{}
		revokedSessions = nil
		staleCallerSession = uuid.Nil
		invalidatedAccountID = uuid.Nil
		bizErr = nil
		targetAccountLogID = uuid.Nil

		q := sqlcgen.New(tx)

		existing, err := q.FindQuickLoginTarget(ctx, &code)
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("identity.CreateDevSession: 查詢角色代碼失敗: %w", err)
		}

		if db.IsNoRows(err) {
			var callerAcc sqlcgen.LockAccountsForUpdateRow
			if p.HasSession() {
				accounts, err := lockAccountsNoKeyUpdate(ctx, q, []uuid.UUID{p.AccountID})
				if err != nil {
					return err
				}
				var stale uuid.UUID
				callerAcc, _, stale, err = m.verifyLockedCaller(ctx, q, p, accounts)
				if err != nil {
					staleCallerSession = stale
					return err
				}
			}
			// 取得帳號鎖之後才讀時間，等候期間經過的時間要算進新 session 的期限。
			now := m.clock.Now()
			newSession := newMemberSession(newSessionID, tokenHash, in.UserAgent, in.IP, now)
			if p.HasSession() {
				_, revokedSessions, err = m.endCaller(ctx, tx, p.SessionID, callerAcc.ID, principal.Kind(callerAcc.Kind), now)
				if err != nil {
					return err
				}
			}

			isAdmin := in.IsAdmin != nil && *in.IsAdmin
			if err := q.CreateDevMemberAccount(ctx, sqlcgen.CreateDevMemberAccountParams{
				ID: newAccountID, IsAdmin: isAdmin, PinHash: nil, CreatedAt: now,
			}); err != nil {
				return fmt.Errorf("identity.CreateDevSession: 建立開發用帳號失敗: %w", err)
			}
			// 本機新建的測試角色使用 UUID 的隨機尾碼，不替既有角色補值。
			playerCode := fmt.Sprintf("%X", newCharID[12:])
			if err := checkPlayerCodeAvailable(ctx, q, &playerCode); err != nil {
				return err
			}
			err = q.CreateMemberPrimaryCharacter(ctx, sqlcgen.CreateMemberPrimaryCharacterParams{
				ID: newCharID, AccountID: newAccountID, Code: &code, PlayerCode: &playerCode, Name: prof.name,
				JobClassID: prof.jobClassID, Level: prof.level, CreatedAt: now,
			})
			if mapped := mapCharacterConstraintErr(err); mapped != nil {
				return mapped
			}
			if err != nil {
				return fmt.Errorf("identity.CreateDevSession: 建立開發用角色失敗: %w", err)
			}
			if err := newSession.insert(ctx, q, newAccountID, &newCharID); err != nil {
				return fmt.Errorf("identity.CreateDevSession: 建立 session 失敗: %w", err)
			}
			out = DevSessionResult{
				AccountID: newAccountID, Kind: principal.KindMember, IsAdmin: isAdmin,
				Character: QuickLoginCharacter{
					ID: newCharID, Code: code, Name: prof.name,
					JobClassID: prof.jobClassID, Level: prof.level,
				},
				Token: token, CookieMaxAge: memberSessionAbsoluteMax,
				ExpiresAt: newSession.expiresAt, AbsoluteExpiresAt: newSession.absoluteExpiresAt,
			}
			return nil
		}

		// 代碼已存在：依全域鎖順序（accounts -> characters）上鎖並重驗狀態。
		lockIDs := []uuid.UUID{existing.AccountID}
		if p.HasSession() && p.AccountID != existing.AccountID {
			lockIDs = append(lockIDs, p.AccountID)
		}
		accounts, err := lockAccountsNoKeyUpdate(ctx, q, lockIDs)
		if err != nil {
			return err
		}
		targetAcc, ok := accounts[existing.AccountID]
		if !ok {
			return ErrCharacterNotFound
		}
		targetAccountLogID = targetAcc.ID

		targetChar, err := q.GetCharacterByCodeForLogin(ctx, &code)
		if db.IsNoRows(err) {
			return ErrCharacterNotFound
		}
		if err != nil {
			return fmt.Errorf("identity.CreateDevSession: 鎖定角色失敗: %w", err)
		}
		if targetChar.AccountID != targetAcc.ID {
			return fmt.Errorf("identity.CreateDevSession: 角色所屬帳號不符")
		}

		var callerKind principal.Kind
		if p.HasSession() {
			callerAcc, _, stale, err := m.verifyLockedCaller(ctx, q, p, accounts)
			if err != nil {
				staleCallerSession = stale
				return err
			}
			callerKind = principal.Kind(callerAcc.Kind)
		}

		now := m.clock.Now()
		newSession := newMemberSession(newSessionID, tokenHash, in.UserAgent, in.IP, now)
		banned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
			AccountID: targetAcc.ID, Now: &now,
		})
		if err != nil {
			return fmt.Errorf("identity.CreateDevSession: 檢查封禁狀態失敗: %w", err)
		}
		if banErr := canUseAccountForLogin(banned); banErr != nil {
			ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
				AccountID: targetAcc.ID, RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.CreateDevSession: 撤銷遭封禁帳號的 session 失敗: %w", err)
			}
			revokedSessions = append(revokedSessions, ids...)
			bizErr = banErr
			return nil
		}

		if err := canLoginWithCharacter(targetChar.DeletedAt != nil); err != nil {
			return err
		}

		isAdmin := targetAcc.IsAdmin
		if in.IsAdmin != nil && *in.IsAdmin != targetAcc.IsAdmin && principal.Kind(targetAcc.Kind) == principal.KindMember {
			n, err := q.SetAccountAdmin(ctx, sqlcgen.SetAccountAdminParams{
				ID: targetAcc.ID, IsAdmin: *in.IsAdmin,
			})
			if err != nil {
				return fmt.Errorf("identity.CreateDevSession: 更新管理員權限失敗: %w", err)
			}
			if n > 0 {
				isAdmin = *in.IsAdmin
				invalidatedAccountID = targetAcc.ID
			}
		}

		if p.HasSession() {
			_, revokedSessions, err = m.endCaller(ctx, tx, p.SessionID, p.AccountID, callerKind, now)
			if err != nil {
				return err
			}
		}

		if err := newSession.insert(ctx, q, targetAcc.ID, &targetChar.ID); err != nil {
			return fmt.Errorf("identity.CreateDevSession: 建立 session 失敗: %w", err)
		}

		out = DevSessionResult{
			AccountID: targetAcc.ID, Kind: principal.Kind(targetAcc.Kind), IsAdmin: isAdmin,
			Character: QuickLoginCharacter{
				ID: targetChar.ID, Code: code, Name: targetChar.Name,
				JobClassID: targetChar.JobClassID, Level: targetChar.Level,
			},
			Token: token, CookieMaxAge: memberSessionAbsoluteMax,
			ExpiresAt: newSession.expiresAt, AbsoluteExpiresAt: newSession.absoluteExpiresAt,
		}
		return nil
	})
	if err != nil {
		if staleCallerSession != uuid.Nil {
			m.ForgetSession(staleCallerSession)
		}
		return DevSessionResult{}, err
	}

	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if invalidatedAccountID != uuid.Nil {
		m.forgetAndBroadcastAccountInvalidated(ctx, invalidatedAccountID)
	}
	if bizErr != nil {
		if errors.Is(bizErr, ErrAccountBanned) {
			m.logger.WarnContext(ctx, "開發用登入因帳號封禁被拒絕",
				slog.String("account_id", targetAccountLogID.String()),
				slog.String("ip", httpx.ClientKey(in.IP)),
			)
		}
		return DevSessionResult{}, bizErr
	}
	return out, nil
}
