// 用途：開發環境免 PIN 登入用例 CreateDevSession（POST /dev/sessions）：
// 依註冊帳號是否存在，在單一交易內直接登入既有帳號或自動建立測試會員與主角色，並支援切換管理員權限。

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
	AccountName string
	Name        *string
	JobClassID  *int16
	Level       *int
	IsAdmin     *bool
	UserAgent   string
	IP          netip.Addr
}

// DevSessionResult 是開發環境登入成功後的結果。Token 只能放進 cookie，不能寫進 log 或回應 body。
type DevSessionResult struct {
	AccountID         uuid.UUID
	Kind              principal.Kind
	IsAdmin           bool
	Character         *LoginCharacter
	Token             string
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// CreateDevSession 在允許開發端點的環境下免 PIN 登入既有會員，或自動建立 PIN 為 devDefaultPIN 的新會員與主角色。
// 只有交易提交成功才回傳結果；失敗時回傳零值與錯誤。
func (m *Module) CreateDevSession(ctx context.Context, p principal.Principal, in CreateDevSessionInput) (DevSessionResult, error) {
	if err := canUseDevSessions(m.allowDevSessions); err != nil {
		return DevSessionResult{}, err
	}
	accountName, err := NormalizeAccountName(in.AccountName)
	if err != nil {
		return DevSessionResult{}, err
	}
	prof, err := validateDevProfile(accountName, in.Name, in.JobClassID, in.Level)
	if err != nil {
		return DevSessionResult{}, err
	}

	// PIN 雜湊在交易外完成，登入既有帳號不需要。
	var pinHash string
	_, err = sqlcgen.New(m.pool).FindQuickLoginTarget(ctx, accountName)
	if err != nil && !db.IsNoRows(err) {
		return DevSessionResult{}, fmt.Errorf("identity.CreateDevSession: 預先查詢註冊帳號失敗: %w", err)
	}
	if err != nil {
		if pinHash, err = crypto.HashPIN(devDefaultPIN, m.pinPepper); err != nil {
			return DevSessionResult{}, err
		}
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

		existing, err := q.FindQuickLoginTarget(ctx, accountName)
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("identity.CreateDevSession: 查詢註冊帳號失敗: %w", err)
		}

		if db.IsNoRows(err) {
			if pinHash == "" {
				return errors.New("identity.CreateDevSession: 帳號在登入期間被移除")
			}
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
			if err := claimAccountName(ctx, q, accountName); err != nil {
				return err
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
			err := q.CreateDevMemberAccount(ctx, sqlcgen.CreateDevMemberAccountParams{
				ID: newAccountID, IsAdmin: isAdmin, AccountName: &accountName, PinHash: &pinHash, CreatedAt: now,
			})
			if mapped := mapAccountNameConstraintErr(err); mapped != nil {
				return mapped
			}
			if err != nil {
				return fmt.Errorf("identity.CreateDevSession: 建立開發用帳號失敗: %w", err)
			}
			// 本機新建的測試角色使用 UUID 的隨機尾碼，不替既有角色補值。
			playerCode := fmt.Sprintf("%X", newCharID[12:])
			if err := checkPlayerCodeAvailable(ctx, q, &playerCode); err != nil {
				return err
			}
			err = q.CreateCharacter(ctx, sqlcgen.CreateCharacterParams{
				ID: newCharID, AccountID: newAccountID, PlayerCode: &playerCode, Name: prof.name,
				JobClassID: prof.jobClassID, Level: prof.level, IsPrimary: true, CreatedAt: now,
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
				Character: &LoginCharacter{
					ID: newCharID, PlayerCode: &playerCode, Name: prof.name,
					JobClassID: prof.jobClassID, Level: prof.level,
				},
				Token: token, CookieMaxAge: memberSessionAbsoluteMax,
				ExpiresAt: newSession.expiresAt, AbsoluteExpiresAt: newSession.absoluteExpiresAt,
			}
			return nil
		}

		// 帳號已存在：依全域鎖順序（accounts -> characters）上鎖並重驗狀態。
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
			return ErrInvalidCredentials
		}
		targetAccountLogID = targetAcc.ID

		chars, err := q.ListLoginCharacters(ctx, targetAcc.ID)
		if err != nil {
			return fmt.Errorf("identity.CreateDevSession: 鎖定角色失敗: %w", err)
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

		character := pickLoginCharacter(chars, targetAcc.ID)
		if err := newSession.insert(ctx, q, targetAcc.ID, character.id()); err != nil {
			return fmt.Errorf("identity.CreateDevSession: 建立 session 失敗: %w", err)
		}

		out = DevSessionResult{
			AccountID: targetAcc.ID, Kind: principal.Kind(targetAcc.Kind), IsAdmin: isAdmin,
			Character: character,
			Token:     token, CookieMaxAge: memberSessionAbsoluteMax,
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
