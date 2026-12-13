// 用途：隊伍密碼驗證：驗證成功時記下 24 小時的「檢視詳情」授權，
// 授權不代表成員資格。限流類別 party_password 只計密碼錯誤：比對前先扣額度，密碼正確再退還，
// 這樣平行送出大量猜測也擋得住。限流呼叫 Redis，所以放在交易之外。

package party

import (
	"context"
	"crypto/subtle"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// grantPurgeBatch 是清除過期授權時一次刪除的筆數上限。
const grantPurgeBatch = 500

// VerifyPasswordInput 是驗證隊伍密碼的輸入。ClientIP 是已正規化的來源 IP key（IPv6 以 /64 計）。
type VerifyPasswordInput struct {
	PartyID  uuid.UUID
	Password string
	ClientIP string
}

// VerifyPassword 驗證隊伍密碼；成功時授予檢視詳情的權限，密碼錯誤回 PARTY_PASSWORD_INCORRECT。
func (m *Module) VerifyPassword(ctx context.Context, p principal.Principal, in VerifyPasswordInput) error {
	if !p.HasSession() {
		return apperr.ErrSessionRequired
	}
	spent, err := m.spendPasswordAttempt(ctx, p.AccountID, in)
	if err != nil {
		return err
	}
	var refund bool // 只有密碼正確、或根本不是密碼猜測（隊伍沒有密碼）時才退還額度
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		refund = false
		fresh, err := m.identity.LockSession(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		row, err := q.LockPartyPassword(ctx, in.PartyID)
		if db.IsNoRows(err) {
			return ErrNotFound
		}
		if err != nil {
			return fmt.Errorf("party.VerifyPassword: 鎖定隊伍失敗: %w", err)
		}
		// 不支援的隊伍範圍視為不存在；隱藏與已關閉的隊伍沒有「先驗證再檢視」的需要。
		status := domain.Status(row.Status)
		policy := domain.Policy{Kind: domain.Kind(row.Kind), Scope: domain.Scope(row.Scope), Timing: domain.Timing(row.Timing)}
		if !policy.Supported() || status == domain.StatusHidden || status == domain.StatusClosed {
			return ErrNotFound
		}
		if !row.RequiresPassword {
			refund = true
			return ErrPasswordNotRequired
		}
		want, err := m.passwordKeys.Decrypt(row.PasswordCiphertext, row.ID[:])
		if err != nil {
			return fmt.Errorf("party.VerifyPassword: 解密隊伍密碼失敗: %w", err)
		}
		if subtle.ConstantTimeCompare(want, []byte(in.Password)) != 1 {
			return ErrPasswordIncorrect
		}
		now := m.clock.Now()
		if err := q.UpsertPasswordGrant(ctx, sqlcgen.UpsertPasswordGrantParams{
			PartyID: in.PartyID, AccountID: fresh.AccountID, GrantedAt: now, ExpiresAt: now.Add(domain.GrantTTL),
		}); err != nil {
			return fmt.Errorf("party.VerifyPassword: 寫入授權失敗: %w", err)
		}
		refund = true
		return nil
	})
	// 交易回滾也要看 refund：隊伍沒有密碼時回傳錯誤，但這不是密碼猜測。
	if refund {
		m.refundPasswordAttempt(ctx, spent)
	}
	return err
}

// checkAdmissionPassword 使用隊伍鎖內的帳號資格。只有快速隊伍能沿用同帳號的進房驗證。
// 回傳值表示已通過本次密碼驗證，隊長單純免驗不會產生驗證紀錄。
func (m *Module) checkAdmissionPassword(party lockedParty, access sqlcgen.GetPartyAccessRow, password string, charged bool) (bool, error) {
	switch {
	case !party.RequiresPassword || party.Policy.PasswordExempt(access.IsLeader):
		return false, nil
	case party.Policy.VisitorsAllowed() && access.QuickVerified && password == "":
		return true, nil
	case password == "":
		return false, ErrPasswordRequired
	case !charged:
		// 交易外預判沒有密碼或本人是隊長，鎖定後資格改變就必須重送。
		return false, ErrConcurrentChange
	}
	want, err := m.passwordKeys.Decrypt(party.PasswordCiphertext, party.ID[:])
	if err != nil {
		return false, fmt.Errorf("party: 解密隊伍密碼失敗: %w", err)
	}
	if subtle.ConstantTimeCompare(want, []byte(password)) != 1 {
		return false, ErrPasswordIncorrect
	}
	return true, nil
}

// passwordSpend 記錄這次扣掉了哪些額度，退還時一一還回去。
type passwordSpend struct {
	subjects map[ratelimit.Class]string
}

// spendPasswordAttempt 先扣「同帳號對同一隊」與「同 IP」兩層額度；任一層超過就整次拒絕並退還已扣的那層。
func (m *Module) spendPasswordAttempt(ctx context.Context, accountID uuid.UUID, in VerifyPasswordInput) (passwordSpend, error) {
	acct := accountID.String() + ":" + in.PartyID.String()
	d, err := m.limiter.Allow(ctx, ratelimit.PartyPassword, acct)
	if err != nil {
		return passwordSpend{}, fmt.Errorf("party.VerifyPassword: 限流判斷失敗: %w", err)
	}
	if !d.Allowed {
		return passwordSpend{}, apperr.ErrRateLimited.WithRetryAfter(d.RetryAfter)
	}
	d, err = m.limiter.Allow(ctx, ratelimit.PartyPasswordIP, in.ClientIP)
	if err != nil {
		m.refundPasswordAttempt(ctx, passwordSpend{subjects: map[ratelimit.Class]string{ratelimit.PartyPassword: acct}})
		return passwordSpend{}, fmt.Errorf("party.VerifyPassword: 限流判斷失敗: %w", err)
	}
	if !d.Allowed {
		m.refundPasswordAttempt(ctx, passwordSpend{subjects: map[ratelimit.Class]string{ratelimit.PartyPassword: acct}})
		return passwordSpend{}, apperr.ErrRateLimited.WithRetryAfter(d.RetryAfter)
	}
	return passwordSpend{subjects: map[ratelimit.Class]string{ratelimit.PartyPassword: acct, ratelimit.PartyPasswordIP: in.ClientIP}}, nil
}

// refundPasswordAttempt 退還額度；失敗只記 log，不影響已經完成的驗證結果。
func (m *Module) refundPasswordAttempt(ctx context.Context, s passwordSpend) {
	for class, subject := range s.subjects {
		if err := m.limiter.Refund(ctx, class, subject); err != nil {
			m.logger.WarnContext(ctx, "退還隊伍密碼限流額度失敗", "class", string(class), "error", err)
		}
	}
}

// PurgeExpiredPasswordGrants 分批刪除已過期的密碼檢視授權，回傳刪除的總筆數。
func (m *Module) PurgeExpiredPasswordGrants(ctx context.Context, now time.Time) (int64, error) {
	var total int64
	q := sqlcgen.New(m.pool)
	for {
		n, err := q.DeleteExpiredPasswordGrants(ctx, sqlcgen.DeleteExpiredPasswordGrantsParams{Now: now, BatchSize: grantPurgeBatch})
		if err != nil {
			return total, fmt.Errorf("party.PurgeExpiredPasswordGrants: %w", err)
		}
		total += n
		if n < grantPurgeBatch {
			return total, nil
		}
	}
}
