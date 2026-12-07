// 用途：Discord OAuth 授權、登入／訪客升級／訪客合併、會員綁定與解除綁定的用例。
// 所有 OAuth 狀態驗證與 Discord API 交換皆於交易外執行；資料庫寫入與封禁檢查在單一交易內完成，
// session 快取清除與撤銷廣播於交易 commit 後執行。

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
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// mergeIntentTTL 是 Discord 綁定衝突時產生的一次性合併確認 token 有效時間。
const mergeIntentTTL = 5 * time.Minute

// DiscordAuthorizeResult 是產生 Discord 授權網址與短效狀態 cookie 的結果。
type DiscordAuthorizeResult struct {
	AuthorizeURL      string
	StateCookie       string
	StateCookieMaxAge time.Duration
}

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
	GuestMerge        *GuestMergeResult
	Token             string
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// LinkDiscordInput 是會員綁定 Discord 的輸入。
type LinkDiscordInput struct {
	Code        string
	State       string
	StateCookie string
}

// MergeCharacterSummary 是帳號合併預覽中的角色摘要。
type MergeCharacterSummary struct {
	ID         uuid.UUID
	Code       *string
	Name       string
	JobClassID int16
	Level      int16
	IsPrimary  bool
	IsActive   bool
}

// MergeAccountSummary 是帳號合併預覽中的帳號摘要。
type MergeAccountSummary struct {
	ID         uuid.UUID
	HasPIN     bool
	HasDiscord bool
	Characters []MergeCharacterSummary
}

// MergeBlocker 是阻擋帳號合併的項目。
type MergeBlocker struct {
	Code    string
	Message string
}

// MergePreview 是綁定 Discord 遇到既有帳號時的合併預覽。
type MergePreview struct {
	MergeToken    *string
	ExpiresAt     *time.Time
	SourceAccount MergeAccountSummary
	TargetAccount MergeAccountSummary
	Blockers      []MergeBlocker
	Warnings      []string
}

// LinkDiscordResult 是綁定 Discord 的結果：Linked 為 true 表示直接綁定完成；否則附帶 MergePreview。
type LinkDiscordResult struct {
	Linked       bool
	HasPIN       bool
	MergePreview *MergePreview
}

// AuthorizeDiscord 產生帶 PKCE 與防重放 state 的 Discord OAuth 授權網址。
func (m *Module) AuthorizeDiscord(_ context.Context, p principal.Principal, intent DiscordIntent) (DiscordAuthorizeResult, error) {
	if !intent.Valid() {
		return DiscordAuthorizeResult{}, ErrOAuthIntentInvalid
	}
	if err := canStartDiscordAuthorize(p, intent); err != nil {
		return DiscordAuthorizeResult{}, err
	}
	if m.discord == nil {
		return DiscordAuthorizeResult{}, ErrDiscordUnavailable
	}
	state, challenge, cookieVal, err := m.oauthState.issue(m.clock.Now(), intent, p.AccountID)
	if err != nil {
		return DiscordAuthorizeResult{}, err
	}
	return DiscordAuthorizeResult{
		AuthorizeURL:      m.discord.AuthorizeURL(state, challenge),
		StateCookie:       cookieVal,
		StateCookieMaxAge: oauthStateTTL,
	}, nil
}

