// 用途：寫入用例 CreateGuest，`POST /guest-sessions` 用來建立拋棄式訪客，
// 在單一交易內建立訪客帳號與主角色（沒有玩家代碼），提交後建立 session。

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

// maxUserAgent 是 session 記錄的 user agent 上限（字元數），超過時截斷。
const maxUserAgent = 256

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
// 失敗時回傳零值與錯誤。提交後才無法建立 session 時，留下的帳號由訪客過期排程清除。
func (m *Module) CreateGuest(ctx context.Context, p principal.Principal, in CreateGuestInput) (GuestSession, error) {
	prof, err := validateRequiredProfile(&in.Name, &in.JobClassID, &in.Level)
	if err != nil {
		return GuestSession{}, err
	}
	if err := canCreateGuest(p); err != nil {
		return GuestSession{}, err
	}
	if err := m.sessions.ready(ctx); err != nil {
		return GuestSession{}, err
	}
	// 在交易外先產生 ID 與 token，確保交易衝突重試時沿用同一組值
	token, tokenHash, err := crypto.NewToken()
	if err != nil {
		return GuestSession{}, err
	}
	ids, err := newIDs(2)
	if err != nil {
		return GuestSession{}, err
	}
	accountID, characterID := ids[0], ids[1]

	var now time.Time
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		now = m.clock.Now()
		q := sqlcgen.New(tx)
		if err := q.CreateGuestAccount(ctx, sqlcgen.CreateGuestAccountParams{ID: accountID, CreatedAt: now}); err != nil {
			return fmt.Errorf("identity.CreateGuest: 建立訪客帳號失敗: %w", err)
		}
		err := q.CreatePrimaryCharacter(ctx, sqlcgen.CreatePrimaryCharacterParams{
			ID: characterID, AccountID: accountID, Name: prof.name,
			JobClassID: prof.jobClassID, Level: prof.level, CreatedAt: now,
		})
		if db.IsForeignKeyViolation(err, "characters_job_class_id_fk") {
			return errUnknownJobClass()
		}
		if err != nil {
			return fmt.Errorf("identity.CreateGuest: 建立訪客角色失敗: %w", err)
		}
		return nil
	})
	if err != nil {
		return GuestSession{}, err
	}
	expiresAt := now.Add(guestSessionWindow)
	// 帳號剛建立，外部還無從封禁，不需要重查。
	if _, err := m.sessions.replace(context.WithoutCancel(ctx), principal.Principal{}, newSession{
		accountID: accountID, kind: principal.KindGuest, characterID: characterID, tokenHash: tokenHash,
		createdAt: now, expiresAt: expiresAt, userAgent: in.UserAgent, ip: in.IP,
	}); err != nil {
		return GuestSession{}, err
	}
	return GuestSession{
		AccountID: accountID, CharacterID: characterID, Name: prof.name,
		JobClassID: prof.jobClassID, Level: prof.level, Token: token, ExpiresAt: expiresAt,
	}, nil
}

// newIDs 產生 n 個 UUIDv7。
func newIDs(n int) ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, n)
	for i := range ids {
		id, err := uuid.NewV7()
		if err != nil {
			return nil, fmt.Errorf("identity: 產生 ID 失敗: %w", err)
		}
		ids[i] = id
	}
	return ids, nil
}

// truncateUserAgent 把 user agent 截到 maxUserAgent 個字元。
func truncateUserAgent(ua string) string {
	if utf8.RuneCountInString(ua) > maxUserAgent {
		return string([]rune(ua)[:maxUserAgent])
	}
	return ua
}
