// 用途：快速登入寫入用例 QuickLogin（POST /auth/quick-login）。註冊只建立會員或原地升級訪客，
// 登入只切換到既有會員，兩者依請求用途分流，不會互相轉換。帳號各自在單一交易內寫入，
// 提交後才在 Redis 換發 session。PIN 驗證與三層錯誤節流（出錯時退回單機記憶體）在交易外執行，封禁檢查在交易內。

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
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// QuickLoginInput 是快速登入的輸入。PlayerCode、Name、JobClassID、Level 只供訪客原地升級，登入時忽略。
type QuickLoginInput struct {
	Intent      QuickLoginIntent
	AccountName string
	PIN         string
	PlayerCode  *string
	Name        *string
	JobClassID  *int16
	Level       *int
	UserAgent   string
	IP          netip.Addr
}

// QuickLoginResult 是快速登入的結果。Token 只能放進 cookie，不能寫進 log 或回應 body。
type QuickLoginResult struct {
	AccountID uuid.UUID
	Kind      principal.Kind
	// Character 是新 session 的目前角色；帳號沒有可用角色時為 nil。
	Character         *LoginCharacter
	GuestEnded        *GuestEndResult
	Token             string
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// QuickLogin 以註冊帳號與 PIN 註冊或登入。
func (m *Module) QuickLogin(ctx context.Context, p principal.Principal, in QuickLoginInput) (QuickLoginResult, error) {
	if !in.Intent.Valid() {
		return QuickLoginResult{}, invalidQuickLoginIntent()
	}
	accountName, err := NormalizeAccountName(in.AccountName)
	if err != nil {
		return QuickLoginResult{}, err
	}
	if err := validatePIN(in.PIN); err != nil {
		return QuickLoginResult{}, err
	}
	if err := m.sessions.ready(ctx); err != nil {
		return QuickLoginResult{}, err
	}
	var out QuickLoginResult
	if in.Intent == QuickLoginIntentRegister {
		out, err = m.registerWithPIN(ctx, p, accountName, in)
	} else {
		out, err = m.loginWithPIN(ctx, p, accountName, in)
	}
	m.dropStaleSession(ctx, p, err)
	return out, err
}

// registerWithPIN 為訪客原地升級，其餘呼叫者建立沒有角色的新會員；已登入會員改用新帳號，原帳號資料不變。
func (m *Module) registerWithPIN(ctx context.Context, p principal.Principal, accountName string, in QuickLoginInput) (QuickLoginResult, error) {
	upgrading := p.IsGuest()
	if !upgrading {
		if err := in.rejectUpgradeFields(); err != nil {
			return QuickLoginResult{}, err
		}
	}
	// 狀態查詢不保留帳號。若已被占用，註冊不能驗證原會員的 PIN 或消耗嘗試次數。
	if err := checkAccountNameAvailable(ctx, sqlcgen.New(m.pool), accountName); err != nil {
		return QuickLoginResult{}, err
	}
	var (
		prof       profile
		playerCode string
	)
	if upgrading {
		var err error
		if prof, err = validateRequiredProfile(in.Name, in.JobClassID, in.Level); err != nil {
			return QuickLoginResult{}, err
		}
		if in.PlayerCode == nil {
			return QuickLoginResult{}, missingPlayerCode()
		}
		if playerCode, err = normalizePlayerCode(*in.PlayerCode); err != nil {
			return QuickLoginResult{}, err
		}
	}
	// PIN 雜湊在交易外完成，不佔用資料庫連線。
	pinHash, err := crypto.HashPIN(in.PIN, m.pinPepper)
	if err != nil {
		return QuickLoginResult{}, err
	}
	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return QuickLoginResult{}, err
	}
	ids, err := newIDs(1)
	if err != nil {
		return QuickLoginResult{}, err
	}
	newAccountID := ids[0]

	var (
		out     QuickLoginResult
		session newSession
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = QuickLoginResult{}

		q := sqlcgen.New(tx)
		if p.HasSession() {
			_, err := lockCaller(ctx, q, p)
			if errors.Is(err, apperr.ErrSessionRequired) {
				return registrationConflict(ctx, q, accountName, err)
			}
			if err != nil {
				return err
			}
		}
		if err := claimAccountName(ctx, q, accountName); err != nil {
			return err
		}

		now := m.clock.Now()
		out = QuickLoginResult{AccountID: newAccountID, Kind: principal.KindMember}
		if upgrading {
			guestChar, err := q.GetPrimaryCharacterForUpdate(ctx, p.AccountID)
			if err != nil {
				return fmt.Errorf("identity.QuickLogin: 鎖定訪客角色失敗: %w", err)
			}
			n, err := q.UpgradeGuestAccount(ctx, sqlcgen.UpgradeGuestAccountParams{
				ID: p.AccountID, AccountName: &accountName, PinHash: &pinHash, UpgradedAt: &now,
			})
			if mapped := mapAccountNameConstraintErr(err); mapped != nil {
				return mapped
			}
			if err != nil {
				return fmt.Errorf("identity.QuickLogin: 升級訪客帳號失敗: %w", err)
			}
			if n != 1 {
				return fmt.Errorf("identity.QuickLogin: 升級訪客帳號預期影響 1 筆，實際為 %d 筆", n)
			}
			if err := upgradeGuestCharacter(ctx, q, sqlcgen.UpgradeGuestCharacterParams{
				ID: guestChar.ID, AccountID: p.AccountID, PlayerCode: &playerCode, Name: prof.name,
				JobClassID: prof.jobClassID, Level: prof.level, UpdatedAt: now,
			}); err != nil {
				return err
			}
			out.AccountID = p.AccountID
			out.Character = &LoginCharacter{
				ID: guestChar.ID, PlayerCode: &playerCode, Name: prof.name, JobClassID: prof.jobClassID, Level: prof.level,
			}
			session = newMemberSession(out.AccountID, out.Character, tokenHash, in.UserAgent, in.IP, now)
			return nil
		}

		err := q.CreateMemberAccount(ctx, sqlcgen.CreateMemberAccountParams{
			ID: newAccountID, AccountName: &accountName, PinHash: &pinHash, CreatedAt: now,
		})
		if mapped := mapAccountNameConstraintErr(err); mapped != nil {
			return mapped
		}
		if err != nil {
			return fmt.Errorf("identity.QuickLogin: 建立帳號失敗: %w", err)
		}
		session = newMemberSession(newAccountID, nil, tokenHash, in.UserAgent, in.IP, now)
		return nil
	})
	if err != nil {
		return QuickLoginResult{}, err
	}
	if err := m.startSession(ctx, p, session, &pinHash); err != nil {
		return QuickLoginResult{}, err
	}
	out.setSession(token, session)
	return out, nil
}

