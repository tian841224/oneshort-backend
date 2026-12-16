// 用途：確認會員對會員帳號合併的寫入用例 ConfirmAccountMerge（POST /me/account-merges）：
// 驗證並一次性消費 merge_intents 憑證，在單一交易內鎖定雙方帳號與角色、重驗封禁及其他阻擋項目、
// 搬移各模組的會員資料、角色與 Discord 綁定，撤銷來源帳號 session 並為目前裝置換發新 session。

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
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// ConfirmAccountMergeInput 是確認帳號合併的輸入。
type ConfirmAccountMergeInput struct {
	MergeToken string
	UserAgent  string
	IP         netip.Addr
}

// ConfirmAccountMergeResult 是帳號合併成功後的結果。Token 只能放進 cookie，不能寫進 log 或回應 body。
type ConfirmAccountMergeResult struct {
	AccountID         uuid.UUID
	Kind              principal.Kind
	IsAdmin           bool
	Character         *DiscordLoginCharacter
	HasPIN            bool
	HasDiscord        bool
	Token             string
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// ConfirmAccountMerge 以一次性合併確認憑證將來源會員帳號併入目前登入的目標會員帳號。
func (m *Module) ConfirmAccountMerge(ctx context.Context, p principal.Principal, in ConfirmAccountMergeInput) (ConfirmAccountMergeResult, error) {
	if !p.HasSession() {
		return ConfirmAccountMergeResult{}, apperr.ErrSessionRequired
	}
	if err := canConfirmAccountMerge(p.Kind); err != nil {
		return ConfirmAccountMergeResult{}, err
	}
	if !crypto.ValidToken(in.MergeToken) {
		return ConfirmAccountMergeResult{}, ErrMergeTokenInvalid
	}
	mergeTokenHash := crypto.HashToken(in.MergeToken)

	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return ConfirmAccountMergeResult{}, err
	}
	ids, err := newIDs(1)
	if err != nil {
		return ConfirmAccountMergeResult{}, err
	}
	newSessionID := ids[0]

	var (
		out             ConfirmAccountMergeResult
		revokedSessions []uuid.UUID
		staleSession    uuid.UUID
		bizErr          error
		bannedAccountID uuid.UUID
		mergedSourceID  uuid.UUID
	)

	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = ConfirmAccountMergeResult{}
		revokedSessions = nil
		staleSession = uuid.Nil
		bizErr = nil
		bannedAccountID = uuid.Nil
		mergedSourceID = uuid.Nil

		q := sqlcgen.New(tx)

		intent, err := q.FindMergeIntentByTokenHash(ctx, mergeTokenHash)
		if db.IsNoRows(err) {
			return ErrMergeTokenInvalid
		}
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 查詢合併確認憑證失敗: %w", err)
		}
		if intent.TargetAccountID != p.AccountID || !intent.ExpiresAt.After(m.clock.Now()) {
			return ErrMergeTokenInvalid
		}
		if err := q.LockDiscordAssignment(ctx, intent.Subject); err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 鎖定 Discord 身分失敗: %w", err)
		}

		// 合併保留帳號和角色主鍵。持有公會或隊伍鎖的交易仍須能檢查通知外鍵。
		accountIDs := []uuid.UUID{intent.SourceAccountID, intent.TargetAccountID}
		accounts, err := lockAccountsNoKeyUpdate(ctx, q, accountIDs)
		if err != nil {
			return err
		}

		now := m.clock.Now()
		newSession := newMemberSession(newSessionID, tokenHash, in.UserAgent, in.IP, now)
		targetAcc, targetOK := accounts[p.AccountID]
		session, sessErr := q.FindActiveSessionByID(ctx, sqlcgen.FindActiveSessionByIDParams{
			ID:        p.SessionID,
			AccountID: p.AccountID,
			Now:       now,
		})
		if !targetOK || db.IsNoRows(sessErr) {
			staleSession = p.SessionID
			return apperr.ErrSessionRequired
		}
		if sessErr != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 檢查 session 失敗: %w", sessErr)
		}
		if err := canConfirmAccountMerge(principal.Kind(targetAcc.Kind)); err != nil {
			return err
		}

		sourceAcc, sourceOK := accounts[intent.SourceAccountID]
		if !sourceOK {
			return ErrMergeTokenInvalid
		}
		if err := canMergeAccounts(
			principal.Kind(sourceAcc.Kind),
			principal.Kind(targetAcc.Kind),
			sourceAcc.MergedInto != nil,
			targetAcc.MergedInto != nil,
		); err != nil {
			return err
		}

		consumed, err := q.ConsumeMergeIntent(ctx, sqlcgen.ConsumeMergeIntentParams{
			TokenHash:       mergeTokenHash,
			TargetAccountID: p.AccountID,
			Now:             now,
		})
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 消費合併確認憑證失敗: %w", err)
		}
		if consumed != 1 {
			return ErrMergeTokenInvalid
		}

		chars, err := q.LockAccountMergeCharacters(ctx, accountIDs)
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 鎖定角色失敗: %w", err)
		}

		sourceBanned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
			AccountID: sourceAcc.ID,
			Now:       &now,
		})
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 檢查來源帳號封禁狀態失敗: %w", err)
		}
		targetBanned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
			AccountID: targetAcc.ID,
			Now:       &now,
		})
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 檢查目標帳號封禁狀態失敗: %w", err)
		}
		if sourceBanned || targetBanned {
			if sourceBanned {
				ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
					AccountID: sourceAcc.ID,
					RevokedAt: &now,
				})
				if err != nil {
					return fmt.Errorf("identity.ConfirmAccountMerge: 撤銷遭封禁來源帳號的 session 失敗: %w", err)
				}
				revokedSessions = append(revokedSessions, ids...)
				bannedAccountID = sourceAcc.ID
			}
			if targetBanned {
				ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
					AccountID: targetAcc.ID,
					RevokedAt: &now,
				})
				if err != nil {
					return fmt.Errorf("identity.ConfirmAccountMerge: 撤銷遭封禁目標帳號的 session 失敗: %w", err)
				}
				revokedSessions = append(revokedSessions, ids...)
				bannedAccountID = targetAcc.ID
			}
			bizErr = ErrAccountBanned
			return nil
		}

		if sourceIdentity, err := q.FindAuthIdentityByAccountProvider(ctx, sqlcgen.FindAuthIdentityByAccountProviderParams{
			AccountID: sourceAcc.ID,
			Provider:  providerDiscord,
		}); db.IsNoRows(err) {
			return ErrMergeTokenInvalid
		} else if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 檢查來源帳號登入身分失敗: %w", err)
		} else if sourceIdentity.Subject != intent.Subject {
			return ErrMergeTokenInvalid
		}

		if _, err := q.FindAuthIdentityByAccountProvider(ctx, sqlcgen.FindAuthIdentityByAccountProviderParams{
			AccountID: targetAcc.ID,
			Provider:  providerDiscord,
		}); err == nil {
			return ErrDiscordAlreadyLinked
		} else if !db.IsNoRows(err) {
			return fmt.Errorf("identity.ConfirmAccountMerge: 檢查目標帳號登入身分失敗: %w", err)
		}

		blockers, err := m.parties.ListMergeBlockers(ctx, tx, sourceAcc.ID, targetAcc.ID)
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 查詢合併阻擋項目失敗: %w", err)
		}
		if len(blockers) != 0 {
			// 保留兩個帳號的角色與登入狀態，只提交一次性憑證的消耗。
			bizErr = ErrMergeBlocked
			return nil
		}

		if err := m.mergeMemberData(ctx, tx, sourceAcc.ID, targetAcc.ID); err != nil {
			return err
		}

		var targetActiveCurrent *sqlcgen.IdentityCharacter
		if session.CurrentCharacterID != nil {
			targetActiveCurrent = findActiveCharacterByID(chars, targetAcc.ID, *session.CurrentCharacterID)
		}
		targetActivePrimary := pickPrimaryOrFirstActiveCharacter(chars, targetAcc.ID)
		sourcePromote := pickPrimaryOrFirstActiveCharacter(chars, sourceAcc.ID)

		if _, err := q.MoveCharactersToAccount(ctx, sqlcgen.MoveCharactersToAccountParams{
			TargetAccountID: targetAcc.ID,
			UpdatedAt:       now,
			SourceAccountID: sourceAcc.ID,
		}); err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 搬移角色失敗: %w", err)
		}

		var (
			currentCharID *uuid.UUID
			sessionChar   *DiscordLoginCharacter
		)
		switch {
		case targetActiveCurrent != nil:
			id := targetActiveCurrent.ID
			currentCharID = &id
			sessionChar = loginCharFromRow(*targetActiveCurrent)
		case targetActivePrimary != nil:
			id := targetActivePrimary.ID
			currentCharID = &id
			sessionChar = loginCharFromRow(*targetActivePrimary)
		case sourcePromote != nil:
			// 目標帳號原本沒有啟用角色時，從來源帳號補選一個主角色。
			promoted, err := q.SetPrimaryCharacter(ctx, sqlcgen.SetPrimaryCharacterParams{
				UpdatedAt: now,
				ID:        sourcePromote.ID,
				AccountID: targetAcc.ID,
			})
			if err != nil {
				return fmt.Errorf("identity.ConfirmAccountMerge: 推舉來源帳號主角色失敗: %w", err)
			}
			id := promoted.ID
			currentCharID = &id
			sessionChar = loginCharFromRow(promoted)
		}

		movedIdentities, err := q.MoveAuthIdentitiesToAccount(ctx, sqlcgen.MoveAuthIdentitiesToAccountParams{
			TargetAccountID: targetAcc.ID,
			SourceAccountID: sourceAcc.ID,
		})
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 搬移登入身分失敗: %w", err)
		}
		if movedIdentities != 1 {
			return fmt.Errorf("identity.ConfirmAccountMerge: 搬移登入身分預期影響 1 筆，實際為 %d 筆", movedIdentities)
		}

		marked, err := q.MarkAccountMerged(ctx, sqlcgen.MarkAccountMergedParams{
			TargetAccountID: &targetAcc.ID,
			SourceAccountID: sourceAcc.ID,
		})
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 標記來源帳號已合併失敗: %w", err)
		}
		if marked != 1 {
			return fmt.Errorf("identity.ConfirmAccountMerge: 標記來源帳號已合併預期影響 1 筆，實際為 %d 筆", marked)
		}

		if err := q.DeleteMergeIntentsForAccount(ctx, sourceAcc.ID); err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 清除來源帳號合併確認憑證失敗: %w", err)
		}
		if err := q.DeleteMergeIntentsForAccount(ctx, targetAcc.ID); err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 清除目標帳號合併確認憑證失敗: %w", err)
		}

		sourceSessions, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
			AccountID: sourceAcc.ID,
			RevokedAt: &now,
		})
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 撤銷來源帳號 session 失敗: %w", err)
		}
		revokedSessions = append(revokedSessions, sourceSessions...)

		// 只撤銷目前裝置的目標帳號 session 並換發新 token，保留目標帳號在其他裝置的登入。
		revokedCaller, err := q.RevokeSession(ctx, sqlcgen.RevokeSessionParams{
			ID:        p.SessionID,
			AccountID: targetAcc.ID,
			RevokedAt: &now,
		})
		if err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 撤銷呼叫端 session 失敗: %w", err)
		}
		if revokedCaller > 0 {
			revokedSessions = append(revokedSessions, p.SessionID)
		}

		expiresAt := newSession.expiresAt
		absExpiresAt := newSession.absoluteExpiresAt
		if err := newSession.insert(ctx, q, targetAcc.ID, currentCharID); err != nil {
			return fmt.Errorf("identity.ConfirmAccountMerge: 建立 session 失敗: %w", err)
		}

		mergedSourceID = sourceAcc.ID
		out = ConfirmAccountMergeResult{
			AccountID:         targetAcc.ID,
			Kind:              principal.Kind(targetAcc.Kind),
			IsAdmin:           targetAcc.IsAdmin,
			Character:         sessionChar,
			HasPIN:            targetAcc.PinHash != nil,
			HasDiscord:        true,
			Token:             token,
			CookieMaxAge:      memberSessionAbsoluteMax,
			ExpiresAt:         expiresAt,
			AbsoluteExpiresAt: absExpiresAt,
		}
		return nil
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return ConfirmAccountMergeResult{}, err
	}

	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if bizErr != nil {
		if errors.Is(bizErr, ErrAccountBanned) {
			m.logger.WarnContext(ctx, "確認帳號合併因封禁被拒絕",
				slog.String("account_id", bannedAccountID.String()),
			)
		}
		return ConfirmAccountMergeResult{}, bizErr
	}
	m.logger.InfoContext(ctx, "完成會員帳號合併",
		slog.String("target_account_id", out.AccountID.String()),
		slog.String("source_account_id", mergedSourceID.String()),
	)
	return out, nil
}

