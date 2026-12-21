// 用途：Discord 登入與註冊的寫入用例，處理訪客升級與訪客身分結束；外部 OAuth 交換在交易外執行。

package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// DiscordCallbackInput 是 Discord 登入 callback 的輸入。
type DiscordCallbackInput struct {
	Code        string
	State       string
	StateCookie string
	UserAgent   string
	IP          netip.Addr
}

// DiscordLoginCharacter 是 Discord 登入成功後的目前角色摘要。
type DiscordLoginCharacter struct {
	ID         uuid.UUID
	Code       *string
	Name       string
	JobClassID int16
	Level      int16
}

// DiscordLoginResult 是 Discord 登入成功後的結果。Token 只能放進 cookie，不能寫進 log 或回應 body。
type DiscordLoginResult struct {
	AccountID         uuid.UUID
	Kind              principal.Kind
	IsAdmin           bool
	Character         *DiscordLoginCharacter
	GuestEnded        *GuestEndResult
	Token             string
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// CompleteDiscordLogin 驗證 login 用途的 OAuth state 並交換 Discord 身分，
// 依綁定狀態與呼叫者身分執行新會員註冊、訪客原地升級、登入／切換帳號或結束訪客身分。
func (m *Module) CompleteDiscordLogin(ctx context.Context, p principal.Principal, in DiscordCallbackInput) (DiscordLoginResult, error) {
	if in.Code == "" {
		return DiscordLoginResult{}, ErrOAuthFailed
	}
	verifier, exp, err := m.oauthState.verify(m.clock.Now(), in.StateCookie, in.State, DiscordIntentLogin, uuid.Nil)
	if err != nil {
		return DiscordLoginResult{}, err
	}
	if !m.oauthStateGuard.consume(ctx, in.State, exp) {
		return DiscordLoginResult{}, ErrOAuthStateInvalid
	}
	if m.discord == nil {
		return DiscordLoginResult{}, ErrDiscordUnavailable
	}
	discordUser, err := m.discord.ExchangeAndIdentify(ctx, in.Code, verifier)
	if err != nil {
		if errors.Is(err, discord.ErrInvalidGrant) {
			return DiscordLoginResult{}, ErrOAuthFailed
		}
		return DiscordLoginResult{}, ErrDiscordUnavailable.WithCause(err)
	}

	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return DiscordLoginResult{}, err
	}
	ids, err := newIDs(3)
	if err != nil {
		return DiscordLoginResult{}, err
	}
	newAccountID, newIdentityID, newSessionID := ids[0], ids[1], ids[2]

	var (
		out                DiscordLoginResult
		revokedSessions    []uuid.UUID
		staleCallerSession uuid.UUID
		bizErr             error
		bannedAccountID    uuid.UUID
	)

	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = DiscordLoginResult{}
		revokedSessions = nil
		staleCallerSession = uuid.Nil
		bizErr = nil
		bannedAccountID = uuid.Nil

		q := sqlcgen.New(tx)
		if err := q.LockDiscordAssignment(ctx, discordUser.ID); err != nil {
			return fmt.Errorf("identity.CompleteDiscordLogin: 鎖定 Discord 身分失敗: %w", err)
		}

		preIdentity, err := q.FindAuthIdentityByProviderSubject(ctx, sqlcgen.FindAuthIdentityByProviderSubjectParams{
			Provider: providerDiscord,
			Subject:  discordUser.ID,
		})
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("identity.CompleteDiscordLogin: 預先查詢登入身分失敗: %w", err)
		}

		var lockIDs []uuid.UUID
		knownIdentity := err == nil
		if knownIdentity {
			lockIDs = append(lockIDs, preIdentity.AccountID)
		}
		if p.HasSession() && (len(lockIDs) == 0 || p.AccountID != preIdentity.AccountID) {
			lockIDs = append(lockIDs, p.AccountID)
		}

		var accounts map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow
		if len(lockIDs) > 0 {
			// 未綁定的身分可能結束訪客並等待隊伍鎖，須允許其他交易檢查通知收件人的外鍵。
			if !knownIdentity {
				accounts, err = lockAccountsNoKeyUpdate(ctx, q, lockIDs)
			} else {
				accounts, err = lockLoginAccounts(ctx, q, lockIDs)
			}
			if err != nil {
				return err
			}
		}

		var callerAcc sqlcgen.LockAccountsForUpdateRow
		if p.HasSession() {
			callerAcc, _, staleCallerSession, err = m.verifyLockedCaller(ctx, q, p, accounts)
			if err != nil {
				return err
			}
		}

		curIdentity, err := q.FindAuthIdentityByProviderSubject(ctx, sqlcgen.FindAuthIdentityByProviderSubjectParams{
			Provider: providerDiscord,
			Subject:  discordUser.ID,
		})
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("identity.CompleteDiscordLogin: 重查登入身分失敗: %w", err)
		}
		bound := err == nil

		now := m.clock.Now()
		newSession := newMemberSession(newSessionID, tokenHash, in.UserAgent, in.IP, now)
		expiresAt := newSession.expiresAt
		absExpiresAt := newSession.absoluteExpiresAt

		if bound {
			targetAcc, ok := accounts[curIdentity.AccountID]
			if !ok {
				return ErrOAuthFailed
			}
			banned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
				AccountID: targetAcc.ID,
				Now:       &now,
			})
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 檢查帳號封禁狀態失敗: %w", err)
			}
			if banErr := canUseAccountForLogin(banned); banErr != nil {
				ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
					AccountID: targetAcc.ID,
					RevokedAt: &now,
				})
				if err != nil {
					return fmt.Errorf("identity.CompleteDiscordLogin: 撤銷遭封禁帳號的 session 失敗: %w", err)
				}
				revokedSessions = append(revokedSessions, ids...)
				bannedAccountID = targetAcc.ID
				bizErr = banErr
				return nil
			}

			chars, err := q.ListLoginCharacters(ctx, targetAcc.ID)
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 鎖定角色失敗: %w", err)
			}

			targetChar := pickPrimaryOrFirstActiveCharacter(chars, targetAcc.ID)
			var (
				currentCharID *uuid.UUID
				sessionChar   *DiscordLoginCharacter
			)
			if targetChar != nil {
				id := targetChar.ID
				currentCharID = &id
				sessionChar = loginCharFromRow(*targetChar)
			}

			var ended *GuestEndResult
			if p.HasSession() {
				ended, revokedSessions, err = m.endCaller(ctx, tx, p.SessionID, callerAcc.ID, principal.Kind(callerAcc.Kind), now)
				if err != nil {
					return err
				}
			}

			if err := newSession.insert(ctx, q, targetAcc.ID, currentCharID); err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 建立 session 失敗: %w", err)
			}

			out = DiscordLoginResult{
				AccountID:         targetAcc.ID,
				Kind:              principal.Kind(targetAcc.Kind),
				IsAdmin:           targetAcc.IsAdmin,
				Character:         sessionChar,
				GuestEnded:        ended,
				Token:             token,
				CookieMaxAge:      memberSessionAbsoluteMax,
				ExpiresAt:         expiresAt,
				AbsoluteExpiresAt: absExpiresAt,
			}
			return nil
		}

		// 未綁定的 Discord：仍需檢查該 Discord 識別本身是否有效封禁。
		banned, err := q.HasActiveBanForIdentity(ctx, sqlcgen.HasActiveBanForIdentityParams{
			Provider: providerDiscord,
			Subject:  discordUser.ID,
			Now:      &now,
		})
		if err != nil {
			return fmt.Errorf("identity.CompleteDiscordLogin: 檢查登入身分封禁狀態失敗: %w", err)
		}
		if banErr := canUseAccountForLogin(banned); banErr != nil {
			if p.HasSession() && canUpgradeGuestAccount(principal.Kind(callerAcc.Kind), callerAcc.GuestExpiredAt != nil) {
				_, revokedSessions, err = m.endGuest(ctx, tx, callerAcc.ID, now)
				if err != nil {
					return fmt.Errorf("identity.CompleteDiscordLogin: 結束遭封禁的訪客身分失敗: %w", err)
				}
				bannedAccountID = callerAcc.ID
			}
			bizErr = banErr
			return nil
		}

		if p.HasSession() && canUpgradeGuestAccount(principal.Kind(callerAcc.Kind), callerAcc.GuestExpiredAt != nil) {
			guestChar, err := q.GetPrimaryCharacterForUpdate(ctx, callerAcc.ID)
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 鎖定訪客角色失敗: %w", err)
			}
			n, err := q.UpgradeGuestAccountWithDiscord(ctx, sqlcgen.UpgradeGuestAccountWithDiscordParams{
				UpgradedAt: &now,
				ID:         callerAcc.ID,
			})
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 升級訪客帳號失敗: %w", err)
			}
			if n != 1 {
				return fmt.Errorf("identity.CompleteDiscordLogin: 升級訪客帳號預期影響 1 筆，實際為 %d 筆", n)
			}
			err = q.InsertAuthIdentity(ctx, sqlcgen.InsertAuthIdentityParams{
				ID:        newIdentityID,
				AccountID: callerAcc.ID,
				Provider:  providerDiscord,
				Subject:   discordUser.ID,
				CreatedAt: now,
			})
			if db.IsUniqueViolation(err, "auth_identities_provider_subject_uq") || db.IsUniqueViolation(err, "auth_identities_account_provider_uq") {
				return ErrOAuthFailed
			}
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 新增升級後的登入身分失敗: %w", err)
			}
			revoked, err := q.RevokeSession(ctx, sqlcgen.RevokeSessionParams{
				ID:        p.SessionID,
				AccountID: callerAcc.ID,
				RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 撤銷訪客 session 失敗: %w", err)
			}
			if revoked > 0 {
				revokedSessions = append(revokedSessions, p.SessionID)
			}
			if err := newSession.insert(ctx, q, callerAcc.ID, &guestChar.ID); err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 建立升級後的 session 失敗: %w", err)
			}
			out = DiscordLoginResult{
				AccountID: callerAcc.ID,
				Kind:      principal.KindMember,
				IsAdmin:   false,
				Character: &DiscordLoginCharacter{
					ID:         guestChar.ID,
					Code:       guestChar.Code,
					Name:       guestChar.Name,
					JobClassID: guestChar.JobClassID,
					Level:      guestChar.Level,
				},
				Token:             token,
				CookieMaxAge:      memberSessionAbsoluteMax,
				ExpiresAt:         expiresAt,
				AbsoluteExpiresAt: absExpiresAt,
			}
			return nil
		}

		if p.HasSession() {
			revoked, err := q.RevokeSession(ctx, sqlcgen.RevokeSessionParams{
				ID:        p.SessionID,
				AccountID: callerAcc.ID,
				RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 撤銷呼叫端 session 失敗: %w", err)
			}
			if revoked > 0 {
				revokedSessions = append(revokedSessions, p.SessionID)
			}
		}

		if err := q.CreateMemberAccount(ctx, sqlcgen.CreateMemberAccountParams{
			ID:        newAccountID,
			PinHash:   nil,
			CreatedAt: now,
		}); err != nil {
			return fmt.Errorf("identity.CompleteDiscordLogin: 建立帳號失敗: %w", err)
		}
		err = q.InsertAuthIdentity(ctx, sqlcgen.InsertAuthIdentityParams{
			ID:        newIdentityID,
			AccountID: newAccountID,
			Provider:  providerDiscord,
			Subject:   discordUser.ID,
			CreatedAt: now,
		})
		if db.IsUniqueViolation(err, "auth_identities_provider_subject_uq") {
			return ErrOAuthFailed
		}
		if err != nil {
			return fmt.Errorf("identity.CompleteDiscordLogin: 新增登入身分失敗: %w", err)
		}
		if err := newSession.insert(ctx, q, newAccountID, nil); err != nil {
			return fmt.Errorf("identity.CompleteDiscordLogin: 建立 session 失敗: %w", err)
		}
		out = DiscordLoginResult{
			AccountID:         newAccountID,
			Kind:              principal.KindMember,
			IsAdmin:           false,
			Character:         nil,
			Token:             token,
			CookieMaxAge:      memberSessionAbsoluteMax,
			ExpiresAt:         expiresAt,
			AbsoluteExpiresAt: absExpiresAt,
		}
		return nil
	})
	if err != nil {
		if staleCallerSession != uuid.Nil {
			m.ForgetSession(staleCallerSession)
		}
		return DiscordLoginResult{}, err
	}

	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if bizErr != nil {
		if errors.Is(bizErr, ErrAccountBanned) {
			if bannedAccountID != uuid.Nil {
				m.logger.WarnContext(ctx, "Discord 登入因封禁被拒絕",
					slog.String("account_id", bannedAccountID.String()),
				)
			} else {
				m.logger.WarnContext(ctx, "Discord 登入因封禁被拒絕")
			}
		}
		return DiscordLoginResult{}, bizErr
	}
	return out, nil
}

func loginCharFromRow(c sqlcgen.IdentityCharacter) *DiscordLoginCharacter {
	return &DiscordLoginCharacter{
		ID:         c.ID,
		Code:       c.Code,
		Name:       c.Name,
		JobClassID: c.JobClassID,
		Level:      c.Level,
	}
}
