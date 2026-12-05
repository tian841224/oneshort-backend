// 用途：快速登入寫入用例 QuickLogin（POST /auth/quick-login）：
// 依角色代碼是否存在與呼叫者身分，在單一交易內處理註冊、訪客原地升級、登入／切換帳號或訪客合併，
// 並執行 PostgreSQL 三層 PIN 錯誤節流與封禁檢查。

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

// QuickLoginInput 是快速登入的輸入。Name、JobClassID、Level 只在代碼尚未註冊時必填。
type QuickLoginInput struct {
	Code       string
	PIN        string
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
	AccountID         uuid.UUID
	Kind              principal.Kind
	IsAdmin           bool
	Character         QuickLoginCharacter
	GuestMerge        *GuestMergeResult
	Token             string
	CookieMaxAge      time.Duration
	ExpiresAt         time.Time
	AbsoluteExpiresAt time.Time
}

// QuickLogin 以角色代碼與 PIN 登入或註冊；呼叫者為訪客時原地升級或合併，為會員時切換帳號並撤銷舊 session。
func (m *Module) QuickLogin(ctx context.Context, p principal.Principal, in QuickLoginInput) (QuickLoginResult, error) {
	code, err := NormalizeCode(in.Code)
	if err != nil {
		return QuickLoginResult{}, err
	}
	if err := validatePIN(in.PIN); err != nil {
		return QuickLoginResult{}, err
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

	ipKey := throttleIPKey(in.IP)
	srcKey := sourceThrottleKey(ipKey)
	var cachedPINHash string

	var (
		out                QuickLoginResult
		revokedSessions    []uuid.UUID
		staleCallerSession uuid.UUID
		bizErr             error
		pinFailed          bool
		throttledLayer     string
		enteredGlobalAlert bool
		targetAccountLogID uuid.UUID
		mergedGuestID      uuid.UUID
	)

	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		out = QuickLoginResult{}
		revokedSessions = nil
		staleCallerSession = uuid.Nil
		bizErr = nil
		pinFailed = false
		throttledLayer = ""
		enteredGlobalAlert = false
		targetAccountLogID = uuid.Nil
		mergedGuestID = uuid.Nil

		now := m.clock.Now()
		q := sqlcgen.New(tx)

		existing, err := q.FindCharacterByCode(ctx, &code)
		if err != nil && !db.IsNoRows(err) {
			return fmt.Errorf("identity.QuickLogin find code: %w", err)
		}
		codeExists := err == nil

		if !codeExists {
			prof, err := validateRequiredProfile(in.Name, in.JobClassID, in.Level)
			if err != nil {
				return err
			}
			if cachedPINHash == "" {
				cachedPINHash, err = crypto.HashPIN(in.PIN, m.pinPepper)
				if err != nil {
					return err
				}
			}

			expiresAt := now.Add(memberSessionWindow)
			absExpiresAt := now.Add(memberSessionAbsoluteMax)

			if p.HasSession() {
				accounts, err := lockAccountsMap(ctx, q, p.AccountID)
				if err != nil {
					return err
				}
				callerAcc, ok := accounts[p.AccountID]
				_, sessErr := q.FindActiveSessionByID(ctx, sqlcgen.FindActiveSessionByIDParams{
					ID: p.SessionID, AccountID: p.AccountID, Now: now,
				})
				if !ok || db.IsNoRows(sessErr) {
					staleCallerSession = p.SessionID
					return apperr.ErrSessionRequired
				}
				if sessErr != nil {
					return fmt.Errorf("identity.QuickLogin check caller session: %w", sessErr)
				}

				if canUpgradeGuestAccount(principal.Kind(callerAcc.Kind), callerAcc.GuestExpiredAt != nil) {
					guestChar, err := q.GetPrimaryCharacterForUpdate(ctx, callerAcc.ID)
					if err != nil {
						return fmt.Errorf("identity.QuickLogin lock guest character: %w", err)
					}
					n, err := q.UpgradeGuestAccount(ctx, sqlcgen.UpgradeGuestAccountParams{
						ID: callerAcc.ID, PinHash: &cachedPINHash, UpgradedAt: &now,
					})
					if err != nil {
						return fmt.Errorf("identity.QuickLogin upgrade account: %w", err)
					}
					if n != 1 {
						return fmt.Errorf("identity.QuickLogin upgrade account: expected 1 row, got %d", n)
					}
					n, err = q.UpgradeGuestCharacter(ctx, sqlcgen.UpgradeGuestCharacterParams{
						ID: guestChar.ID, AccountID: callerAcc.ID, Code: &code, Name: prof.name,
						JobClassID: prof.jobClassID, Level: prof.level, UpdatedAt: now,
					})
					if db.IsUniqueViolation(err, "characters_code_uq") {
						return ErrCodeTaken
					}
					if db.IsForeignKeyViolation(err, "characters_job_class_id_fk") {
						return errUnknownJobClass()
					}
					if err != nil {
						return fmt.Errorf("identity.QuickLogin upgrade character: %w", err)
					}
					if n != 1 {
						return fmt.Errorf("identity.QuickLogin upgrade character: expected 1 row, got %d", n)
					}
					revoked, err := q.RevokeSession(ctx, sqlcgen.RevokeSessionParams{
						ID: p.SessionID, AccountID: callerAcc.ID, RevokedAt: &now,
					})
					if err != nil {
						return fmt.Errorf("identity.QuickLogin revoke guest session: %w", err)
					}
					if revoked > 0 {
						revokedSessions = append(revokedSessions, p.SessionID)
					}
					if err := q.CreateMemberSession(ctx, sqlcgen.CreateMemberSessionParams{
						ID: newSessionID, TokenHash: tokenHash, AccountID: callerAcc.ID,
						CurrentCharacterID: &guestChar.ID, CreatedAt: now, ExpiresAt: expiresAt,
						AbsoluteExpiresAt: &absExpiresAt, UserAgent: truncateUserAgent(in.UserAgent), Ip: validIP(in.IP),
					}); err != nil {
						return fmt.Errorf("identity.QuickLogin create upgraded session: %w", err)
					}
					out = QuickLoginResult{
						AccountID: callerAcc.ID, Kind: principal.KindMember, IsAdmin: false,
						Character: QuickLoginCharacter{
							ID: guestChar.ID, Code: code, Name: prof.name,
							JobClassID: prof.jobClassID, Level: prof.level,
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
					return fmt.Errorf("identity.QuickLogin revoke caller session: %w", err)
				}
				if revoked > 0 {
					revokedSessions = append(revokedSessions, p.SessionID)
				}
			}

			if err := q.CreateMemberAccount(ctx, sqlcgen.CreateMemberAccountParams{
				ID: newAccountID, PinHash: &cachedPINHash, CreatedAt: now,
			}); err != nil {
				return fmt.Errorf("identity.QuickLogin create account: %w", err)
			}
			err = q.CreateMemberPrimaryCharacter(ctx, sqlcgen.CreateMemberPrimaryCharacterParams{
				ID: newCharID, AccountID: newAccountID, Code: &code, Name: prof.name,
				JobClassID: prof.jobClassID, Level: prof.level, CreatedAt: now,
			})
			if db.IsUniqueViolation(err, "characters_code_uq") {
				return ErrCodeTaken
			}
			if db.IsForeignKeyViolation(err, "characters_job_class_id_fk") {
				return errUnknownJobClass()
			}
			if err != nil {
				return fmt.Errorf("identity.QuickLogin create character: %w", err)
			}
			if err := q.CreateMemberSession(ctx, sqlcgen.CreateMemberSessionParams{
				ID: newSessionID, TokenHash: tokenHash, AccountID: newAccountID,
				CurrentCharacterID: &newCharID, CreatedAt: now, ExpiresAt: expiresAt,
				AbsoluteExpiresAt: &absExpiresAt, UserAgent: truncateUserAgent(in.UserAgent), Ip: validIP(in.IP),
			}); err != nil {
				return fmt.Errorf("identity.QuickLogin create session: %w", err)
			}
			out = QuickLoginResult{
				AccountID: newAccountID, Kind: principal.KindMember, IsAdmin: false,
				Character: QuickLoginCharacter{
					ID: newCharID, Code: code, Name: prof.name,
					JobClassID: prof.jobClassID, Level: prof.level,
				},
				Token: token, CookieMaxAge: memberSessionAbsoluteMax,
				ExpiresAt: expiresAt, AbsoluteExpiresAt: absExpiresAt,
			}
			return nil
		}

		// 代碼已存在：依鎖順序鎖定目標帳號（與呼叫者帳號），重讀角色並驗證 PIN 與資格。
		lockIDs := []uuid.UUID{existing.AccountID}
		if p.HasSession() && p.AccountID != existing.AccountID {
			lockIDs = append(lockIDs, p.AccountID)
		}
		accounts, err := lockAccountsMap(ctx, q, lockIDs...)
		if err != nil {
			return err
		}
		targetAcc, ok := accounts[existing.AccountID]
		if !ok {
			return ErrInvalidCredentials
		}
		targetAccountLogID = targetAcc.ID

		targetChar, err := q.GetCharacterByCodeForUpdate(ctx, &code)
		if db.IsNoRows(err) {
			return ErrInvalidCredentials
		}
		if err != nil {
			return fmt.Errorf("identity.QuickLogin lock character: %w", err)
		}
		if targetChar.AccountID != targetAcc.ID {
			return fmt.Errorf("identity.QuickLogin character owner mismatch")
		}

		if err := canLoginWithPIN(targetAcc.PinHash != nil); err != nil {
			return err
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
				return fmt.Errorf("identity.QuickLogin check caller session: %w", sessErr)
			}
		}

		srcAcctKey := sourceAccountThrottleKey(ipKey, targetAcc.ID)
		wait, layer, locked, err := lockPINThrottles(ctx, tx, srcKey, srcAcctKey, now)
		if err != nil {
			return err
		}
		if locked {
			throttledLayer = layer
			bizErr = ErrTooManyAttempts.WithRetryAfter(wait)
			return nil
		}

		matched, err := crypto.VerifyPIN(in.PIN, m.pinPepper, *targetAcc.PinHash)
		if err != nil {
			return err
		}
		if !matched {
			wait, lockedLayer, entered, err := recordPINFailure(ctx, tx, srcKey, srcAcctKey, now)
			if err != nil {
				return err
			}
			pinFailed = true
			enteredGlobalAlert = entered
			if lockedLayer != "" {
				throttledLayer = lockedLayer
				bizErr = ErrTooManyAttempts.WithRetryAfter(wait)
			} else {
				bizErr = ErrInvalidCredentials
			}
			return nil
		}

		if err := q.DeleteAuthThrottle(ctx, srcAcctKey); err != nil {
			return fmt.Errorf("identity.QuickLogin clear src_acct throttle: %w", err)
		}

		banned, err := q.HasActiveBanForAccount(ctx, sqlcgen.HasActiveBanForAccountParams{
			AccountID: targetAcc.ID, Now: &now,
		})
		if err != nil {
			return fmt.Errorf("identity.QuickLogin check ban: %w", err)
		}
		if err := canUseAccountForLogin(banned); err != nil {
			ids, err := q.RevokeAllAccountSessions(ctx, sqlcgen.RevokeAllAccountSessionsParams{
				AccountID: targetAcc.ID, RevokedAt: &now,
			})
			if err != nil {
				return fmt.Errorf("identity.QuickLogin revoke banned sessions: %w", err)
			}
			revokedSessions = append(revokedSessions, ids...)
			bizErr = err
			return nil
		}

		if err := canLoginWithCharacter(targetChar.DeletedAt != nil); err != nil {
			return err
		}

		var guestMerge *GuestMergeResult
		if p.HasSession() {
			if canUpgradeGuestAccount(principal.Kind(callerAcc.Kind), callerAcc.GuestExpiredAt != nil) {
				guestSessions, err := q.ListActiveSessionIDsByAccount(ctx, sqlcgen.ListActiveSessionIDsByAccountParams{
					AccountID: callerAcc.ID, Now: now,
				})
				if err != nil {
					return fmt.Errorf("identity.QuickLogin list guest sessions: %w", err)
				}
				revokedSessions = append(revokedSessions, guestSessions...)
				deleted, err := q.DeleteGuestAccount(ctx, callerAcc.ID)
				if err != nil {
					return fmt.Errorf("identity.QuickLogin delete guest account: %w", err)
				}
				if deleted != 1 {
					return fmt.Errorf("identity.QuickLogin delete guest account: expected 1 row, got %d", deleted)
				}
				mergedGuestID = callerAcc.ID
				guestMerge = &GuestMergeResult{
					Claimed:  []GuestMergeItem{},
					Skipped:  []GuestMergeItem{},
					Warnings: []GuestMergeItem{},
				}
			} else {
				revoked, err := q.RevokeSession(ctx, sqlcgen.RevokeSessionParams{
					ID: p.SessionID, AccountID: callerAcc.ID, RevokedAt: &now,
				})
				if err != nil {
					return fmt.Errorf("identity.QuickLogin revoke caller session: %w", err)
				}
				if revoked > 0 {
					revokedSessions = append(revokedSessions, p.SessionID)
				}
			}
		}

		expiresAt := now.Add(memberSessionWindow)
		absExpiresAt := now.Add(memberSessionAbsoluteMax)
		if err := q.CreateMemberSession(ctx, sqlcgen.CreateMemberSessionParams{
			ID: newSessionID, TokenHash: tokenHash, AccountID: targetAcc.ID,
			CurrentCharacterID: &targetChar.ID, CreatedAt: now, ExpiresAt: expiresAt,
			AbsoluteExpiresAt: &absExpiresAt, UserAgent: truncateUserAgent(in.UserAgent), Ip: validIP(in.IP),
		}); err != nil {
			return fmt.Errorf("identity.QuickLogin create session: %w", err)
		}

		out = QuickLoginResult{
			AccountID: targetAcc.ID, Kind: principal.Kind(targetAcc.Kind), IsAdmin: targetAcc.IsAdmin,
			Character: QuickLoginCharacter{
				ID: targetChar.ID, Code: code, Name: targetChar.Name,
				JobClassID: targetChar.JobClassID, Level: targetChar.Level,
			},
			GuestMerge: guestMerge,
			Token:      token, CookieMaxAge: memberSessionAbsoluteMax,
			ExpiresAt: expiresAt, AbsoluteExpiresAt: absExpiresAt,
		}
		return nil
	})
	if err != nil {
		if staleCallerSession != uuid.Nil {
			m.ForgetSession(staleCallerSession)
		}
		return QuickLoginResult{}, err
	}

	m.forgetAndBroadcastRevoked(ctx, revokedSessions)
	if pinFailed {
		m.observePINFailure()
		m.logger.WarnContext(ctx, "快速登入 PIN 驗證失敗",
			slog.String("account_id", targetAccountLogID.String()),
			slog.String("ip", ipKey),
			slog.String("throttled_layer", throttledLayer),
			slog.Bool("global_alert", enteredGlobalAlert),
		)
	}
	if throttledLayer != "" {
		m.observePINThrottled(throttledLayer)
		if !pinFailed {
			m.logger.WarnContext(ctx, "快速登入因 PIN 錯誤節流被拒絕",
				slog.String("account_id", targetAccountLogID.String()),
				slog.String("ip", ipKey),
				slog.String("throttled_layer", throttledLayer),
			)
		}
	}
	if bizErr != nil {
		if errors.Is(bizErr, ErrAccountBanned) {
			m.logger.WarnContext(ctx, "快速登入因帳號封禁被拒絕",
				slog.String("account_id", targetAccountLogID.String()),
				slog.String("ip", ipKey),
			)
		}
		return QuickLoginResult{}, bizErr
	}
	if mergedGuestID != uuid.Nil {
		m.logger.InfoContext(ctx, "快速登入完成訪客帳號合併",
			slog.String("account_id", out.AccountID.String()),
			slog.String("guest_account_id", mergedGuestID.String()),
		)
	}
	return out, nil
}

func lockAccountsMap(ctx context.Context, q *sqlcgen.Queries, ids ...uuid.UUID) (map[uuid.UUID]sqlcgen.LockAccountsForUpdateRow, error) {
	rows, err := q.LockAccountsForUpdate(ctx, ids)
	if err != nil {
		return nil, fmt.Errorf("identity.lockAccountsMap: %w", err)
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