func (r *QuickLoginResult) setSession(token string, s newSession) {
	r.Token, r.CookieMaxAge = token, memberSessionAbsoluteMax
	r.ExpiresAt, r.AbsoluteExpiresAt = s.expiresAt, *s.absoluteExpiresAt
}

// loginWithPIN 登入既有會員並選用主角色。呼叫者為訪客時結束訪客身分，為會員時撤銷舊 session。
func (m *Module) loginWithPIN(ctx context.Context, p principal.Principal, accountName string, in QuickLoginInput) (QuickLoginResult, error) {
	// PIN 節流與驗證都在交易外完成，不佔用資料庫寫入交易與連線。
	target, err := sqlcgen.New(m.pool).FindQuickLoginTarget(ctx, accountName)
	if db.IsNoRows(err) {
		return QuickLoginResult{}, ErrInvalidCredentials
	}
	if err != nil {
		return QuickLoginResult{}, fmt.Errorf("identity.QuickLogin: 預先查詢註冊帳號失敗: %w", err)
	}
	ipKey := httpx.ClientKey(in.IP)
	attempt, wait, layer, allowed := m.pinThrottle.reserve(ctx, ipKey, target.AccountID)
	if !allowed {
		m.observePINThrottled(layer)
		m.logger.WarnContext(ctx, "快速登入因 PIN 錯誤節流被拒絕",
			slog.String("account_id", target.AccountID.String()),
			slog.String("ip", ipKey),
			slog.String("throttled_layer", layer),
		)
		return QuickLoginResult{}, ErrTooManyAttempts.WithRetryAfter(wait)
	}
	// PIN 錯誤或無法完成驗證時保留預扣；驗證通過後，任何結束方式（含錯誤與 panic）都退回。
	keepAttempt := true
	defer func() {
		if !keepAttempt {
			m.pinThrottle.release(ctx, attempt)
		}
	}()
	matched, err := crypto.VerifyPIN(in.PIN, m.pinPepper, target.PinHash)
	if err != nil {
		return QuickLoginResult{}, err
	}
	if !matched {
		return QuickLoginResult{}, m.recordFailedPINAttempt(ctx, attempt, ipKey, target.AccountID)
	}
	keepAttempt = false

	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return QuickLoginResult{}, err
	}

	var (
		out              QuickLoginResult
		session          newSession
		pinHash          string
		recheckPINFailed bool
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = QuickLoginResult{}
		recheckPINFailed = false

		q := sqlcgen.New(tx)
		lockIDs := []uuid.UUID{target.AccountID}
		if p.HasSession() && p.AccountID != target.AccountID {
			lockIDs = append(lockIDs, p.AccountID)
		}
		accounts, err := lockLoginAccounts(ctx, q, lockIDs)
		if err != nil {
			return err
		}
		// 註冊帳號設定後不會變更，鎖定後只需確認帳號仍在。
		targetAcc, ok := accounts[target.AccountID]
		if !ok || targetAcc.PinHash == nil {
			return ErrInvalidCredentials
		}
		chars, err := q.ListLoginCharacters(ctx, targetAcc.ID)
		if err != nil {
			return fmt.Errorf("identity.QuickLogin: 鎖定角色失敗: %w", err)
		}

		// 並發期間帳號 PIN 已被變更時，以最新雜湊重驗（節流在交易外更新）。
		pinHash = *targetAcc.PinHash
		if pinHash != target.PinHash {
			matched, err := crypto.VerifyPIN(in.PIN, m.pinPepper, pinHash)
			if err != nil {
				return err
			}
			if !matched {
				recheckPINFailed = true
				return ErrInvalidCredentials
			}
		}

		if p.HasSession() {
			if _, err := verifyLockedCaller(p, accounts); err != nil {
				return err
			}
		}

		now := m.clock.Now()
		banned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
			AccountID: targetAcc.ID, Now: &now,
		})
		if err != nil {
			return fmt.Errorf("identity.QuickLogin: 檢查封禁狀態失敗: %w", err)
		}
		if err := canUseAccountForLogin(banned); err != nil {
			return err
		}

		ended, err := m.endCaller(ctx, tx, p, now)
		if err != nil {
			return err
		}

		character := pickLoginCharacter(chars, targetAcc.ID)
		session = newMemberSession(targetAcc.ID, character, tokenHash, in.UserAgent, in.IP, now)
		out = QuickLoginResult{
			AccountID: targetAcc.ID, Kind: principal.Kind(targetAcc.Kind),
			Character: character, GuestEnded: ended,
		}
		return nil
	})
	keepAttempt = recheckPINFailed
	if recheckPINFailed {
		return QuickLoginResult{}, m.recordFailedPINAttempt(ctx, attempt, ipKey, target.AccountID)
	}
	if errors.Is(err, ErrAccountBanned) {
		m.revokeBannedAccount(ctx, target.AccountID)
	}
	if err == nil {
		err = m.startSession(ctx, p, session, &pinHash)
	}
	if errors.Is(err, ErrAccountBanned) {
		m.logger.WarnContext(ctx, "快速登入因帳號封禁被拒絕",
			slog.String("account_id", target.AccountID.String()),
			slog.String("ip", ipKey),
		)
	}
	if err != nil {
		return QuickLoginResult{}, err
	}
	out.setSession(token, session)
	m.pinThrottle.resetSourceAccount(ctx, ipKey, target.AccountID)
	return out, nil
}

