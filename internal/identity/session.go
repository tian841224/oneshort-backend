// 用途：session 的解析、滑動延展、換發、撤銷與登出，以及寫入交易內的帳號重驗。
// Resolve 與 Touch 實作 principal.Resolver，由 HTTP 中介層與 WebSocket Gateway 呼叫；
// Logout 是 `POST /auth/logout` 的寫入用例。
// session 是否有效在交易前查 Redis，交易內只重驗資料庫的帳號狀態。

package identity

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// session 的期限與延展節流。Redis 內的到期時間是唯一有效性依據；cookie 固定設長，
// 只靠 WebSocket 延展時瀏覽器的 cookie 也不會先過期。
const (
	// guestSessionWindow 是訪客的滑動期限：最後活動 + 30 分鐘，沒有絕對上限。
	guestSessionWindow = 30 * time.Minute
	// memberSessionWindow 是會員的滑動期限：最後活動 + 30 天，不超過絕對上限。
	memberSessionWindow = 30 * 24 * time.Hour
	// memberSessionAbsoluteMax 是會員 session 的絕對上限：建立後 90 天。
	memberSessionAbsoluteMax = 90 * 24 * time.Hour
	// guestCookieMaxAge 是訪客 cookie 的期限；會員 cookie 設到絕對上限。
	guestCookieMaxAge = 30 * 24 * time.Hour
	// 上次活動距今超過延展間隔才寫入，實際到期最多比理論值早這麼久。
	// 訪客期限短，間隔也要短，避免離線不到 30 分鐘就過期太多。
	guestTouchInterval  = time.Minute
	memberTouchInterval = 10 * time.Minute
)

// Resolve 把 session cookie 的 token 轉成 Principal。token 格式不合、不認得、已撤銷或已過期時回傳匿名 Principal；
// 連不上 Redis 時回 ErrSessionVerifying，呼叫端不可當成未登入。
func (m *Module) Resolve(ctx context.Context, token string) (principal.Principal, error) {
	rec, _, err := m.sessions.findByToken(ctx, token, m.clock.Now())
	return rec.principal, err
}

// Touch 記錄 session 有活動。上次延展距今不到延展間隔、session 已撤銷或已過期時不延展；
// 否則延展期限（訪客 30 分鐘、會員 30 天，不超過絕對上限）並回傳 cookie 應保留的時間。
func (m *Module) Touch(ctx context.Context, sessionID uuid.UUID) (principal.Extension, error) {
	now := m.clock.Now()
	kind, absoluteExpiresAt, extended, err := m.sessions.touch(ctx, sessionID, now)
	if err != nil || !extended {
		return principal.Extension{}, err
	}
	return principal.Extension{Extended: true, CookieMaxAge: cookieMaxAge(kind, absoluteExpiresAt, now)}, nil
}

// cookieMaxAge 回傳 cookie 應保留的時間：訪客固定 30 天，會員到絕對上限。
func cookieMaxAge(kind principal.Kind, absoluteExpiresAt *time.Time, now time.Time) time.Duration {
	if kind == principal.KindGuest || absoluteExpiresAt == nil {
		return guestCookieMaxAge
	}
	return absoluteExpiresAt.Sub(now)
}

// Logout 撤銷 token 對應的 session，訪客登出後帳號立即過期。token 不認得或 session 已失效時不回錯誤。
// 訪客先在資料庫結束身分再撤銷 session，撤銷失敗時仍可用同一個 token 重試。
func (m *Module) Logout(ctx context.Context, token string) error {
	rec, found, err := m.sessions.findByToken(ctx, token, m.clock.Now())
	if err != nil || !found {
		return err
	}
	p := rec.principal
	sessionID := p.SessionID
	if p.IsGuest() {
		ended := false
		err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
			ended = false
			kind, err := sqlcgen.New(tx).GetAccountKindForLogout(ctx, p.AccountID)
			if db.IsNoRows(err) {
				return nil
			}
			if err != nil {
				return fmt.Errorf("identity.Logout: 鎖定帳號失敗: %w", err)
			}
			// 剛升級成會員的帳號只登出這個舊 session，不能結束會員身分。
			if principal.Kind(kind) != principal.KindGuest {
				return nil
			}
			ended = true
			_, err = m.endGuest(ctx, tx, p.AccountID, m.clock.Now())
			return err
		})
		if err != nil {
			return err
		}
		if ended {
			sessionID = uuid.Nil
		}
	}
	return m.revokeSessions(ctx, p.AccountID, sessionID)
}

