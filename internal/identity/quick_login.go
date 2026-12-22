// 用途：快速登入寫入用例 QuickLogin（POST /auth/quick-login）。註冊只建立會員或原地升級訪客，
// 登入只切換到既有會員，兩者依請求用途分流，不會互相轉換。各自在單一交易內完成，
// PIN 驗證與三層錯誤節流（出錯時退回單機記憶體）在交易外執行，封禁檢查在交易內。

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
	IsAdmin   bool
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
	if in.Intent == QuickLoginIntentRegister {
		return m.registerWithPIN(ctx, p, accountName, in)
	}
	return m.loginWithPIN(ctx, p, accountName, in)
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
	ids, err := newIDs(2)
	if err != nil {
		return QuickLoginResult{}, err
	}
	newAccountID, newSessionID := ids[0], ids[1]

	var (
		out             QuickLoginResult
		revokedSessions []uuid.UUID
		staleSession    uuid.UUID
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = QuickLoginResult{}
		revokedSessions = nil
		staleSession = uuid.Nil

		q := sqlcgen.New(tx)
		var caller sqlcgen.LockAccountsForUpdateRow
		if p.HasSession() {
			caller, _, staleSession, err = m.lockAccountAndVerifySession(ctx, q, p)
			if staleSession != uuid.Nil {
				return registrationConflict(ctx, q, accountName, err)
			}
			if err != nil {
				return err
			}
			// 等鎖期間失去訪客資格時不能改建新會員，否則送出的角色資料會被丟棄。
			if upgrading && !canUpgradeGuestAccount(principal.Kind(caller.Kind), caller.GuestExpiredAt != nil) {
				return in.rejectUpgradeFields()
			}
		}
		if err := claimAccountName(ctx, q, accountName); err != nil {
			return err
		}

		now := m.clock.Now()
		session := newMemberSession(newSessionID, tokenHash, in.UserAgent, in.IP, now)
		out = QuickLoginResult{
			AccountID: newAccountID, Kind: principal.KindMember,
			Token: token, CookieMaxAge: memberSessionAbsoluteMax,
			ExpiresAt: session.expiresAt, AbsoluteExpiresAt: session.absoluteExpiresAt,
		}
		if upgrading {
			guestChar, err := q.GetPrimaryCharacterForUpdate(ctx, caller.ID)
			if err != nil {
				return fmt.Errorf("identity.QuickLogin: 鎖定訪客角色失敗: %w", err)
			}
			n, err := q.UpgradeGuestAccount(ctx, sqlcgen.UpgradeGuestAccountParams{
				ID: caller.ID, AccountName: &accountName, PinHash: &pinHash, UpgradedAt: &now,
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
			revokedSessions, err = session.finishGuestUpgrade(ctx, q, p.SessionID, sqlcgen.UpgradeGuestCharacterParams{
				ID: guestChar.ID, AccountID: caller.ID, PlayerCode: &playerCode, Name: prof.name,
				JobClassID: prof.jobClassID, Level: prof.level, UpdatedAt: now,
			})
			if err != nil {
				return err
			}
			out.AccountID = caller.ID
			out.Character = &LoginCharacter{
				ID: guestChar.ID, PlayerCode: &playerCode, Name: prof.name, JobClassID: prof.jobClassID, Level: prof.level,
			}
			return nil
		}

		if p.HasSession() {
			revoked, err := q.RevokeSession(ctx, sqlcgen.RevokeSessionParams{
				ID: p.SessionID, AccountID: caller.ID, RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.QuickLogin: 撤銷呼叫端 session 失敗: %w", err)
			}
			if revoked > 0 {
				revokedSessions = append(revokedSessions, p.SessionID)
			}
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
		if err := session.insert(ctx, q, newAccountID, nil); err != nil {
			return fmt.Errorf("identity.QuickLogin: 建立 session 失敗: %w", err)
		}
		return nil
	})
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		return QuickLoginResult{}, err
	}
	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	return out, nil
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
	ids, err := newIDs(1)
	if err != nil {
		return QuickLoginResult{}, err
	}

	var (
		out              QuickLoginResult
		revokedSessions  []uuid.UUID
		staleSession     uuid.UUID
		bizErr           error
		recheckPINFailed bool
	)
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = QuickLoginResult{}
		revokedSessions = nil
		staleSession = uuid.Nil
		bizErr = nil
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
		if *targetAcc.PinHash != target.PinHash {
			matched, err := crypto.VerifyPIN(in.PIN, m.pinPepper, *targetAcc.PinHash)
			if err != nil {
				return err
			}
			if !matched {
				recheckPINFailed = true
				return ErrInvalidCredentials
			}
		}

		var caller sqlcgen.LockAccountsForUpdateRow
		if p.HasSession() {
			caller, _, staleSession, err = m.verifyLockedCaller(ctx, q, p, accounts)
			if err != nil {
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
		if banErr := canUseAccountForLogin(banned); banErr != nil {
			revokedSessions, err = q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
				AccountID: targetAcc.ID, RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.QuickLogin: 撤銷遭封禁帳號的 session 失敗: %w", err)
			}
			bizErr = banErr
			return nil
		}

		var ended *GuestEndResult
		if p.HasSession() {
			ended, revokedSessions, err = m.endCaller(ctx, tx, p.SessionID, caller.ID, principal.Kind(caller.Kind), now)
			if err != nil {
				return err
			}
		}

		character := pickLoginCharacter(chars, targetAcc.ID)
		session := newMemberSession(ids[0], tokenHash, in.UserAgent, in.IP, now)
		if err := session.insert(ctx, q, targetAcc.ID, character.id()); err != nil {
			return fmt.Errorf("identity.QuickLogin: 建立 session 失敗: %w", err)
		}
		out = QuickLoginResult{
			AccountID: targetAcc.ID, Kind: principal.Kind(targetAcc.Kind), IsAdmin: targetAcc.IsAdmin,
			Character:  character,
			GuestEnded: ended,
			Token:      token, CookieMaxAge: memberSessionAbsoluteMax,
			ExpiresAt: session.expiresAt, AbsoluteExpiresAt: session.absoluteExpiresAt,
		}
		return nil
	})
	keepAttempt = recheckPINFailed
	if err != nil {
		if staleSession != uuid.Nil {
			m.ForgetSession(staleSession)
		}
		if recheckPINFailed {
			return QuickLoginResult{}, m.recordFailedPINAttempt(ctx, attempt, ipKey, target.AccountID)
		}
		return QuickLoginResult{}, err
	}

	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if bizErr != nil {
		if errors.Is(bizErr, ErrAccountBanned) {
			m.logger.WarnContext(ctx, "快速登入因帳號封禁被拒絕",
				slog.String("account_id", target.AccountID.String()),
				slog.String("ip", ipKey),
			)
		}
		return QuickLoginResult{}, bizErr
	}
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

// registrationConflict 處理等鎖期間原 session 失效的註冊。同一訪客的另一筆註冊可能已成功，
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
