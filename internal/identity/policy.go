// 用途：identity 的資格判斷（純函式）。寫入用例在交易內呼叫，HTTP handler 不做這些判斷。

package identity

import "github.com/tian841224/oneshort-backend/internal/platform/principal"

// canCreateGuest：只有沒有有效 session 的呼叫者可以建立訪客；已是訪客或會員回 409。
func canCreateGuest(p principal.Principal) error {
	if p.HasSession() {
		return ErrAlreadyAuthenticated
	}
	return nil
}

// canLoginWithPIN：目標帳號必須已設定 PIN，否則只能走 Discord 登入。
func canLoginWithPIN(hasPIN bool) error {
	if !hasPIN {
		return ErrDiscordOnly
	}
	return nil
}

// canUseAccountForLogin：帳號被封禁時拒絕登入。
func canUseAccountForLogin(banned bool) error {
	if banned {
		return ErrAccountBanned
	}
	return nil
}

// canLoginWithCharacter：已軟刪除的角色不能用來登入。
func canLoginWithCharacter(deleted bool) error {
	if deleted {
		return ErrCharacterUnavailable
	}
	return nil
}

// canUpgradeGuestAccount：只有未過期的訪客帳號可以原地升級為會員。
func canUpgradeGuestAccount(kind principal.Kind, expired bool) bool {
	return kind == principal.KindGuest && !expired
}
