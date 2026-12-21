// 用途：identity 的唯讀查詢。GetMe 給 `GET /me` 使用，從資料庫即時讀取（不經 session 快取），
// 讓角色、登入方式與期限的變更立即反映；GetQuickLoginStatus 查詢角色代碼的快速登入狀態；
// ListMyCharacters 列出目前帳號的全部角色，CountMembers 統計正式會員人數，私訊依帳號或角色查詢資格；
// CharacterAvatar 讀取並重新檢查角色頭像，供公開的顯示路由使用。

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
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// CountMembers 排除訪客、合併來源及系統作者，保留無角色、已封禁及網站管理員的正式會員。
func (m *Module) CountMembers(ctx context.Context, q db.Querier) (int64, error) {
	count, err := sqlcgen.New(q).CountMembers(ctx, uuid.MustParse(TelegramAdminID))
	if err != nil {
		return 0, fmt.Errorf("identity.CountMembers: 統計會員人數失敗: %w", err)
	}
	return count, nil
}

// FindDirectPeer 取得可開始私訊的啟用角色所屬帳號。寫入時須在鎖住雙方帳號後重查。
func (m *Module) FindDirectPeer(ctx context.Context, q db.Querier, characterID uuid.UUID) (uuid.UUID, bool, error) {
	return findDirectAccount(ctx, q, sqlcgen.FindDirectAccountParams{CharacterID: &characterID, Now: m.clock.Now()})
}

// HasDirectCharacter 確認既有私訊的帳號仍可收送，允許開聊時的角色已停用。
func (m *Module) HasDirectCharacter(ctx context.Context, q db.Querier, accountID uuid.UUID) (bool, error) {
	_, found, err := findDirectAccount(ctx, q, sqlcgen.FindDirectAccountParams{AccountID: &accountID, Now: m.clock.Now()})
	return found, err
}

func findDirectAccount(ctx context.Context, q db.Querier, params sqlcgen.FindDirectAccountParams) (uuid.UUID, bool, error) {
	id, err := sqlcgen.New(q).FindDirectAccount(ctx, params)
	if db.IsNoRows(err) {
		return uuid.Nil, false, nil
	}
	if err != nil {
		return uuid.Nil, false, fmt.Errorf("identity: 查詢私訊帳號資格失敗: %w", err)
	}
	return id, true, nil
}

// Me 是呼叫者自己的帳號、目前角色、登入方式與 session 期限。
type Me struct {
	AccountID uuid.UUID
	Kind      principal.Kind
	IsAdmin   bool
	// Character 是 session 的目前角色；沒有時為 nil。
	Character  *MeCharacter
	HasPIN     bool
	HasDiscord bool
	ExpiresAt  time.Time
	// AbsoluteExpiresAt 是會員 session 的絕對上限；訪客為 nil。
	AbsoluteExpiresAt *time.Time
}

// MeCharacter 是目前角色。Code 只有會員角色有；UpdatedAt 讓前端判斷頭像等顯示資料是否已變更。
type MeCharacter struct {
	ID         uuid.UUID
	Code       *string
	PlayerCode *string
	Name       string
	JobClassID int16
	Level      int16
	UpdatedAt  time.Time
}

// GetMe 讀取 p 的 session 資料。session 在讀取時已撤銷或過期，回 ErrSessionRequired。
func (m *Module) GetMe(ctx context.Context, p principal.Principal) (Me, error) {
	if !p.HasSession() {
		return Me{}, apperr.ErrSessionRequired
	}
	row, err := sqlcgen.New(m.pool).FindMe(ctx, sqlcgen.FindMeParams{SessionID: p.SessionID, Now: m.clock.Now()})
	if db.IsNoRows(err) {
		m.ForgetSession(p.SessionID)
		return Me{}, apperr.ErrSessionRequired
	}
	if err != nil {
		return Me{}, fmt.Errorf("identity.GetMe: 查詢個人資料失敗: %w", err)
	}
	me := Me{
		AccountID:         row.AccountID,
		Kind:              principal.Kind(row.Kind),
		IsAdmin:           row.IsAdmin,
		HasPIN:            row.HasPin,
		HasDiscord:        row.HasDiscord,
		ExpiresAt:         row.ExpiresAt,
		AbsoluteExpiresAt: row.AbsoluteExpiresAt,
	}
	if row.CharacterID != nil {
		me.Character = &MeCharacter{
			ID:         *row.CharacterID,
			Code:       row.CharacterCode,
			PlayerCode: row.PlayerCode,
			Name:       *row.CharacterName,
			JobClassID: *row.CharacterJobClassID,
			Level:      *row.CharacterLevel,
			UpdatedAt:  *row.CharacterUpdatedAt,
		}
	}
	return me, nil
}

// QuickLoginStatusResult 是角色代碼的快速登入狀態查詢結果。
type QuickLoginStatusResult struct {
	Code   string
	Status QuickLoginStatus
}

