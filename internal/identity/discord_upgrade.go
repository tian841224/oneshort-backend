// 用途：核對短效 Discord 升級授權、原訪客 session 與確認的角色資料，在同一交易內完成會員升級。

package identity

import (
	"context"
	"fmt"
	"net/netip"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const discordUpgradeTTL = 5 * time.Minute

// DiscordUpgradeInput 的 Grant 僅由 HTTP 端點讀取 HttpOnly cookie，不得放入回應或日誌。
type DiscordUpgradeInput struct {
	UpgradeID  uuid.UUID
	Grant      string
	PlayerCode string
	Name       string
	JobClassID int16
	Level      int
	UserAgent  string
	IP         netip.Addr
}

// CompleteDiscordUpgrade 不再向 Discord 交換授權。角色資料可修正重送，失效的授權需重新取得。
func (m *Module) CompleteDiscordUpgrade(ctx context.Context, p principal.Principal, in DiscordUpgradeInput) (DiscordLoginResult, error) {
	if !p.HasSession() {
		return DiscordLoginResult{}, apperr.ErrSessionRequired
	}
	if !p.IsGuest() || in.Grant == "" || in.UpgradeID == uuid.Nil {
		return DiscordLoginResult{}, ErrOAuthStateInvalid
	}
	prof, err := validateRequiredProfile(&in.Name, &in.JobClassID, &in.Level)
	if err != nil {
		return DiscordLoginResult{}, err
	}
	playerCode, err := normalizePlayerCode(in.PlayerCode)
	if err != nil {
		return DiscordLoginResult{}, err
	}
	grantHash := crypto.HashToken(in.Grant)
	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return DiscordLoginResult{}, err
	}
	ids, err := newIDs(2)
	if err != nil {
		return DiscordLoginResult{}, err
	}

	var (
		out     DiscordLoginResult
		bizErr  error
		stale   uuid.UUID
		revoked []uuid.UUID
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out, bizErr, stale, revoked = DiscordLoginResult{}, nil, uuid.Nil, nil
		q := sqlcgen.New(tx)
		subject, err := q.FindPendingDiscordUpgrade(ctx, sqlcgen.FindPendingDiscordUpgradeParams{
			SessionID: p.SessionID, UpgradeID: in.UpgradeID, TokenHash: grantHash, Now: m.clock.Now(),
		})
		if db.IsNoRows(err) {
			return ErrOAuthStateInvalid
		}
		if err != nil {
			return fmt.Errorf("identity.CompleteDiscordUpgrade: 查詢授權失敗: %w", err)
		}
		// 與登入、綁定及封禁採用相同鎖序。授權期間 Discord 的歸屬和封禁狀態都可能改變。
		if err := q.LockDiscordAssignment(ctx, subject); err != nil {
			return fmt.Errorf("identity.CompleteDiscordUpgrade: 鎖定 Discord 身分失敗: %w", err)
		}
		// 若封禁導致訪客離隊，持有隊伍鎖的交易仍須能檢查通知收件人的外鍵。
		accounts, err := lockAccountsNoKeyUpdate(ctx, q, []uuid.UUID{p.AccountID})
		if err != nil {
			return err
		}
		acc, _, staleSession, err := m.verifyLockedCaller(ctx, q, p, accounts)
		stale = staleSession
		if err != nil {
			return err
		}
		if !canUpgradeGuestAccount(principal.Kind(acc.Kind), acc.GuestExpiredAt != nil) {
			return ErrOAuthStateInvalid
		}
		ch, err := q.GetPrimaryCharacterForUpdate(ctx, acc.ID)
		if err != nil {
			return fmt.Errorf("identity.CompleteDiscordUpgrade: 鎖定訪客角色失敗: %w", err)
		}
		now := m.clock.Now()
		consumed, err := q.ConsumePendingDiscordUpgrade(ctx, sqlcgen.ConsumePendingDiscordUpgradeParams{
			SessionID: p.SessionID, UpgradeID: in.UpgradeID, TokenHash: grantHash, Subject: subject, Now: now,
		})
		if err != nil {
			return fmt.Errorf("identity.CompleteDiscordUpgrade: 消費授權失敗: %w", err)
		}
		if consumed != 1 {
			return ErrOAuthStateInvalid
		}

		banned, err := q.HasActiveBanForIdentity(ctx, sqlcgen.HasActiveBanForIdentityParams{
			Provider: providerDiscord, Subject: subject, Now: &now,
		})
		if err != nil {
			return fmt.Errorf("identity.CompleteDiscordUpgrade: 檢查封禁失敗: %w", err)
		}
		if banErr := canUseAccountForLogin(banned); banErr != nil {
			// 回呼後若其他帳號已綁定這個 Discord，封禁只適用該帳號。持有身分鎖時確認歸屬。
			_, err = q.FindAuthIdentityByProviderSubject(ctx, sqlcgen.FindAuthIdentityByProviderSubjectParams{
				Provider: providerDiscord, Subject: subject,
			})
			if err == nil {
				bizErr = ErrDiscordTaken
				return nil
			}
			if !db.IsNoRows(err) {
				return fmt.Errorf("identity.CompleteDiscordUpgrade: 確認遭封禁的 Discord 歸屬失敗: %w", err)
			}
			out.GuestEnded, revoked, err = m.endGuest(ctx, tx, acc.ID, now)
			if err != nil {
				return fmt.Errorf("identity.CompleteDiscordUpgrade: 結束遭封禁的訪客身分失敗: %w", err)
			}
			bizErr = banErr
			return nil
		}
		// 先嘗試綁定。若別的帳號已綁定或同時搶先提交，只消耗授權，保留原訪客。
		bound, err := q.TryBindDiscordForGuestUpgrade(ctx, sqlcgen.TryBindDiscordForGuestUpgradeParams{
			ID: ids[0], AccountID: acc.ID, Subject: subject, CreatedAt: now,
		})
		if db.IsUniqueViolation(err, "auth_identities_account_provider_uq") {
			return ErrOAuthStateInvalid
		}
		if err != nil {
			return fmt.Errorf("identity.CompleteDiscordUpgrade: 新增登入身分失敗: %w", err)
		}
		if bound == 0 {
			bizErr = ErrDiscordTaken
			return nil
		}

		n, err := q.UpgradeGuestAccountWithDiscord(ctx, sqlcgen.UpgradeGuestAccountWithDiscordParams{
			ID: acc.ID, UpgradedAt: &now,
		})
		if err != nil {
			return fmt.Errorf("identity.CompleteDiscordUpgrade: 升級訪客帳號失敗: %w", err)
		}
		if n != 1 {
			return ErrOAuthStateInvalid
		}
		session := newMemberSession(ids[1], tokenHash, in.UserAgent, in.IP, now)
		revoked, err = session.finishGuestUpgrade(ctx, q, p.SessionID, sqlcgen.UpgradeGuestCharacterParams{
			ID: ch.ID, AccountID: acc.ID, PlayerCode: &playerCode, Name: prof.name,
			JobClassID: prof.jobClassID, Level: prof.level, UpdatedAt: now,
		})
		if err != nil {
			return err
		}
		out = DiscordLoginResult{
			AccountID: acc.ID, Kind: principal.KindMember,
			Character: &LoginCharacter{ID: ch.ID, PlayerCode: &playerCode, Name: prof.name, JobClassID: prof.jobClassID, Level: prof.level},
			Token:     token, CookieMaxAge: memberSessionAbsoluteMax,
			ExpiresAt: session.expiresAt, AbsoluteExpiresAt: session.absoluteExpiresAt,
		}
		return nil
	})
	if err != nil {
		if stale != uuid.Nil {
			m.ForgetSession(stale)
		}
		return DiscordLoginResult{}, err
	}
	m.forgetAndBroadcastRevoked(ctx, revoked)
	return out, bizErr
}
