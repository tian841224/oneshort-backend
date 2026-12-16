// 用途：identity 的資格判斷（純函式）。寫入用例在交易內呼叫，HTTP handler 不做這些判斷。

package identity

import (
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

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

type systemAdminFacts struct {
	kind              principal.Kind
	isAdmin           bool
	merged            bool
	hasPIN            bool
	hasPlayerIdentity bool
}

func canUseSystemAdmin(f systemAdminFacts) error {
	if f.kind != principal.KindMember || !f.isAdmin || f.merged || f.hasPIN || f.hasPlayerIdentity {
		return apperr.ErrAdminRequired
	}
	return nil
}

// canBan 以鎖定後的身分判斷。管理員自己的 Discord 也屬於受保護的帳號。
func canBan(actor principal.Principal, targetIsAdmin bool) error {
	if !actor.IsMember() || !actor.IsAdmin {
		return apperr.ErrAdminRequired
	}
	if targetIsAdmin {
		return ErrBanAdminProtected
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

// canManageMemberCharacters：只有正式會員可以新增或刪除角色。
func canManageMemberCharacters(kind principal.Kind) error {
	if kind != principal.KindMember {
		return apperr.ErrMemberRequired
	}
	return nil
}

// canUpdateCharacterFields：訪客只能修改自己角色的顯示資料（名稱、職業、等級），不能設定代碼或停用狀態。
func canUpdateCharacterFields(kind principal.Kind, hasCode, hasIsActive bool) error {
	if kind != principal.KindMember && (hasCode || hasIsActive) {
		return apperr.ErrMemberRequired
	}
	return nil
}

// canDeactivateCharacter：停用目前主要角色時，若帳號還有其他啟用角色則拒絕，必須先切換主要角色。
func canDeactivateCharacter(isPrimary bool, otherActiveCount int) error {
	if isPrimary && otherActiveCount > 0 {
		return ErrPrimaryCharacterProtected
	}
	return nil
}

// canSelectCharacter：已停用的角色不能設為目前使用角色。
func canSelectCharacter(deleted bool) error {
	if deleted {
		return ErrCharacterUnavailable
	}
	return nil
}

// canUpdatePIN：只有正式會員可以設定或變更快速登入 PIN。
func canUpdatePIN(kind principal.Kind) error {
	if kind != principal.KindMember {
		return apperr.ErrMemberRequired
	}
	return nil
}

// canStartDiscordAuthorize：login 用途任何身分皆可發起；link 用途只允許已登入的正式會員。
func canStartDiscordAuthorize(p principal.Principal, intent DiscordIntent) error {
	if intent == DiscordIntentLink {
		if !p.HasSession() {
			return apperr.ErrSessionRequired
		}
		if p.Kind != principal.KindMember {
			return apperr.ErrMemberRequired
		}
	}
	return nil
}

// canLinkDiscord：只有正式會員可以綁定 Discord（訪客必須走登入流程完成原地升級）。
func canLinkDiscord(kind principal.Kind) error {
	if kind != principal.KindMember {
		return apperr.ErrMemberRequired
	}
	return nil
}

// canUnlinkDiscord：只有正式會員可解除綁定，且帳號仍須保留可用的快速登入方式（PIN 與至少一個未停用且有代碼的角色）。
func canUnlinkDiscord(kind principal.Kind, hasPIN bool, usableQuickLoginChars int) error {
	if kind != principal.KindMember {
		return apperr.ErrMemberRequired
	}
	if !hasPIN || usableQuickLoginChars == 0 {
		return ErrLastLoginMethod
	}
	return nil
}

// canConfirmAccountMerge：只有正式會員可以確認帳號合併。
func canConfirmAccountMerge(kind principal.Kind) error {
	if kind != principal.KindMember {
		return apperr.ErrMemberRequired
	}
	return nil
}

// canMergeAccounts：合併雙方都必須是未合併的正式會員帳號。
func canMergeAccounts(sourceKind, targetKind principal.Kind, sourceMerged, targetMerged bool) error {
	if sourceKind != principal.KindMember || targetKind != principal.KindMember || sourceMerged || targetMerged {
		return ErrMergeTokenInvalid
	}
	return nil
}

// canUseDevSessions：開發用免 PIN 登入僅在明確允許的本機環境啟用。
func canUseDevSessions(allowed bool) error {
	if !allowed {
		return apperr.ErrRouteNotFound
	}
	return nil
}

func canUseCurrentCharacter(accountInactive, hasCurrentCharacter bool) error {
	if err := canUseSession(accountInactive); err != nil {
		return err
	}
	if !hasCurrentCharacter {
		return ErrCurrentCharacterRequired
	}
	return nil
}

func canUseSession(accountInactive bool) error {
	if accountInactive {
		return apperr.ErrSessionRequired
	}
	return nil
}