// CompleteDiscordLogin 驗證 login 用途的 OAuth state 並交換 Discord 身分，
// 依綁定狀態與呼叫者身分執行新會員註冊、訪客原地升級、登入／切換帳號或訪客合併。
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
		mergedGuestID      uuid.UUID
	)

	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = DiscordLoginResult{}
		revokedSessions = nil
		staleCallerSession = uuid.Nil
		bizErr = nil
		bannedAccountID = uuid.Nil
		mergedGuestID = uuid.Nil

		now := m.clock.Now()
		q := sqlcgen.New(tx)

		preIdentity, err := q.FindAuthIdentityByProviderSubject(ctx, sqlcgen.FindAuthIdentityByProviderSubjectParams{
			Provider: providerDiscord,
			Subject:  discordUser.ID,
		})
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("identity.CompleteDiscordLogin: 預先查詢登入身分失敗: %w", err)
		}

		var lockIDs []uuid.UUID
		if err == nil {
			lockIDs = append(lockIDs, preIdentity.AccountID)
		}
		if p.HasSession() && (len(lockIDs) == 0 || p.AccountID != preIdentity.AccountID) {
			lockIDs = append(lockIDs, p.AccountID)
		}

		var accounts map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow
		if len(lockIDs) > 0 {
			accounts, err = lockAccountsMap(ctx, q, lockIDs...)
			if err != nil {
				return err
			}
		}

		var callerAcc sqlcgen.LockAccountsForUpdateRow
		if p.HasSession() {
			var callerOK bool
			callerAcc, callerOK = accounts[p.AccountID]
			_, sessErr := q.FindActiveSessionByID(ctx, sqlcgen.FindActiveSessionByIDParams{
				ID: p.SessionID, AccountID: p.AccountID, Now: now,
			})
			if !callerOK || db.IsNoRows(sessErr) {
				staleCallerSession = p.SessionID
				return apperr.ErrSessionRequired
			}
			if sessErr != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 檢查呼叫端 session 失敗: %w", sessErr)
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

		expiresAt := now.Add(memberSessionWindow)
		absExpiresAt := now.Add(memberSessionAbsoluteMax)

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

			isUnexpiredGuest := p.HasSession() && canUpgradeGuestAccount(principal.Kind(callerAcc.Kind), callerAcc.GuestExpiredAt != nil)
			charAccountIDs := []uuid.UUID{targetAcc.ID}
			if isUnexpiredGuest && callerAcc.ID != targetAcc.ID {
				charAccountIDs = append(charAccountIDs, callerAcc.ID)
			}
			chars, err := q.ListCharactersByAccountsForUpdate(ctx, charAccountIDs)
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

			var guestMerge *GuestMergeResult
			if isUnexpiredGuest {
				guestSessions, err := q.ListActiveSessionIDsByAccount(ctx, sqlcgen.ListActiveSessionIDsByAccountParams{
					AccountID: callerAcc.ID,
					Now:       now,
				})
				if err != nil {
					return fmt.Errorf("identity.CompleteDiscordLogin: 查詢訪客 session 失敗: %w", err)
				}
				revokedSessions = append(revokedSessions, guestSessions...)
				guestChar := pickPrimaryOrFirstActiveCharacter(chars, callerAcc.ID)
				if guestChar == nil {
					return ErrCurrentCharacterRequired
				}

				// 目標帳號沒有任何未刪除角色時，直接收養訪客角色為主角色。
				if targetChar == nil {
					adopted, err := q.AdoptGuestCharacter(ctx, sqlcgen.AdoptGuestCharacterParams{
						TargetAccountID: targetAcc.ID,
						UpdatedAt:       now,
						CharacterID:     guestChar.ID,
						GuestAccountID:  callerAcc.ID,
					})
					if err != nil {
						return fmt.Errorf("identity.CompleteDiscordLogin: 收養訪客角色失敗: %w", err)
					}
					if adopted != 1 {
						return fmt.Errorf("identity.CompleteDiscordLogin: 收養訪客角色預期影響 1 筆，實際為 %d 筆", adopted)
					}
					id := guestChar.ID
					currentCharID = &id
					sessionChar = loginCharFromRow(*guestChar)
				}

				if err := m.mergeGuest(ctx, tx, GuestMergeInput{
					GuestAccountID: callerAcc.ID, GuestCharacterID: guestChar.ID,
					TargetAccountID: targetAcc.ID, TargetCharacterID: *currentCharID,
				}); err != nil {
					return err
				}
				deleted, err := q.DeleteGuestAccount(ctx, callerAcc.ID)
				if err != nil {
					return fmt.Errorf("identity.CompleteDiscordLogin: 刪除訪客帳號失敗: %w", err)
				}
				if deleted != 1 {
					return fmt.Errorf("identity.CompleteDiscordLogin: 刪除訪客帳號預期影響 1 筆，實際為 %d 筆", deleted)
				}
				mergedGuestID = callerAcc.ID
				guestMerge = &GuestMergeResult{
					Claimed:  []GuestMergeItem{},
					Skipped:  []GuestMergeItem{},
					Warnings: []GuestMergeItem{},
				}
			} else if p.HasSession() {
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

			if err := q.CreateMemberSession(ctx, sqlcgen.CreateMemberSessionParams{
				ID:                 newSessionID,
				TokenHash:          tokenHash,
				AccountID:          targetAcc.ID,
				CurrentCharacterID: currentCharID,
				CreatedAt:          now,
				ExpiresAt:          expiresAt,
				AbsoluteExpiresAt:  &absExpiresAt,
				UserAgent:          truncateUserAgent(in.UserAgent),
				Ip:                 validIP(in.IP),
			}); err != nil {
				return fmt.Errorf("identity.CompleteDiscordLogin: 建立 session 失敗: %w", err)
			}

			out = DiscordLoginResult{
				AccountID:         targetAcc.ID,
				Kind:              principal.Kind(targetAcc.Kind),
				IsAdmin:           targetAcc.IsAdmin,
				Character:         sessionChar,
				GuestMerge:        guestMerge,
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
				ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
					AccountID: callerAcc.ID,
					RevokedAt: &now,
				})
				if err != nil {
					return fmt.Errorf("identity.CompleteDiscordLogin: 撤銷遭封禁訪客的 session 失敗: %w", err)
				}
				revokedSessions = append(revokedSessions, ids...)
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
			if err := q.CreateMemberSession(ctx, sqlcgen.CreateMemberSessionParams{
				ID:                 newSessionID,
				TokenHash:          tokenHash,
				AccountID:          callerAcc.ID,
				CurrentCharacterID: &guestChar.ID,
				CreatedAt:          now,
				ExpiresAt:          expiresAt,
				AbsoluteExpiresAt:  &absExpiresAt,
				UserAgent:          truncateUserAgent(in.UserAgent),
				Ip:                 validIP(in.IP),
			}); err != nil {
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
		if err := q.CreateMemberSession(ctx, sqlcgen.CreateMemberSessionParams{
			ID:                 newSessionID,
			TokenHash:          tokenHash,
			AccountID:          newAccountID,
			CurrentCharacterID: nil,
			CreatedAt:          now,
			ExpiresAt:          expiresAt,
			AbsoluteExpiresAt:  &absExpiresAt,
			UserAgent:          truncateUserAgent(in.UserAgent),
			Ip:                 validIP(in.IP),
		}); err != nil {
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
	if mergedGuestID != uuid.Nil {
		m.logger.InfoContext(ctx, "Discord 登入完成訪客帳號合併",
			slog.String("account_id", out.AccountID.String()),
			slog.String("guest_account_id", mergedGuestID.String()),
		)
	}
	return out, nil
}

// LinkDiscord 為已登入會員綁定 Discord；若該 Discord 已屬於另一個帳號則回傳合併預覽與一次性確認憑證。
func (m *Module) LinkDiscord(ctx context.Context, p principal.Principal, in LinkDiscordInput) (LinkDiscordResult, error) {
	if !p.HasSession() {
		return LinkDiscordResult{}, apperr.ErrSessionRequired
	}
	if err := canLinkDiscord(p.Kind); err != nil {
		return LinkDiscordResult{}, err
	}
	if in.Code == "" {
		return LinkDiscordResult{}, ErrOAuthFailed
	}
	verifier, exp, err := m.oauthState.verify(m.clock.Now(), in.StateCookie, in.State, DiscordIntentLink, p.AccountID)
	if err != nil {
		return LinkDiscordResult{}, err
	}
	if !m.oauthStateGuard.consume(ctx, in.State, exp) {
		return LinkDiscordResult{}, ErrOAuthStateInvalid
	}
	if m.discord == nil {
		return LinkDiscordResult{}, ErrDiscordUnavailable
	}
	discordUser, err := m.discord.ExchangeAndIdentify(ctx, in.Code, verifier)
	if err != nil {
		if errors.Is(err, discord.ErrInvalidGrant) {
			return LinkDiscordResult{}, ErrOAuthFailed
		}
		return LinkDiscordResult{}, ErrDiscordUnavailable.WithCause(err)
	}

	ids, err := newIDs(1)
	if err != nil {
		return LinkDiscordResult{}, err
	}
	newIdentityID := ids[0]
	mergeToken, mergeTokenHash, err := crypto.NewToken()
	if err != nil {
		return LinkDiscordResult{}, err
	}

	var (
		out             LinkDiscordResult
		revokedSessions []uuid.UUID
		staleSession    uuid.UUID
		bizErr          error
		bannedAccountID uuid.UUID
	)

	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = LinkDiscordResult{}
		revokedSessions = nil
		staleSession = uuid.Nil
		bizErr = nil
		bannedAccountID = uuid.Nil

		now := m.clock.Now()
		q := sqlcgen.New(tx)

		preBySubject, err := q.FindAuthIdentityByProviderSubject(ctx, sqlcgen.FindAuthIdentityByProviderSubjectParams{
			Provider: providerDiscord,
			Subject:  discordUser.ID,
		})
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("identity.LinkDiscord: 預先查詢 Discord 綁定失敗: %w", err)
		}

		lockIDs := []uuid.UUID{p.AccountID}
		if err == nil && preBySubject.AccountID != p.AccountID {
			lockIDs = append(lockIDs, preBySubject.AccountID)
		}
		accounts, err := lockAccountsMap(ctx, q, lockIDs...)
		if err != nil {
			return err
		}

		callerAcc, callerOK := accounts[p.AccountID]
		_, sessErr := q.FindActiveSessionByID(ctx, sqlcgen.FindActiveSessionByIDParams{
			ID:        p.SessionID,
			AccountID: p.AccountID,
			Now:       now,
		})
		if !callerOK || db.IsNoRows(sessErr) {
			staleSession = p.SessionID
			return apperr.ErrSessionRequired
		}
		if sessErr != nil {
			return fmt.Errorf("identity.LinkDiscord: 檢查 session 失敗: %w", sessErr)
		}
		if err := canLinkDiscord(principal.Kind(callerAcc.Kind)); err != nil {
			return err
		}

		curBySubject, subErr := q.FindAuthIdentityByProviderSubject(ctx, sqlcgen.FindAuthIdentityByProviderSubjectParams{
			Provider: providerDiscord,
			Subject:  discordUser.ID,
		})
		if subErr != nil && !db.IsNoRows(subErr) {
			return fmt.Errorf("identity.LinkDiscord: 重查 Discord 綁定失敗: %w", subErr)
		}
		_, callerIdentErr := q.FindAuthIdentityByAccountProvider(ctx, sqlcgen.FindAuthIdentityByAccountProviderParams{
			AccountID: p.AccountID,
			Provider:  providerDiscord,
		})
		if callerIdentErr != nil && !db.IsNoRows(callerIdentErr) {
			return fmt.Errorf("identity.LinkDiscord: 重查呼叫端綁定狀態失敗: %w", callerIdentErr)
		}

		// 已綁在自己身上：確認未封禁後直接回傳成功。
		if subErr == nil && curBySubject.AccountID == p.AccountID {
			banned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
				AccountID: p.AccountID,
				Now:       &now,
			})
			if err != nil {
				return fmt.Errorf("identity.LinkDiscord: 檢查呼叫端封禁狀態失敗: %w", err)
			}
			if banErr := canUseAccountForLogin(banned); banErr != nil {
				ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
					AccountID: p.AccountID,
					RevokedAt: &now,
				})
				if err != nil {
					return fmt.Errorf("identity.LinkDiscord: 撤銷遭封禁帳號的 session 失敗: %w", err)
				}
				revokedSessions = append(revokedSessions, ids...)
				bannedAccountID = p.AccountID
				bizErr = banErr
				return nil
			}
			out = LinkDiscordResult{Linked: true, HasPIN: callerAcc.PinHash != nil}
			return nil
		}

		if callerIdentErr == nil {
			return ErrDiscordAlreadyLinked
		}

		if db.IsNoRows(subErr) {
			callerBanned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
				AccountID: p.AccountID,
				Now:       &now,
			})
			if err != nil {
				return fmt.Errorf("identity.LinkDiscord: 檢查呼叫端封禁狀態失敗: %w", err)
			}
			identBanned, err := q.HasActiveBanForIdentity(ctx, sqlcgen.HasActiveBanForIdentityParams{
				Provider: providerDiscord,
				Subject:  discordUser.ID,
				Now:      &now,
			})
			if err != nil {
				return fmt.Errorf("identity.LinkDiscord: 檢查登入身分封禁狀態失敗: %w", err)
			}
			if callerBanned || identBanned {
				ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
					AccountID: p.AccountID,
					RevokedAt: &now,
				})
				if err != nil {
					return fmt.Errorf("identity.LinkDiscord: 撤銷遭封禁帳號的 session 失敗: %w", err)
				}
				revokedSessions = append(revokedSessions, ids...)
				bannedAccountID = p.AccountID
				bizErr = ErrAccountBanned
				return nil
			}

			err = q.InsertAuthIdentity(ctx, sqlcgen.InsertAuthIdentityParams{
				ID:        newIdentityID,
				AccountID: p.AccountID,
				Provider:  providerDiscord,
				Subject:   discordUser.ID,
				CreatedAt: now,
			})
			if db.IsUniqueViolation(err, "auth_identities_account_provider_uq") || db.IsUniqueViolation(err, "auth_identities_provider_subject_uq") {
				return ErrDiscordAlreadyLinked
			}
			if err != nil {
				return fmt.Errorf("identity.LinkDiscord: 新增登入身分失敗: %w", err)
			}
			out = LinkDiscordResult{Linked: true, HasPIN: callerAcc.PinHash != nil}
			return nil
		}

		// Discord 已綁定另一個帳號：鎖定雙方角色並建立合併預覽。
		sourceAcc, ok := accounts[curBySubject.AccountID]
		if !ok || sourceAcc.Kind != string(principal.KindMember) || sourceAcc.MergedInto != nil {
			return ErrDiscordAlreadyLinked
		}

		chars, err := q.ListCharactersByAccountsForUpdate(ctx, []uuid.UUID{sourceAcc.ID, callerAcc.ID})
		if err != nil {
			return fmt.Errorf("identity.LinkDiscord: 鎖定角色失敗: %w", err)
		}

		sourceBanned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
			AccountID: sourceAcc.ID,
			Now:       &now,
		})
		if err != nil {
			return fmt.Errorf("identity.LinkDiscord: 檢查來源帳號封禁狀態失敗: %w", err)
		}
		targetBanned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
			AccountID: callerAcc.ID,
			Now:       &now,
		})
		if err != nil {
			return fmt.Errorf("identity.LinkDiscord: 檢查目標帳號封禁狀態失敗: %w", err)
		}

		blockers := []MergeBlocker{}
		if sourceBanned {
			ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
				AccountID: sourceAcc.ID,
				RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.LinkDiscord: 撤銷遭封禁來源帳號的 session 失敗: %w", err)
			}
			revokedSessions = append(revokedSessions, ids...)
			blockers = append(blockers, MergeBlocker{
				Code:    "SOURCE_ACCOUNT_BANNED",
				Message: "這個 Discord 所屬帳號目前已被封禁，無法合併",
			})
		}
		if targetBanned {
			ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
				AccountID: callerAcc.ID,
				RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.LinkDiscord: 撤銷遭封禁目標帳號的 session 失敗: %w", err)
			}
			revokedSessions = append(revokedSessions, ids...)
			blockers = append(blockers, MergeBlocker{
				Code:    "TARGET_ACCOUNT_BANNED",
				Message: "目前帳號已被封禁，無法合併",
			})
		}

		sourceChars := summarizeCharacters(chars, sourceAcc.ID)
		targetChars := summarizeCharacters(chars, callerAcc.ID)
		warnings := buildMergeWarnings(sourceAcc, sourceChars, targetChars)

		preview := MergePreview{
			SourceAccount: MergeAccountSummary{
				ID:         sourceAcc.ID,
				HasPIN:     sourceAcc.PinHash != nil,
				HasDiscord: true,
				Characters: sourceChars,
			},
			TargetAccount: MergeAccountSummary{
				ID:         callerAcc.ID,
				HasPIN:     callerAcc.PinHash != nil,
				HasDiscord: false,
				Characters: targetChars,
			},
			Blockers: blockers,
			Warnings: warnings,
		}
		if len(blockers) == 0 {
			expiresAt := now.Add(mergeIntentTTL)
			if err := q.InsertMergeIntent(ctx, sqlcgen.InsertMergeIntentParams{
				TokenHash:       mergeTokenHash,
				SourceAccountID: sourceAcc.ID,
				TargetAccountID: callerAcc.ID,
				ExpiresAt:       expiresAt,
			}); err != nil {
				return fmt.Errorf("identity.LinkDiscord: 建立合併確認憑證失敗: %w", err)
			}
			preview.MergeToken = &mergeToken
			preview.ExpiresAt = &expiresAt
		}
		out = LinkDiscordResult{Linked: false, MergePreview: &preview}
		return nil
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return LinkDiscordResult{}, err
	}

	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if bizErr != nil {
		if errors.Is(bizErr, ErrAccountBanned) {
			m.logger.WarnContext(ctx, "綁定 Discord 因封禁被拒絕",
				slog.String("account_id", bannedAccountID.String()),
			)
		}
		return LinkDiscordResult{}, bizErr
	}
	return out, nil
}