// claimAccountName 只在申領新帳號的交易內呼叫，須先鎖好呼叫者的帳號列。
// 直接等唯一索引拒絕會讓資料庫日誌記下帳號，等鎖和讀取也須分成兩個敘述，才能看見前一位申領者已提交的資料。
func claimAccountName(ctx context.Context, q *sqlcgen.Queries, accountName string) error {
	if err := q.LockAccountName(ctx, accountName); err != nil {
		return fmt.Errorf("identity: 鎖定註冊帳號失敗: %w", err)
	}
	return checkAccountNameAvailable(ctx, q, accountName)
}

func checkAccountNameAvailable(ctx context.Context, q *sqlcgen.Queries, accountName string) error {
	taken, err := q.IsAccountNameTaken(ctx, accountName)
	if err != nil {
		return fmt.Errorf("identity: 查詢註冊帳號占用狀態失敗: %w", err)
	}
	if taken {
		return ErrAccountNameTaken
	}
	return nil
}

// registrationConflict 處理等鎖期間原帳號狀態改變的註冊。同一訪客的另一筆註冊可能已成功，
// 帳號已被占用時優先回報撞號，仍可用時保留原錯誤。兩者都不能轉成登入。
func registrationConflict(ctx context.Context, q *sqlcgen.Queries, accountName string, fallback error) error {
	if err := checkAccountNameAvailable(ctx, q, accountName); err != nil {
		return err
	}
	return fallback
}

