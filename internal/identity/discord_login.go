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

// DiscordLoginResult 是 Discord 登入成功後的結果。Token 只能放進 cookie，不能寫進 log 或回應 body。
type DiscordLoginResult struct {
	AccountID         uuid.UUID
	Kind              principal.Kind
	Character         *LoginCharacter
	GuestEnded        *GuestEndResult
	Token             string
	UpgradeToken      string
	UpgradeID         *uuid.UUID
	UpgradeExpiresAt  *time.Time
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// CompleteDiscordLogin 驗證 login 用途的 OAuth state 並交換 Discord 身分，
// 依綁定狀態與呼叫者身分執行新會員註冊、發給訪客待確認的升級授權、登入／切換帳號或結束訪客身分。
func (m *Module) CompleteDiscordLogin(ctx context.Context, p principal.Principal, in DiscordCallbackInput) (DiscordLoginResult, error) {
	if in.Code == "" {
		return DiscordLoginResult{}, ErrOAuthFailed
	}
	// 無法建立 session 時先拒絕，不結束訪客身分。callback 已清除 state cookie，恢復後須重新取得 Discord 授權。
	if err := m.sessions.ready(ctx); err != nil {
		return DiscordLoginResult{}, err
	}
	verifier, exp, err := m.oauthState.verify(m.clock.Now(), in.StateCookie, in.State, DiscordIntentLogin, discordLoginSession(p))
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
	ids, err := newIDs(2)
	if err != nil {
		return DiscordLoginResult{}, err
	}
	newAccountID, newIdentityID := ids[0], ids[1]

	var (
		out DiscordLoginResult
		// session 只在這次要登入會員時設定，發給訪客升級授權或遭封禁時維持零值。
		session         newSession
		pinHash         *string
		bizErr          error
		bannedAccountID uuid.UUID
	)

	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = DiscordLoginResult{}
		session = newSession{}
		pinHash = nil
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

		if p.HasSession() {
			if _, err := verifyLockedCaller(p, accounts); err != nil {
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
				bannedAccountID = targetAcc.ID
				bizErr = banErr
				return nil
			}

			chars, err := q.ListLoginCharacters(ctx, targetAcc.ID)
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 鎖定角色失敗: %w", err)
			}

			sessionChar := pickLoginCharacter(chars, targetAcc.ID)

			ended, err := m.endCaller(ctx, tx, p, now)
			if err != nil {
				return err
			}

			session = newMemberSession(targetAcc.ID, sessionChar, tokenHash, in.UserAgent, in.IP, now)
			pinHash = targetAcc.PinHash
			out = DiscordLoginResult{
				AccountID:  targetAcc.ID,
				Kind:       principal.Kind(targetAcc.Kind),
				Character:  sessionChar,
				GuestEnded: ended,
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
			if p.IsGuest() {
				out.GuestEnded, err = m.endGuest(ctx, tx, p.AccountID, now)
				if err != nil {
					return fmt.Errorf("identity.CompleteDiscordLogin: 結束遭封禁的訪客身分失敗: %w", err)
				}
				bannedAccountID = p.AccountID
			}
			bizErr = banErr
			return nil
		}

		if p.IsGuest() {
			guestChar, err := q.GetPrimaryCharacterForUpdate(ctx, p.AccountID)
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 鎖定訪客角色失敗: %w", err)
			}
			// 先保留短效授權。訪客的帳號、角色與 session 等確認成功後再一併更換。
			upgradeExpiresAt := m.clock.Now().Add(discordUpgradeTTL)
			if err := q.SavePendingDiscordUpgrade(ctx, sqlcgen.SavePendingDiscordUpgradeParams{
				SessionID: p.SessionID, UpgradeID: newIdentityID,
				TokenHash: tokenHash, Subject: discordUser.ID, ExpiresAt: upgradeExpiresAt,
			}); err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 暫存訪客授權失敗: %w", err)
			}
			out = DiscordLoginResult{
				AccountID: p.AccountID,
				Kind:      principal.KindGuest,
				Character: &LoginCharacter{
					ID: guestChar.ID, Name: guestChar.Name,
					JobClassID: guestChar.JobClassID, Level: guestChar.Level,
				},
				UpgradeID:        &newIdentityID,
				UpgradeToken:     token,
				UpgradeExpiresAt: &upgradeExpiresAt,
			}
			return nil
		}

		if err := q.CreateMemberAccount(ctx, sqlcgen.CreateMemberAccountParams{
			ID:        newAccountID,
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
		session = newMemberSession(newAccountID, nil, tokenHash, in.UserAgent, in.IP, now)
		out = DiscordLoginResult{AccountID: newAccountID, Kind: principal.KindMember}
		return nil
	})
	if err != nil {
		m.dropStaleSession(ctx, p, err)
		return DiscordLoginResult{}, err
	}
	if bizErr != nil {
		if bannedAccountID != uuid.Nil {
			m.revokeBannedAccount(ctx, bannedAccountID)
			m.logger.WarnContext(ctx, "Discord 登入因封禁被拒絕",
				slog.String("account_id", bannedAccountID.String()),
			)
		} else {
			m.logger.WarnContext(ctx, "Discord 登入因封禁被拒絕")
		}
		return DiscordLoginResult{GuestEnded: out.GuestEnded}, bizErr
	}
	if session.accountID == uuid.Nil {
		return out, nil
	}
	if err := m.startSession(ctx, p, session, pinHash); err != nil {
		if errors.Is(err, ErrAccountBanned) {
			return DiscordLoginResult{GuestEnded: out.GuestEnded}, err
		}
		return DiscordLoginResult{}, err
	}
	out.setSession(token, session)
	return out, nil
}

func (r *DiscordLoginResult) setSession(token string, s newSession) {
	r.Token, r.CookieMaxAge = token, memberSessionAbsoluteMax
	r.ExpiresAt, r.AbsoluteExpiresAt = s.expiresAt, *s.absoluteExpiresAt
}
