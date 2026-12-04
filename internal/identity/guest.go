// 用途：寫入用例 CreateGuest，`POST /guest-sessions` 用來建立拋棄式訪客（docs/design/02 §4.1）。
// 一個交易內建立訪客帳號、主角色（沒有角色代碼）與 session；也是寫入用例的參照範例
// （docs/framework/03 §2.4 八步驟）。建立訪客沒有既有資料要上鎖，也不發即時事件。

package identity

import (
	"context"
	"fmt"
	"net/netip"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// 訪客 session 的期限（docs/design/02 §3）。
const (
	// guestSessionWindow 是滑動期限：最後活動 + 24 小時，沒有絕對上限。
	guestSessionWindow = 24 * time.Hour
	// guestCookieMaxAge 是 cookie 的期限；伺服器端的 expires_at 才是有效性依據，cookie 固定設長。
	guestCookieMaxAge = 30 * 24 * time.Hour
	// maxUserAgent 是 sessions.user_agent 的上限（字元數），超過時截斷，與 sessions_user_agent_ck 一致。
	maxUserAgent = 512
)

// CreateGuestInput 是建立訪客的輸入。UserAgent 與 IP 只記在 session 上供稽核，IP 無效時不記錄。
type CreateGuestInput struct {
	Name       string
	JobClassID int16
	Level      int
	UserAgent  string
	IP         netip.Addr
}

// GuestSession 是建立好的訪客。Token 只能放進 cookie，不能寫進 log 或回應 body。
type GuestSession struct {
	AccountID   uuid.UUID
	CharacterID uuid.UUID
	Name        string
	JobClassID  int16
	Level       int16
	Token       string
	ExpiresAt   time.Time
}

// CreateGuest 建立訪客帳號、主角色與 session。p 是目前的呼叫者，已有 session 時回 ErrAlreadyAuthenticated。
// 只有交易提交成功才回傳結果；失敗時回傳零值與錯誤。
func (m *Module) CreateGuest(ctx context.Context, p principal.Principal, in CreateGuestInput) (GuestSession, error) {
	// 0. 驗證輸入，並在交易外準備好 ID 與 token（callback 重跑時沿用同一組值）
	prof, err := newProfile(in.Name, in.JobClassID, in.Level)
	if err != nil {
		return GuestSession{}, err
	}
	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return GuestSession{}, err
	}
	ids, err := newIDs(3)
	if err != nil {
		return GuestSession{}, err
	}
	accountID, characterID, sessionID := ids[0], ids[1], ids[2]

	var out GuestSession
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		// 1–3. 只新增資料，沒有既有資料要找、上鎖或重讀
		// 4. 資格判斷
		if err := canCreateGuest(p); err != nil {
			return err
		}
		// 5–6. 寫入；訪客的規則（沒有 PIN、不是管理員、恰好一個主角色、沒有角色代碼）由資料庫約束保證
		now := m.clock.Now()
		expiresAt := now.Add(guestSessionWindow)
		q := sqlcgen.New(tx)
		if err := q.CreateGuestAccount(ctx, sqlcgen.CreateGuestAccountParams{ID: accountID, CreatedAt: now}); err != nil {
			return fmt.Errorf("identity.CreateGuest account: %w", err)
		}
		err := q.CreatePrimaryCharacter(ctx, sqlcgen.CreatePrimaryCharacterParams{
			ID: characterID, AccountID: accountID, Name: prof.name,
			JobClassID: prof.jobClassID, Level: prof.level, CreatedAt: now,
		})
		if db.IsForeignKeyViolation(err, "characters_job_class_id_fk") {
			return errUnknownJobClass()
		}
		if err != nil {
			return fmt.Errorf("identity.CreateGuest character: %w", err)
		}
		if err := q.CreateSession(ctx, sqlcgen.CreateSessionParams{
			ID: sessionID, TokenHash: tokenHash, AccountID: accountID, CurrentCharacterID: &characterID,
			CreatedAt: now, ExpiresAt: expiresAt, UserAgent: truncateUserAgent(in.UserAgent), Ip: validIP(in.IP),
		}); err != nil {
			return fmt.Errorf("identity.CreateGuest session: %w", err)
		}
		// 7. 建立訪客不發即時事件
		// 8. 最後一步才整份賦值：callback 遇到衝突可能重跑
		out = GuestSession{
			AccountID: accountID, CharacterID: characterID, Name: prof.name,
			JobClassID: prof.jobClassID, Level: prof.level, Token: token, ExpiresAt: expiresAt,
		}
		return nil
	})
	if err != nil {
		return GuestSession{}, err
	}
	return out, nil
}

// newIDs 產生 n 個 UUIDv7。
func newIDs(n int) ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, n)
	for i := range ids {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("identity: new id: %w", err)
		}
		ids[i] = id
	}
	return ids, nil
}

// truncateUserAgent 把 user agent 截到 maxUserAgent 個字元；空字串不記錄。
func truncateUserAgent(ua string) *string {
	if ua == "" {
		return nil
	}
	if utf8.RuneCountInString(ua) > maxUserAgent {
		ua = string([]rune(ua)[:maxUserAgent])
	}
	return &ua
}

// validIP 回傳可以寫進 sessions.ip 的位址；無效時不記錄。
func validIP(addr netip.Addr) *netip.Addr {
	if !addr.IsValid() {
		return nil
	}
	return &addr
}