func mapAccountNameConstraintErr(err error) error {
	if db.IsUniqueViolation(err, "accounts_account_name_uq") {
		return ErrAccountNameTaken
	}
	return nil
}

// recordFailedPINAttempt 確認一次預扣的嘗試驗證失敗，回傳要給客戶端的錯誤。
func (m *Module) recordFailedPINAttempt(ctx context.Context, att pinAttempt, ipKey string, accountID uuid.UUID) error {
	enteredGlobalAlert := m.pinThrottle.recordFailure(ctx)
	m.observePINFailure()
	m.logger.WarnContext(ctx, "PIN 驗證失敗",
		slog.String("account_id", accountID.String()),
		slog.String("ip", ipKey),
		slog.String("throttled_layer", att.layer),
		slog.Bool("global_alert", enteredGlobalAlert),
	)
	if att.layer != "" {
		m.observePINThrottled(att.layer)
		return ErrTooManyAttempts.WithRetryAfter(att.retryAfter)
	}
	return ErrInvalidCredentials
}

// 跨帳號登入先按 ID 鎖住雙方，允許持有隊伍鎖的交易完成通知外鍵檢查。
func lockLoginAccounts(ctx context.Context, q *sqlcgen.Queries, ids []uuid.UUID) (map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow, error) {
	if len(ids) < 2 {
		return lockAccountsMap(ctx, q, ids...)
	}
	return lockAccountsNoKeyUpdate(ctx, q, ids)
}

func lockAccountsNoKeyUpdate(ctx context.Context, q *sqlcgen.Queries, ids []uuid.UUID) (map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow, error) {
	rows, err := q.LockAccountsNoKeyUpdate(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("identity: 鎖定帳號失敗: %w", err)
	}
	accounts := make(map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow, len(rows))
	for _, row := range rows {
		accounts[row.ID] = sqlcgen.LockAccountsForUpdateRow(row)
	}
	return accounts, nil
}

func lockAccountsMap(ctx context.Context, q *sqlcgen.Queries, ids ...uuid.UUID) (map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow, error) {
	rows, err := q.LockAccountsForUpdate(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("identity.lockAccountsMap: 鎖定帳號失敗: %w", err)
	}
	res := make(map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow, len(rows))
	for _, r := range rows {
		res[r.ID] = r
	}
	return res, nil
}

func (m *Module) observePINFailure() {
	if m.pinMetrics != nil {
		m.pinMetrics.ObservePINFailure()
	}
}

func (m *Module) observePINThrottled(layer string) {
	if m.pinMetrics != nil {
		m.pinMetrics.ObservePINThrottled(layer)
	}
}