// 先鎖公會再鎖隊伍。兩者都需要依原角色歸屬清除資格，因此必須在搬移角色之前完成。
func (m *Module) mergeMemberData(ctx context.Context, tx db.Tx, sourceID, targetID uuid.UUID) error {
	if err := m.guilds.MergeAccounts(ctx, tx, sourceID, targetID); err != nil {
		return fmt.Errorf("identity.ConfirmAccountMerge: 合併公會資料失敗: %w", err)
	}
	if err := m.parties.MergeAccounts(ctx, tx, sourceID, targetID); err != nil {
		return fmt.Errorf("identity.ConfirmAccountMerge: 處理隊伍授權失敗: %w", err)
	}
	if err := m.messaging.MergeAccounts(ctx, tx, sourceID, targetID); err != nil {
		return fmt.Errorf("identity.ConfirmAccountMerge: 移轉通知失敗: %w", err)
	}
	if err := m.moderation.MergeAccounts(ctx, tx, sourceID, targetID); err != nil {
		return fmt.Errorf("identity.ConfirmAccountMerge: 移轉問題回報失敗: %w", err)
	}
	return nil
}

func findActiveCharacterByID(chars []sqlcgen.IdentityCharacter, accountID, id uuid.UUID) *sqlcgen.IdentityCharacter {
	if id == uuid.Nil {
		return nil
	}
	for i := range chars {
		c := &chars[i]
		if c.AccountID == accountID && c.ID == id && c.DeletedAt == nil {
			return c
		}
	}
	return nil
}
