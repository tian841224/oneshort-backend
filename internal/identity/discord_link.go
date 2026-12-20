// 用途：會員 Discord 綁定與解除綁定，於同一交易內檢查最新身分、封禁與可用登入方式。

package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// LinkDiscordInput 是會員綁定 Discord 的輸入。
type LinkDiscordInput struct {
	Code        string
	State       string
	StateCookie string
}

// LinkDiscordResult 是綁定 Discord 的結果。
type LinkDiscordResult struct {
	HasPIN bool
}

// LinkDiscord 為已登入會員綁定 Discord。這個 Discord 已綁在其他帳號時回傳 ErrDiscordTaken，需由原帳號先解除綁定。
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

		q := sqlcgen.New(tx)
		if err := q.LockDiscordAssignment(ctx, discordUser.ID); err != nil {
			return fmt.Errorf("identity.LinkDiscord: 鎖定 Discord 身分失敗: %w", err)
		}

		accounts, err := lockAccountsMap(ctx, q, p.AccountID)
		if err != nil {
			return err
		}

		now := m.clock.Now()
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
			out = LinkDiscordResult{HasPIN: callerAcc.PinHash != nil}
			return nil
		}

		if callerIdentErr == nil {
			return ErrDiscordAlreadyLinked
		}

		// 封禁先於「已綁其他帳號」判斷：Discord 身分被封禁時一律回封禁錯誤，不透露它是否已綁在其他帳號。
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

		if subErr == nil {
			return ErrDiscordTaken
		}

		err = q.InsertAuthIdentity(ctx, sqlcgen.InsertAuthIdentityParams{
			ID:        newIdentityID,
			AccountID: p.AccountID,
			Provider:  providerDiscord,
			Subject:   discordUser.ID,
			CreatedAt: now,
		})
		if db.IsUniqueViolation(err, "auth_identities_provider_subject_uq") {
			return ErrDiscordTaken
		}
		if db.IsUniqueViolation(err, "auth_identities_account_provider_uq") {
			return ErrDiscordAlreadyLinked
		}
		if err != nil {
			return fmt.Errorf("identity.LinkDiscord: 新增登入身分失敗: %w", err)
		}
		out = LinkDiscordResult{HasPIN: callerAcc.PinHash != nil}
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

		q := sqlcgen.New(tx)
		acc, _, stale, err := m.lockAccountAndVerifySession(ctx, q, p)
		if err != nil {
			staleSession = stale
			return err
		}
		if acc.Kind != string(principal.KindMember) {
			return apperr.ErrMemberRequired
		}
		now := m.clock.Now()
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
		if err := canUnlinkDiscord(principal.Kind(acc.Kind), acc.PinHash != nil, countCodedCharacters(chars)); err != nil {
			return err
		}
		if _, err := q.DeleteAuthIdentityByAccountProvider(ctx, sqlcgen.DeleteAuthIdentityByAccountProviderParams{
			AccountID: p.AccountID,
			Provider:  providerDiscord,
		}); err != nil {
			return fmt.Errorf("identity.UnlinkDiscord: 刪除登入身分失敗: %w", err)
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

// countCodedCharacters 計算有角色代碼的角色數，含已停用的角色。
func countCodedCharacters(chars []sqlcgen.IdentityCharacter) int {
	n := 0
	for _, c := range chars {
		if c.Code != nil {
			n++
		}
	}
	return n
}