// UnlinkDiscord 解除會員的 Discord 綁定；帳號必須保留快速登入（PIN 與至少一個未停用且有代碼的角色）。
func (m *Module) UnlinkDiscord(ctx context.Context, p principal.Principal) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	if p.Kind != principal.KindMember {
		return apperr.ErrMemberRequired
	}

	var (
		staleSession    uuid.UUID
		revokedSessions []uuid.UUID
		bizErr          error
	)
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		staleSession = uuid.Nil
		revokedSessions = nil
		bizErr = nil

		now := m.clock.Now()
		q := sqlcgen.New(tx)
		acc, _, stale, err := lockAccountAndVerifySession(ctx, q, p, now)
		if err != nil {
			staleSession = stale
			return err
		}
		if acc.Kind != string(principal.KindMember) {
			return apperr.ErrMemberRequired
		}
		banned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
			AccountID: p.AccountID,
			Now:       &now,
		})
		if err != nil {
			return fmt.Errorf("identity.UnlinkDiscord: 檢查帳號封禁狀態失敗: %w", err)
		}
		if banned {
			ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
				AccountID: p.AccountID,
				RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.UnlinkDiscord: 撤銷遭封禁帳號的 session 失敗: %w", err)
			}
			revokedSessions = ids
			bizErr = ErrAccountBanned
			return nil
		}
		_, identErr := q.FindAuthIdentityByAccountProvider(ctx, sqlcgen.FindAuthIdentityByAccountProviderParams{
			AccountID: p.AccountID,
			Provider:  providerDiscord,
		})
		if db.IsNoRows(identErr) {
			return nil
		}
		if identErr != nil {
			return fmt.Errorf("identity.UnlinkDiscord: 查詢登入身分失敗: %w", identErr)
		}

		chars, err := q.ListCharactersByAccountForUpdate(ctx, p.AccountID)
		if err != nil {
			return fmt.Errorf("identity.UnlinkDiscord: 鎖定角色失敗: %w", err)
		}
		if err := canUnlinkDiscord(principal.Kind(acc.Kind), acc.PinHash != nil, countUsableQuickLoginCharacters(chars)); err != nil {
			return err
		}
		if _, err := q.DeleteAuthIdentityByAccountProvider(ctx, sqlcgen.DeleteAuthIdentityByAccountProviderParams{
			AccountID: p.AccountID,
			Provider:  providerDiscord,
		}); err != nil {
			return fmt.Errorf("identity.UnlinkDiscord: 刪除登入身分失敗: %w", err)
		}
		if err := q.DeleteMergeIntentsForAccount(ctx, p.AccountID); err != nil {
			return fmt.Errorf("identity.UnlinkDiscord: 清除合併確認憑證失敗: %w", err)
		}
		return nil
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return err
	}
	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if bizErr != nil {
		if errors.Is(bizErr, ErrAccountBanned) {
			m.logger.WarnContext(ctx, "解除 Discord 綁定因封禁被拒絕",
				slog.String("account_id", p.AccountID.String()),
			)
		}
		return bizErr
	}
	return nil
}