// GetQuickLoginStatus 正規化 rawCode 後查詢代碼狀態：
// 未被使用回 AVAILABLE、所屬帳號有設定 PIN 回 REQUIRES_PIN、僅綁定 Discord 回 DISCORD_ONLY。
// 不揭露該角色是否已被軟刪除。
func (m *Module) GetQuickLoginStatus(ctx context.Context, rawCode string) (QuickLoginStatusResult, error) {
	code, err := NormalizeCode(rawCode)
	if err != nil {
		return QuickLoginStatusResult{}, err
	}
	hasPIN, err := sqlcgen.New(m.pool).FindQuickLoginStatus(ctx, &code)
	if db.IsNoRows(err) {
		return QuickLoginStatusResult{Code: code, Status: QuickLoginStatusAvailable}, nil
	}
	if err != nil {
		return QuickLoginStatusResult{}, fmt.Errorf("identity.GetQuickLoginStatus: 查詢快速登入狀態失敗: %w", err)
	}
	if hasPIN {
		return QuickLoginStatusResult{Code: code, Status: QuickLoginStatusRequiresPIN}, nil
	}
	return QuickLoginStatusResult{Code: code, Status: QuickLoginStatusDiscordOnly}, nil
}

// Character 是帳號擁有的遊戲角色完整資料。
type Character struct {
	ID         uuid.UUID
	AccountID  uuid.UUID
	Code       *string
	PlayerCode *string
	Name       string
	JobClassID int16
	Level      int16
	IsPrimary  bool
	IsActive   bool
	AvatarURL  *string
	CreatedAt  time.Time
	UpdatedAt  time.Time
	DeletedAt  *time.Time
}

// ListMyCharacters 依建立時間升序回傳目前帳號的全部角色（含已停用角色）。
func (m *Module) ListMyCharacters(ctx context.Context, p principal.Principal) ([]Character, error) {
	if !p.HasSession() {
		return nil, apperr.ErrSessionRequired
	}
	// 訪客升級時沿用帳號與角色。驗證舊 session 和讀取角色必須使用同一份快照。
	var chars []Character
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		current, err := m.GetCurrentPrincipal(ctx, tx, p)
		if err != nil {
			return err
		}
		rows, err := sqlcgen.New(tx).ListCharactersByAccount(ctx, current.AccountID)
		if err != nil {
			return fmt.Errorf("identity.ListMyCharacters: 查詢角色列表失敗: %w", err)
		}
		chars = make([]Character, len(rows))
		for i, r := range rows {
			chars[i] = ownedCharacterFromRow(r)
		}
		return nil
	})
	if err != nil {
		if errors.Is(err, apperr.ErrSessionRequired) {
			m.ForgetSession(p.SessionID)
		}
		return nil, err
	}
	return chars, nil
}

// 冪等重放略過原本的寫入交易。即使本實例漏收撤銷廣播，也須確認仍能查看本人的玩家代碼。
func (m *Module) authorizeCharacterReplay(ctx context.Context, p principal.Principal) error {
	_, err := m.GetCurrentPrincipal(ctx, m.pool, p)
	if errors.Is(err, apperr.ErrSessionRequired) {
		m.ForgetSession(p.SessionID)
	}
	return err
}

// ownedCharacterFromRow 只有本人查詢與管理角色的回應能取得玩家代碼。
func ownedCharacterFromRow(r sqlcgen.IdentityCharacter) Character {
	ch := characterFromRow(r)
	ch.PlayerCode = r.PlayerCode
	return ch
}

func characterFromRow(r sqlcgen.IdentityCharacter) Character {
	return Character{
		ID:         r.ID,
		AccountID:  r.AccountID,
		Code:       r.Code,
		Name:       r.Name,
		JobClassID: r.JobClassID,
		Level:      r.Level,
		IsPrimary:  r.IsPrimary,
		IsActive:   r.DeletedAt == nil,
		AvatarURL:  r.AvatarUrl,
		CreatedAt:  r.CreatedAt,
		UpdatedAt:  r.UpdatedAt,
		DeletedAt:  r.DeletedAt,
	}
}

// CharacterAvatar 讀取未停用角色已儲存的頭像連結並重新檢查內容。沒有設定、角色不存在或已停用、
// 讀取失敗或內容不符時一律回 imagefetch.ErrNotAvailable，讓前端改顯示預設圖。
func (m *Module) CharacterAvatar(ctx context.Context, characterID uuid.UUID) (imagefetch.Image, error) {
	url, err := sqlcgen.New(m.pool).GetActiveCharacterAvatarURL(ctx, characterID)
	if db.IsNoRows(err) || (err == nil && url == nil) {
		return imagefetch.Image{}, imagefetch.ErrNotAvailable
	}
	if err != nil {
		return imagefetch.Image{}, fmt.Errorf("identity.CharacterAvatar: 查詢頭像連結失敗: %w", err)
	}
	img, err := m.images.Fetch(ctx, *url)
	if err != nil {
		m.logger.DebugContext(ctx, "角色頭像讀取失敗",
			slog.String("character_id", characterID.String()), slog.Bool("too_large", errors.Is(err, imagefetch.ErrTooLarge)))
		return imagefetch.Image{}, imagefetch.ErrNotAvailable
	}
	return img, nil
}