// startSession 在登入交易提交後建立新 session，並結束 caller 原本的登入。pinHash 是登入交易讀到的 PIN 雜湊。
// 建立後重查一次帳號：封禁與變更 PIN 都先寫資料庫再刪除 session，若剛好發生在登入交易與建立 session 之間，
// 刪除時還沒有這個 session，必須由這裡補刪。重查失敗也刪除，寧可要求重新登入。
func (m *Module) startSession(ctx context.Context, caller principal.Principal, s newSession, pinHash *string) error {
	// 資料庫已提交，客戶端斷線不應留下只做一半的登入。每個操作各有時間上限。
	ctx = context.WithoutCancel(ctx)
	revoked, err := m.sessions.replace(ctx, caller, s)
	if err != nil {
		return err
	}
	m.closeRevoked(ctx, revoked)

	checkCtx, cancel := context.WithTimeout(ctx, sessionStoreTimeout)
	defer cancel()
	now := m.clock.Now()
	state, err := sqlcgen.New(m.pool).FindLoginState(checkCtx, sqlcgen.FindLoginStateParams{AccountID: s.accountID, Now: now})
	switch {
	case db.IsNoRows(err):
		err = apperr.ErrSessionRequired
	case err != nil:
		err = fmt.Errorf("identity: 重查登入帳號失敗: %w", err)
	case state.Banned:
		m.revokeBannedAccount(ctx, s.accountID)
		return ErrAccountBanned
	case pinHash != nil && !equalStringPtr(pinHash, state.PinHash):
		err = apperr.ErrSessionRequired
	default:
		return nil
	}
	if rerr := m.revokeSessions(ctx, s.accountID, sessionIDFromHash(s.tokenHash)); rerr != nil {
		m.logger.ErrorContext(ctx, "撤銷未通過複查的 session 失敗",
			slog.String("account_id", s.accountID.String()), slog.Any("error", rerr))
	}
	return err
}

// revokeSessions 撤銷帳號的一個或全部（sessionID 為零值）session，並關閉對應的即時連線。
func (m *Module) revokeSessions(ctx context.Context, accountID, sessionID uuid.UUID) error {
	ctx = context.WithoutCancel(ctx)
	revoked, err := m.sessions.revoke(ctx, accountID, sessionID)
	if err != nil {
		return err
	}
	m.closeRevoked(ctx, revoked)
	return nil
}

// revokeBannedAccount 撤銷已確認遭封禁帳號的全部 session。撤銷失敗不改變拒絕登入的結果，只記 log。
func (m *Module) revokeBannedAccount(ctx context.Context, accountID uuid.UUID) {
	if err := m.revokeSessions(ctx, accountID, uuid.Nil); err != nil {
		m.logger.ErrorContext(ctx, "撤銷遭封禁帳號的 session 失敗",
			slog.String("account_id", accountID.String()), slog.Any("error", err))
	}
}

// dropStaleSession 在登入被拒絕時撤銷 caller 的 session。資料庫已結束或升級帳號、Redis 卻剛好中斷時會留下這種 session，
// 不撤銷的話，帶著它的每次登入都會被拒絕。失敗只記 log，下次登入會再試。
func (m *Module) dropStaleSession(ctx context.Context, caller principal.Principal, err error) {
	if !caller.HasSession() || !errors.Is(err, apperr.ErrSessionRequired) {
		return
	}
	if err := m.revokeSessions(ctx, caller.AccountID, caller.SessionID); err != nil {
		m.logger.WarnContext(ctx, "撤銷失效帳號的 session 失敗",
			slog.String("account_id", caller.AccountID.String()), slog.Any("error", err))
	}
}

// closeRevoked 先關閉本機連線，再通知其他實例。通知失敗只記 log：session 已經失效，
// 其他實例的連線在下一次操作或定期驗證時關閉。
func (m *Module) closeRevoked(ctx context.Context, sessionIDs []uuid.UUID) {
	if m.closeSession != nil {
		for _, id := range sessionIDs {
			m.closeSession(id)
		}
	}
	if m.broadcaster == nil {
		return
	}
	for _, id := range sessionIDs {
		if err := m.broadcaster.PublishSessionRevoked(ctx, id); err != nil {
			m.logger.WarnContext(ctx, "廣播 session 撤銷失敗，其他實例的即時連線將延後關閉", slog.Any("error", err))
		}
	}
}

