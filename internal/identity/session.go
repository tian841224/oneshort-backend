// 用途：session 的解析、滑動延展與登出。Resolve 與 Touch 實作 principal.Resolver，
// 由 HTTP 中介層在每個請求呼叫；Logout 是 `POST /auth/logout` 的寫入用例；
// ForgetSession、ForgetAllSessions 給 rt:control 訂閱端在其他實例撤銷 session 時清快取。

package identity

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// session 的期限與延展節流。伺服器端的 expires_at 是唯一有效性依據；cookie 固定設長，
// 只靠 WebSocket 延展時瀏覽器的 cookie 也不會先過期。
const (
	// guestSessionWindow 是訪客的滑動期限：最後活動 + 30 分鐘，沒有絕對上限。
	guestSessionWindow = 30 * time.Minute
	// memberSessionWindow 是會員的滑動期限：最後活動 + 30 天，不超過 absolute_expires_at。
	memberSessionWindow = 30 * 24 * time.Hour
	// memberSessionAbsoluteMax 是會員 session 的絕對上限：建立後 90 天。
	memberSessionAbsoluteMax = 90 * 24 * time.Hour
	// guestCookieMaxAge 是訪客 cookie 的期限；會員 cookie 設到 absolute_expires_at。
	guestCookieMaxAge = 30 * 24 * time.Hour
	// last_seen_at 距今超過延展間隔才寫入資料庫，實際到期最多比理論值早這麼久。
	// 訪客期限短，間隔也要短，避免離線不到 30 分鐘就過期太多。
	guestTouchInterval  = time.Minute
	memberTouchInterval = 10 * time.Minute
)

// 每個 api 實例的 session 快取。TTL 是其他實例撤銷 session 而本實例漏掉廣播時，最久的生效延遲。
const (
	sessionCacheCapacity = 10_000
	sessionCacheTTL      = 30 * time.Second
)

// Resolve 把 session cookie 的 token 轉成 Principal。token 格式不合（不查資料庫）、不認得、
// session 已撤銷或已過期時回傳匿名 Principal；只有資料庫錯誤才回傳錯誤。
func (m *Module) Resolve(ctx context.Context, token string) (principal.Principal, error) {
	if !crypto.ValidToken(token) {
		return principal.Principal{}, nil
	}
	now := m.clock.Now()
	key := string(crypto.HashToken(token))
	if e, ok := m.sessions.get(key, now); ok {
		return e.principal, nil
	}
	gen := m.sessions.generation()
	row, err := sqlcgen.New(m.pool).FindActiveSession(ctx, sqlcgen.FindActiveSessionParams{TokenHash: []byte(key), Now: now})
	if db.IsNoRows(err) {
		return principal.Principal{}, nil
	}
	if err != nil {
		return principal.Principal{}, fmt.Errorf("identity.Resolve: 解析 session 失敗: %w", err)
	}
	p := principal.Principal{
		AccountID: row.AccountID,
		Kind:      principal.Kind(row.Kind),
		SessionID: row.ID,
	}
	if row.CurrentCharacterID != nil {
		p.CharacterID = *row.CurrentCharacterID
	}
	m.sessions.put(cachedSession{tokenHash: key, principal: p, lastSeenAt: row.LastSeenAt, expiresAt: row.ExpiresAt, loadedAt: now}, gen)
	return p, nil
}

// Touch 記錄 session 有活動。上次寫入距今不到延展間隔時不碰資料庫；
// 否則延展 expires_at（訪客 30 分鐘、會員 30 天，不超過絕對上限）並回傳 cookie 應保留的時間。
// session 已撤銷、已過期，或別的實例剛延展過時不延展，並丟掉快取項目讓下次重新讀取。
func (m *Module) Touch(ctx context.Context, sessionID uuid.UUID) (principal.Extension, error) {
	now := m.clock.Now()
	guestStaleBefore, memberStaleBefore := now.Add(-guestTouchInterval), now.Add(-memberTouchInterval)
	if kind, seen, ok := m.sessions.lastSeen(sessionID); ok {
		staleBefore := memberStaleBefore
		if kind == principal.KindGuest {
			staleBefore = guestStaleBefore
		}
		if !seen.Before(staleBefore) {
			return principal.Extension{}, nil
		}
	}
	var row sqlcgen.ExtendSessionRow
	found := false
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		r, err := sqlcgen.New(tx).ExtendSession(ctx, sqlcgen.ExtendSessionParams{
			ID: sessionID, SeenAt: now, GuestStaleBefore: guestStaleBefore, MemberStaleBefore: memberStaleBefore,
			GuestExpiresAt: now.Add(guestSessionWindow), MemberExpiresAt: now.Add(memberSessionWindow),
		})
		if db.IsNoRows(err) {
			row, found = sqlcgen.ExtendSessionRow{}, false
			return nil
		}
		if err != nil {
			return fmt.Errorf("identity.Touch: 更新 session 有效期失敗: %w", err)
		}
		row, found = r, true
		return nil
	})
	if err != nil {
		return principal.Extension{}, err
	}
	if !found {
		m.sessions.drop(sessionID)
		return principal.Extension{}, nil
	}
	m.sessions.extended(sessionID, now, row.ExpiresAt)
	return principal.Extension{Extended: true, CookieMaxAge: cookieMaxAge(principal.Kind(row.Kind), row.AbsoluteExpiresAt, now)}, nil
}

