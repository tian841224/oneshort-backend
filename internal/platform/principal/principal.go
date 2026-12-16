// Package principal 描述「是誰發出這個請求」（登入者）。
//
// 用途：handler 與用例用 principal.From(ctx) 取得目前的使用者，不能相信前端傳來的帳號 ID。
// 只有 session middleware（與 WebSocket gateway）可以把 Principal 放進 context。
package principal

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// Kind 是呼叫者的帳號種類。
type Kind string

// 帳號種類：匿名（未登入）、訪客、會員。
const (
	KindAnonymous Kind = ""
	KindGuest     Kind = "GUEST"
	KindMember    Kind = "MEMBER"
)

// Principal 是解析後的呼叫者。零值代表匿名呼叫者。
type Principal struct {
	AccountID   uuid.UUID
	Kind        Kind
	CharacterID uuid.UUID // 目前使用的角色；沒有角色的會員可能是零值
	IsAdmin     bool
	SessionID   uuid.UUID
}

// IsAnonymous、IsGuest、IsMember 判斷帳號種類。
func (p Principal) IsAnonymous() bool { return p.Kind == KindAnonymous }
func (p Principal) IsGuest() bool     { return p.Kind == KindGuest }
func (p Principal) IsMember() bool    { return p.Kind == KindMember }

// HasSession 回報呼叫者是否有身分（訪客或會員）。
func (p Principal) HasSession() bool { return !p.IsAnonymous() }

// ctxKey 是 Principal 在 context 裡的 key。
type ctxKey struct{}

// With 回傳帶有 p 的 context。
func With(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, ctxKey{}, p)
}

// From 回傳 ctx 裡的 Principal；沒有時回傳匿名的 Principal。
func From(ctx context.Context) Principal {
	p, _ := ctx.Value(ctxKey{}).(Principal)
	return p
}

// Resolver 把 session cookie 的 token 轉成 Principal。由 identity 模組實作，
// 組裝層（internal/app）把它注入 platform/httpx 與 platform/realtime。
type Resolver interface {
	// Resolve 遇到不認得、過期或已撤銷的 token 時，回傳匿名 Principal（不回傳錯誤）。
	Resolve(ctx context.Context, token string) (Principal, error)
	// Touch 記錄 session 有活動並延展期限（實作會自行限制寫入頻率）。
	Touch(ctx context.Context, sessionID uuid.UUID) (Extension, error)
}

// Extension 是 Touch 的結果。Extended 為 false 時期限沒有變動，呼叫端不必重設 cookie。
type Extension struct {
	Extended bool
	// CookieMaxAge 是瀏覽器 cookie 應保留的時間；伺服器端的到期時間才是 session 是否有效的依據。
	CookieMaxAge time.Duration
}