// GetCurrentPrincipal 在呼叫端的讀取快照內重驗帳號狀態與目前角色的歸屬，不重查 session。
func (m *Module) GetCurrentPrincipal(ctx context.Context, q db.Querier, p principal.Principal) (principal.Principal, error) {
	if !p.HasSession() {
		return principal.Principal{}, apperr.ErrSessionRequired
	}
	row, err := sqlcgen.New(q).FindCurrentPrincipal(ctx, sqlcgen.FindCurrentPrincipalParams{
		AccountID: p.AccountID, Kind: string(p.Kind), CharacterID: p.CharacterID,
	})
	if db.IsNoRows(err) {
		return principal.Principal{}, apperr.ErrSessionRequired
	}
	if err != nil {
		return principal.Principal{}, fmt.Errorf("identity.GetCurrentPrincipal: 重驗登入帳號失敗: %w", err)
	}
	fresh := p
	fresh.CharacterID = uuid.Nil
	if row.CurrentCharacterID != nil {
		fresh.CharacterID = *row.CurrentCharacterID
	}
	return fresh, nil
}

// LockSession 在呼叫端交易中鎖定帳號並重驗狀態，回傳帳號身分及目前角色；允許沒有目前角色。
func (m *Module) LockSession(ctx context.Context, tx db.Tx, p principal.Principal) (principal.Principal, error) {
	return m.LockSessionWithAccounts(ctx, tx, p, nil)
}

// LockSessionWithAccounts 依主鍵升序一起鎖定呼叫者與相關帳號，避免多個帳號各自持有一把鎖再互等。
// 只重驗呼叫者的帳號，其他帳號的角色歸屬與參與資格由呼叫端在上鎖後重讀。
func (m *Module) LockSessionWithAccounts(ctx context.Context, tx db.Tx, p principal.Principal, related []uuid.UUID) (principal.Principal, error) {
	if !p.HasSession() {
		return principal.Principal{}, apperr.ErrSessionRequired
	}
	// 這些用例不刪除帳號。保留帳號異動互斥，讓持有隊伍鎖的交易可以寫入通知。
	if _, err := lockAccountsNoKeyUpdate(ctx, sqlcgen.New(tx), append([]uuid.UUID{p.AccountID}, related...)); err != nil {
		return principal.Principal{}, err
	}
	return m.GetCurrentPrincipal(ctx, tx, p)
}

// LockCurrentCharacter 在發言交易中鎖定帳號，允許其他交易同時檢查帳號外鍵，並回傳目前角色。
// related 是同一交易要引用其資料的其他帳號，與發言者一起依主鍵升序上鎖。
func (m *Module) LockCurrentCharacter(ctx context.Context, tx db.Tx, p principal.Principal, related ...uuid.UUID) (uuid.UUID, error) {
	fresh, err := m.LockSessionWithAccounts(ctx, tx, p, related)
	if err != nil {
		return uuid.Nil, err
	}
	if err := canUseCurrentCharacter(fresh.CharacterID != uuid.Nil); err != nil {
		return uuid.Nil, err
	}
	return fresh.CharacterID, nil
}

// LockOwnedCharacter 在呼叫端的交易中鎖定帳號與其名下指定的角色，回傳鎖定當下的角色資料與最新的帳號身分
// （呼叫端用最新身分授權，不能用請求開始時解析的舊 Principal）。
// 別人的角色與不存在的 ID 一律回 IDENTITY_CHARACTER_NOT_FOUND，不透露角色是否存在；已停用的角色回
// IDENTITY_CHARACTER_UNAVAILABLE。鎖順序是帳號再角色。
func (m *Module) LockOwnedCharacter(ctx context.Context, tx db.Tx, p principal.Principal, characterID uuid.UUID) (Character, principal.Principal, error) {
	fresh, err := m.LockSession(ctx, tx, p)
	if err != nil {
		return Character{}, principal.Principal{}, err
	}
	row, err := sqlcgen.New(tx).GetOwnedCharacterForUpdate(ctx, sqlcgen.GetOwnedCharacterForUpdateParams{
		ID: characterID, AccountID: fresh.AccountID,
	})
	if db.IsNoRows(err) {
		return Character{}, principal.Principal{}, ErrCharacterNotFound
	}
	if err != nil {
		return Character{}, principal.Principal{}, fmt.Errorf("identity: 鎖定角色失敗: %w", err)
	}
	if row.DeletedAt != nil {
		return Character{}, principal.Principal{}, ErrCharacterUnavailable
	}
	return characterFromRow(row), fresh, nil
}
