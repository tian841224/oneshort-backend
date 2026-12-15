// 用途：會員 Discord 綁定與解除綁定，於同一交易內檢查最新身分、封禁與可用登入方式。

package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// LinkDiscordInput 是會員綁定 Discord 的輸入。
type LinkDiscordInput struct {
	Code        string
	State       string
	StateCookie string
}

// LinkDiscordResult 是綁定 Discord 的結果：Linked 為 true 表示直接綁定完成；否則附帶 MergePreview。
type LinkDiscordResult struct {
	Linked       bool
	HasPIN       bool
	MergePreview *MergePreview
}

// LinkDiscord 為已登入會員綁定 Discord。若屬於另一個帳號則回傳合併預覽，沒有阻擋項目才核發一次性憑證。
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

		q := sqlcgen.New(tx)
		if err := q.LockDiscordAssignment(ctx, discordUser.ID); err != nil {
			return fmt.Errorf("identity.LinkDiscord: 鎖定 Discord 身分失敗: %w", err)
		}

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

		related, err := m.parties.ListMergeBlockers(ctx, tx, sourceAcc.ID, callerAcc.ID)
		if err != nil {
			return fmt.Errorf("identity.LinkDiscord: 查詢合併阻擋項目失敗: %w", err)
		}
		blockers = append(blockers, related...)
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