// cookieMaxAge 回傳 cookie 應保留的時間：訪客固定 30 天，會員到絕對上限。
func cookieMaxAge(kind principal.Kind, absoluteExpiresAt *time.Time, now time.Time) time.Duration {
	if kind == principal.KindGuest || absoluteExpiresAt == nil {
		return guestCookieMaxAge
	}
	return absoluteExpiresAt.Sub(now)
}

// Logout 撤銷 token 對應的 session；即使 session 已過期也撤銷。訪客登出後帳號立即過期。
// token 格式不合（不查資料庫）、不認得或 session 已撤銷時不回錯誤。這次真的撤銷了 session 時，commit 後清掉本實例的快取
// 並廣播給其他實例；廣播失敗只記 log，其他實例最晚在快取 TTL 後拒絕這個 token。
func (m *Module) Logout(ctx context.Context, token string) error {
	if !crypto.ValidToken(token) {
		return nil
	}
	hash := crypto.HashToken(token)
	var revoked []uuid.UUID
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		revoked = nil
		q := sqlcgen.New(tx)
		s, err := q.FindSessionByTokenHash(ctx, hash)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("identity.Logout: 查詢 session 失敗: %w", err)
		}
		kind, err := q.GetAccountKindForLogout(ctx, s.AccountID)
		if db.IsNoRows(err) {
			// 帳號在查到 session 之後被刪除，session 也已連帶刪除
			return nil
		}
		if err != nil {
			return fmt.Errorf("identity.Logout: 鎖定帳號失敗: %w", err)
		}
		_, revoked, err = m.endCaller(ctx, tx, s.ID, s.AccountID, principal.Kind(kind), m.clock.Now())
		return err
	})
	if err != nil {
		return err
	}
	m.forgetAndBroadcastRevoked(ctx, revoked)
	return nil
}

// forgetAndBroadcastRevoked 先清除整批登入快取、關閉本機連線，避免控制頻道延遲拖住後續撤銷。
// 廣播失敗只記 log，其他實例最晚在快取 TTL 後拒絕舊 token。
func (m *Module) forgetAndBroadcastRevoked(ctx context.Context, sessionIDs []uuid.UUID) {
	for _, id := range sessionIDs {
		m.ForgetSession(id)
	}
	if m.closeSession != nil {
		for _, id := range sessionIDs {
			m.closeSession(id)
		}
	}
	if m.broadcaster == nil {
		return
	}
	// 客戶端在 commit 後斷線不該讓廣播失敗。
	publishCtx := context.WithoutCancel(ctx)
	for _, id := range sessionIDs {
		if err := m.broadcaster.PublishSessionRevoked(publishCtx, id); err != nil {
			m.logger.WarnContext(ctx, "廣播 session 撤銷失敗，其他實例將在快取過期後生效", slog.Any("error", err))
		}
	}
}

// forgetAndBroadcastAccountInvalidated 清掉本實例對指定帳號的全部 session 快取並廣播給其他實例；
// 廣播失敗只記 log，其他實例最晚在快取 TTL 後重新讀取資料庫。
func (m *Module) forgetAndBroadcastAccountInvalidated(ctx context.Context, accountID uuid.UUID) {
	m.ForgetAccountSessions(accountID)
	if m.broadcaster == nil {
		return
	}
	if err := m.broadcaster.PublishAccountSessionsInvalidated(context.WithoutCancel(ctx), accountID); err != nil {
		m.logger.WarnContext(ctx, "廣播帳號 session 快取失效失敗，其他實例將在快取過期後生效", slog.Any("error", err))
	}
}

// ForgetSession 丟掉本實例對 sessionID 的快取，下一次請求會重新讀取資料庫。
func (m *Module) ForgetSession(sessionID uuid.UUID) { m.sessions.forget(sessionID) }