func countUsableQuickLoginCharacters(chars []sqlcgen.IdentityCharacter) int {
	n := 0
	for _, c := range chars {
		if c.DeletedAt == nil && c.Code != nil {
			n++
		}
	}
	return n
}

func pickPrimaryOrFirstActiveCharacter(chars []sqlcgen.IdentityCharacter, accountID uuid.UUID) *sqlcgen.IdentityCharacter {
	var first *sqlcgen.IdentityCharacter
	for i := range chars {
		c := &chars[i]
		if c.AccountID != accountID || c.DeletedAt != nil {
			continue
		}
		if c.IsPrimary {
			return c
		}
		if first == nil || c.CreatedAt.Before(first.CreatedAt) || (c.CreatedAt.Equal(first.CreatedAt) && c.ID.String() < first.ID.String()) {
			first = c
		}
	}
	return first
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

func summarizeCharacters(chars []sqlcgen.IdentityCharacter, accountID uuid.UUID) []MergeCharacterSummary {
	out := []MergeCharacterSummary{}
	for _, c := range chars {
		if c.AccountID != accountID {
			continue
		}
		out = append(out, MergeCharacterSummary{
			ID:         c.ID,
			Code:       c.Code,
			Name:       c.Name,
			JobClassID: c.JobClassID,
			Level:      c.Level,
			IsPrimary:  c.IsPrimary,
			IsActive:   c.DeletedAt == nil,
		})
	}
	return out
}

func buildMergeWarnings(sourceAcc sqlcgen.LockAccountsForUpdateRow, sourceChars, targetChars []MergeCharacterSummary) []string {
	warnings := []string{}
	if sourceAcc.PinHash != nil {
		warnings = append(warnings, "合併後來源帳號將無法再使用快速登入，會保留目前帳號的 PIN")
	}
	if len(sourceChars) > 0 && hasActiveCharacterSummary(targetChars) {
		warnings = append(warnings, "來源帳號的角色將併入目前帳號，主要角色維持目前帳號原本的設定")
	}
	return warnings
}

func hasActiveCharacterSummary(chars []MergeCharacterSummary) bool {
	for _, c := range chars {
		if c.IsActive {
			return true
		}
	}
	return false
}
