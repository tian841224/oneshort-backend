// 用途：identity 的資格判斷（純函式）。寫入用例在交易內呼叫，HTTP handler 不做這些判斷。

package identity

import "github.com/tian841224/oneshort-backend/internal/platform/principal"

// canCreateGuest：只有沒有有效 session 的呼叫者可以建立訪客；已是訪客或會員回 409（docs/design/02 §4.1）。
func canCreateGuest(p principal.Principal) error {
	if p.HasSession() {
		return ErrAlreadyAuthenticated
	}
	return nil
}
