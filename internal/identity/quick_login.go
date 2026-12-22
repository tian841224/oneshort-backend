// 用途：快速登入寫入用例 QuickLogin（POST /auth/quick-login）：
// 依請求用途、角色代碼是否存在與呼叫者身分，在單一交易內處理註冊、訪客原地升級、登入／切換帳號或結束訪客身分，
// 於交易外執行 PIN 驗證與三層錯誤節流（出錯時退回單機記憶體），封禁檢查在交易內。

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
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// QuickLoginInput 是快速登入的輸入。註冊時必填 PlayerCode、Name、JobClassID、Level。
type QuickLoginInput struct {
	Intent     opt.Optional[QuickLoginIntent]
	Code       string
	PIN        string
	PlayerCode string
	Name       *string
	JobClassID *int16
	Level      *int
	UserAgent  string
	IP         netip.Addr
}

// QuickLoginCharacter 是快速登入成功後使用的角色摘要。
type QuickLoginCharacter struct {
	ID         uuid.UUID
	Code       string
	Name       string
	JobClassID int16
	Level      int16
}

// QuickLoginResult 是快速登入的結果。Token 只能放進 cookie，不能寫進 log 或回應 body。
type QuickLoginResult struct {
	AccountID uuid.UUID
	Kind      principal.Kind
	IsAdmin   bool
	// Character 是新 session 的目前角色；以已停用角色的代碼登入時為 nil。
	Character         *QuickLoginCharacter
	GuestEnded        *GuestEndResult
	Token             string
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// QuickLogin 以角色代碼與 PIN 登入或註冊；呼叫者為訪客時原地升級或結束訪客身分，為會員時切換帳號並撤銷舊 session。
func (m *Module) QuickLogin(ctx context.Context, p principal.Principal, in QuickLoginInput) (QuickLoginResult, error) {
	intent, err := in.resolvedIntent()
	if err != nil {
		return QuickLoginResult{}, err
	}
	code, err := NormalizeCode(in.Code)
	if err != nil {
		return QuickLoginResult{}, err
	}
	if err := validatePIN(in.PIN); err != nil {
		return QuickLoginResult{}, err
	}

	ipKey := httpx.ClientKey(in.IP)
	// 登入與註冊分別記住驗證過的雜湊和新雜湊，進入交易後不可切換流程。
	var (
		attempt         pinAttempt
		keepAttempt     bool // 預扣的嘗試要保留（PIN 錯誤或無法完成驗證）
		verifiedPINHash string
		newProf         profile
		newPlayerCode   string
		newPINHash      string
	)

	// PIN 節流、PIN 驗證與雜湊都在交易外完成，不佔用資料庫寫入交易與連線。
	preTarget, err := sqlcgen.New(m.pool).FindQuickLoginTarget(ctx, &code)
	switch {
	case db.IsNoRows(err):
		if intent == QuickLoginIntentLogin {
			return QuickLoginResult{}, ErrInvalidCredentials
		}
		newProf, err = validateRequiredProfile(in.Name, in.JobClassID, in.Level)
		if err != nil {
			return QuickLoginResult{}, err
		}
		newPlayerCode, err = normalizePlayerCode(in.PlayerCode)
		if err != nil {
			return QuickLoginResult{}, err
		}
		newPINHash, err = crypto.HashPIN(in.PIN, m.pinPepper)
		if err != nil {
			return QuickLoginResult{}, err
		}
	case err != nil:
		return QuickLoginResult{}, fmt.Errorf("identity.QuickLogin: 預先查詢角色代碼失敗: %w", err)
	default:
		// 狀態查詢不保留代碼。若已被占用，註冊不能驗證原會員的 PIN 或消耗嘗試次數。
		if intent == QuickLoginIntentRegister {
			return QuickLoginResult{}, ErrCodeTaken
		}
		if err := canLoginWithPIN(preTarget.PinHash != nil); err != nil {
			return QuickLoginResult{}, err
		}
		att, wait, layer, allowed := m.pinThrottle.reserve(ctx, ipKey, preTarget.AccountID)
		if !allowed {
			m.observePINThrottled(layer)
			m.logger.WarnContext(ctx, "快速登入因 PIN 錯誤節流被拒絕",
				slog.String("account_id", preTarget.AccountID.String()),
				slog.String("ip", ipKey),
				slog.String("throttled_layer", layer),
			)
			return QuickLoginResult{}, ErrTooManyAttempts.WithRetryAfter(wait)
		}
		attempt = att
		// PIN 驗證通過後，任何結束方式（含錯誤與 panic）都退回預扣
		keepAttempt = true
		defer func() {
			if !keepAttempt {
				m.pinThrottle.release(ctx, attempt)
			}
		}()
		matched, err := crypto.VerifyPIN(in.PIN, m.pinPepper, *preTarget.PinHash)
		if err != nil {
			return QuickLoginResult{}, err
		}
		if !matched {
			return QuickLoginResult{}, m.recordFailedPINAttempt(ctx, attempt, ipKey, preTarget.AccountID)
		}
		verifiedPINHash = *preTarget.PinHash
		keepAttempt = false
	}

	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return QuickLoginResult{}, err
	}
	ids, err := newIDs(3)
	if err != nil {
		return QuickLoginResult{}, err
	}
	newAccountID, newCharID, newSessionID := ids[0], ids[1], ids[2]

	var (
		out                     QuickLoginResult
		revokedSessions         []uuid.UUID
		staleCallerSession      uuid.UUID
		bizErr                  error
		recheckPINFailed        bool
		targetAccountLogID      uuid.UUID
		loggedInExistingAccount uuid.UUID
	)

	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = QuickLoginResult{}
		revokedSessions = nil
		staleCallerSession = uuid.Nil
		bizErr = nil
		recheckPINFailed = false
		targetAccountLogID = uuid.Nil
		loggedInExistingAccount = uuid.Nil

		q := sqlcgen.New(tx)

		existing, err := q.FindQuickLoginTarget(ctx, &code)
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("identity.QuickLogin: 查詢角色代碼失敗: %w", err)
		}
		codeExists := err == nil

		// 交易外與交易內看到的代碼狀態不同：註冊途中被別人搶先時回撞號，不改走登入。
		if codeExists && verifiedPINHash == "" {
			return ErrCodeTaken
		}
		if !codeExists && verifiedPINHash != "" {
			return ErrInvalidCredentials
		}

		if !codeExists {
			var callerAcc sqlcgen.LockAccountsForUpdateRow
			if p.HasSession() {
				callerAcc, _, staleCallerSession, err = m.lockAccountAndVerifySession(ctx, q, p)
				if err != nil {
					if staleCallerSession != uuid.Nil && intent == QuickLoginIntentRegister {
						return registrationConflict(ctx, q, &code, err)
					}
					return err
				}
			}

			now := m.clock.Now()
			newSession := newMemberSession(newSessionID, tokenHash, in.UserAgent, in.IP, now)
			expiresAt := newSession.expiresAt
			absExpiresAt := newSession.absoluteExpiresAt
			if p.HasSession() {
				if canUpgradeGuestAccount(principal.Kind(callerAcc.Kind), callerAcc.GuestExpiredAt != nil) {
					guestChar, err := q.GetPrimaryCharacterForUpdate(ctx, callerAcc.ID)
					if err != nil {
						return fmt.Errorf("identity.QuickLogin: 鎖定訪客角色失敗: %w", err)
					}
					n, err := q.UpgradeGuestAccount(ctx, sqlcgen.UpgradeGuestAccountParams{
						ID: callerAcc.ID, PinHash: &newPINHash, UpgradedAt: &now,
					})
					if err != nil {
						return fmt.Errorf("identity.QuickLogin: 升級訪客帳號失敗: %w", err)
					}
					if n != 1 {
						return fmt.Errorf("identity.QuickLogin: 升級訪客帳號預期影響 1 筆，實際為 %d 筆", n)
					}
					revokedSessions, err = newSession.finishGuestUpgrade(ctx, q, p.SessionID, sqlcgen.UpgradeGuestCharacterParams{
						ID: guestChar.ID, AccountID: callerAcc.ID, Code: &code, PlayerCode: &newPlayerCode, Name: newProf.name,
						JobClassID: newProf.jobClassID, Level: newProf.level, UpdatedAt: now,
					})
					if err != nil {
						return err
					}
					out = QuickLoginResult{
						AccountID: callerAcc.ID, Kind: principal.KindMember, IsAdmin: false,
						Character: &QuickLoginCharacter{
							ID: guestChar.ID, Code: code, Name: newProf.name,
							JobClassID: newProf.jobClassID, Level: newProf.level,
						},
						Token: token, CookieMaxAge: memberSessionAbsoluteMax,
						ExpiresAt: expiresAt, AbsoluteExpiresAt: absExpiresAt,
					}
					return nil
				}

				// 呼叫者是已登入會員（切換帳號）或已過期訪客：撤銷目前 session 後建立新帳號。
				revoked, err := q.RevokeSession(ctx, sqlcgen.RevokeSessionParams{
					ID: p.SessionID, AccountID: callerAcc.ID, RevokedAt: &now,
				})
				if err != nil {
					return fmt.Errorf("identity.QuickLogin: 撤銷呼叫端 session 失敗: %w", err)
				}
				if revoked > 0 {
					revokedSessions = append(revokedSessions, p.SessionID)
				}
			}

			if err := q.CreateMemberAccount(ctx, sqlcgen.CreateMemberAccountParams{
				ID: newAccountID, PinHash: &newPINHash, CreatedAt: now,
			}); err != nil {
				return fmt.Errorf("identity.QuickLogin: 建立帳號失敗: %w", err)
			}
			if err := checkRegistrationCodes(ctx, q, &code, &newPlayerCode); err != nil {
				return err
			}
			err = q.CreateMemberPrimaryCharacter(ctx, sqlcgen.CreateMemberPrimaryCharacterParams{
				ID: newCharID, AccountID: newAccountID, Code: &code, PlayerCode: &newPlayerCode, Name: newProf.name,
				JobClassID: newProf.jobClassID, Level: newProf.level, CreatedAt: now,
			})
			if mapped := mapCharacterConstraintErr(err); mapped != nil {
				return mapped
			}
			if err != nil {
				return fmt.Errorf("identity.QuickLogin: 建立角色失敗: %w", err)
			}
			if err := newSession.insert(ctx, q, newAccountID, &newCharID); err != nil {
				return fmt.Errorf("identity.QuickLogin: 建立 session 失敗: %w", err)
			}
			out = QuickLoginResult{
				AccountID: newAccountID, Kind: principal.KindMember, IsAdmin: false,
				Character: &QuickLoginCharacter{
					ID: newCharID, Code: code, Name: newProf.name,
					JobClassID: newProf.jobClassID, Level: newProf.level,
				},
				Token: token, CookieMaxAge: memberSessionAbsoluteMax,
				ExpiresAt: expiresAt, AbsoluteExpiresAt: absExpiresAt,
			}
			return nil
		}

		// 代碼已存在：依鎖順序鎖定目標帳號（與呼叫者帳號），重讀角色、PIN 雜湊與資格。
		lockIDs := []uuid.UUID{existing.AccountID}
		if p.HasSession() && p.AccountID != existing.AccountID {
			lockIDs = append(lockIDs, p.AccountID)
		}
		accounts, err := lockLoginAccounts(ctx, q, lockIDs)
		if err != nil {
			return err
		}
		targetAcc, ok := accounts[existing.AccountID]
		if !ok {
			return ErrInvalidCredentials
		}
		targetAccountLogID = targetAcc.ID

		targetChar, err := q.GetCharacterByCodeForLogin(ctx, &code)
		if db.IsNoRows(err) || (err == nil && targetChar.AccountID != targetAcc.ID) {
			return ErrInvalidCredentials
		}
		if err != nil {
			return fmt.Errorf("identity.QuickLogin: 鎖定角色失敗: %w", err)
		}

		if err := canLoginWithPIN(targetAcc.PinHash != nil); err != nil {
			return err
		}

		// 並發期間帳號 PIN 已被變更時，以最新雜湊重驗（節流在交易外更新）。
		if *targetAcc.PinHash != verifiedPINHash {
			matched, err := crypto.VerifyPIN(in.PIN, m.pinPepper, *targetAcc.PinHash)
			if err != nil {
				return err
			}
			if !matched {
				recheckPINFailed = true
				return ErrInvalidCredentials
			}
		}

		var callerAcc sqlcgen.LockAccountsForUpdateRow
		if p.HasSession() {
			callerAcc, _, staleCallerSession, err = m.verifyLockedCaller(ctx, q, p, accounts)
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
			ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
				AccountID: targetAcc.ID, RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.QuickLogin: 撤銷遭封禁帳號的 session 失敗: %w", err)
			}
			revokedSessions = append(revokedSessions, ids...)
			bizErr = banErr
			return nil
		}

		var ended *GuestEndResult
		if p.HasSession() {
			ended, revokedSessions, err = m.endCaller(ctx, tx, p.SessionID, callerAcc.ID, principal.Kind(callerAcc.Kind), now)
			if err != nil {
				return err
			}
		}

		// 登入以帳號為準：代碼對應的角色已停用時照樣登入，但不選目前角色，讓使用者登入後重新啟用。
		var currentChar *QuickLoginCharacter
		var currentCharID *uuid.UUID
		if targetChar.DeletedAt == nil {
			currentChar = &QuickLoginCharacter{
				ID: targetChar.ID, Code: code, Name: targetChar.Name,
				JobClassID: targetChar.JobClassID, Level: targetChar.Level,
			}
			currentCharID = &targetChar.ID
		}
		newSession := newMemberSession(newSessionID, tokenHash, in.UserAgent, in.IP, now)
		if err := newSession.insert(ctx, q, targetAcc.ID, currentCharID); err != nil {
			return fmt.Errorf("identity.QuickLogin: 建立 session 失敗: %w", err)
		}

		loggedInExistingAccount = targetAcc.ID
		out = QuickLoginResult{
			AccountID: targetAcc.ID, Kind: principal.Kind(targetAcc.Kind), IsAdmin: targetAcc.IsAdmin,
			Character:  currentChar,
			GuestEnded: ended,
			Token:      token, CookieMaxAge: memberSessionAbsoluteMax,
			ExpiresAt: newSession.expiresAt, AbsoluteExpiresAt: newSession.absoluteExpiresAt,
		}
		return nil
	})
	keepAttempt = recheckPINFailed
	if err != nil {
		if staleCallerSession != uuid.Nil {
			m.ForgetSession(staleCallerSession)
		}
		if recheckPINFailed {
			return QuickLoginResult{}, m.recordFailedPINAttempt(ctx, attempt, ipKey, targetAccountLogID)
		}
		return QuickLoginResult{}, err
	}

	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if bizErr != nil {
		if errors.Is(bizErr, ErrAccountBanned) {
			m.logger.WarnContext(ctx, "快速登入因帳號封禁被拒絕",
				slog.String("account_id", targetAccountLogID.String()),
				slog.String("ip", ipKey),
			)
		}
		return QuickLoginResult{}, bizErr
	}
	if loggedInExistingAccount != uuid.Nil {
		m.pinThrottle.resetSourceAccount(ctx, ipKey, loggedInExistingAccount)
	}
	return out, nil
}

// checkRegistrationCodes 在等候玩家代碼鎖後判斷衝突。若快速註冊的角色代碼也已被搶先註冊，
// 優先告知角色撞號，避免使用者只改玩家代碼就重送相同角色代碼與 PIN。
func checkRegistrationCodes(ctx context.Context, q *sqlcgen.Queries, loginCode, playerCode *string) error {
	err := checkPlayerCodeAvailable(ctx, q, playerCode)
	if loginCode == nil || !errors.Is(err, ErrPlayerCodeTaken) {
		return err
	}
	return registrationConflict(ctx, q, loginCode, err)
}

// 等待帳號或玩家代碼鎖時，另一筆同碼註冊可能已成功並撤銷原訪客 session。
// 有撞號就優先回報角色代碼衝突，仍可用時保留原錯誤。兩者都不能轉成登入。
func registrationConflict(ctx context.Context, q *sqlcgen.Queries, loginCode *string, fallback error) error {
	_, lookupErr := q.FindQuickLoginStatus(ctx, loginCode)
	if db.IsNoRows(lookupErr) {
		return fallback
	}
	if lookupErr != nil {
		return fmt.Errorf("identity: 重查註冊角色代碼失敗: %w", lookupErr)
	}
	return ErrCodeTaken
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