// ForgetAccountSessions 丟掉本實例對 accountID 全部 session 的快取，下一次請求會重新讀取資料庫。
func (m *Module) ForgetAccountSessions(accountID uuid.UUID) { m.sessions.forgetAccount(accountID) }

// ForgetAllSessions 清空本實例的 session 快取（撤銷廣播可能漏掉時使用）。
func (m *Module) ForgetAllSessions() { m.sessions.clear() }

// GetCurrentPrincipal 在呼叫端的讀取快照內重驗 session 與帳號狀態，不讀寫快取。
func (m *Module) GetCurrentPrincipal(ctx context.Context, q db.Querier, p principal.Principal) (principal.Principal, error) {
	if !p.HasSession() {
		return principal.Principal{}, apperr.ErrSessionRequired
	}
	row, err := sqlcgen.New(q).FindCurrentPrincipal(ctx, sqlcgen.FindCurrentPrincipalParams{
		SessionID: p.SessionID, AccountID: p.AccountID, Now: m.clock.Now(),
	})
	if db.IsNoRows(err) {
		return principal.Principal{}, apperr.ErrSessionRequired
	}
	if err != nil {
		return principal.Principal{}, fmt.Errorf("identity.GetCurrentPrincipal: 讀取 session 身分失敗: %w", err)
	}
	fresh := principal.Principal{AccountID: row.AccountID, Kind: principal.Kind(row.Kind), SessionID: row.ID}
	if row.CurrentCharacterID != nil {
		fresh.CharacterID = *row.CurrentCharacterID
	}
	return fresh, nil
}

// LockSession 在呼叫端交易中鎖定帳號、重驗 session，回傳最新帳號身分及目前角色；允許沒有目前角色。
func (m *Module) LockSession(ctx context.Context, tx db.Tx, p principal.Principal) (principal.Principal, error) {
	return m.LockSessionWithAccounts(ctx, tx, p, nil)
}

// LockSessionWithAccounts 依主鍵升序一起鎖定呼叫者與相關帳號，避免多個帳號各自持有一把鎖再互等。
// 只驗證呼叫者的 session，其他帳號的角色歸屬與參與資格由呼叫端在上鎖後重讀。
func (m *Module) LockSessionWithAccounts(ctx context.Context, tx db.Tx, p principal.Principal, related []uuid.UUID) (principal.Principal, error) {
	if !p.HasSession() {
		return principal.Principal{}, apperr.ErrSessionRequired
	}
	// 這些用例不刪除帳號。保留帳號異動互斥，讓持有隊伍鎖的交易可以寫入通知。
	q := sqlcgen.New(tx)
	accounts, err := lockAccountsNoKeyUpdate(ctx, q, append([]uuid.UUID{p.AccountID}, related...))
	if err != nil {
		return principal.Principal{}, err
	}
	account, characterID, _, err := m.verifyLockedCaller(ctx, q, p, accounts)
	if err != nil {
		return principal.Principal{}, err
	}
	accountInactive := account.GuestExpiredAt != nil || account.MergedInto != nil
	if err := canUseSession(accountInactive); err != nil {
		return principal.Principal{}, err
	}
	fresh := principal.Principal{AccountID: account.ID, Kind: principal.Kind(account.Kind), SessionID: p.SessionID}
	if characterID != nil {
		fresh.CharacterID = *characterID
	}
	return fresh, nil
}

// LockCurrentCharacter 在發言交易中鎖定帳號，允許其他交易同時檢查帳號外鍵，並回傳有效 session 的目前角色。
func (m *Module) LockCurrentCharacter(ctx context.Context, tx db.Tx, p principal.Principal) (uuid.UUID, error) {
	if !p.HasSession() {
		return uuid.Nil, apperr.ErrSessionRequired
	}
	q := sqlcgen.New(tx)
	account, err := q.GetChatAccountForNoKeyUpdate(ctx, p.AccountID)
	if db.IsNoRows(err) {
		return uuid.Nil, apperr.ErrSessionRequired
	}
	if err != nil {
		return uuid.Nil, fmt.Errorf("identity: 鎖定發言帳號失敗: %w", err)
	}
	characterID, _, err := m.verifySessionAfterAccountLock(ctx, q, p)
	if err != nil {
		return uuid.Nil, err
	}
	accountInactive := account.GuestExpiredAt != nil || account.MergedInto != nil
	if err := canUseCurrentCharacter(accountInactive, characterID != nil && *characterID != uuid.Nil); err != nil {
		return uuid.Nil, err
	}
	return *characterID, nil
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
