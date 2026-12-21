// 用途：角色管理（/me/characters）、切換目前角色（PATCH /me/session）與設定 PIN（PUT /me/pin）的
// HTTP handler 與請求／回應結構。

package identity

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

type characterURI struct {
	CharacterID string `uri:"characterId" binding:"required,uuid"`
}

type createCharacterRequest struct {
	PlayerCode *string `json:"player_code" binding:"required" contract:"minLength=6,maxLength=8,pattern=^[A-Za-z0-9]{6,8}$" doc:"遊戲中的玩家代碼。去除頭尾空白後須為 6 到 8 碼半形英數字，統一大寫，全站唯一，不能用來登入。"`
	Code       *string `json:"code" binding:"required" contract:"minLength=1,maxLength=8" doc:"伺服器去掉前後空白後必須是 1 到 8 個半形英數字，小寫字母會轉成大寫。"`
	Name       *string `json:"name" binding:"required" contract:"minLength=1,maxLength=20" doc:"名稱長度以原始輸入的字元數計算，上限 20 字；去掉前後空白後不能是空的，儲存的是去掉前後空白後的值。"`
	JobClassID *int16  `json:"job_class_id" binding:"required" contract:"minimum=0" doc:"必須是存在的職業。"`
	Level      *int    `json:"level" binding:"required" contract:"minimum=1,maximum=200"`
	AvatarURL  *string `json:"avatar_url" contract:"maxLength=512" doc:"選填。可公開讀取的 HTTPS 圖片直連，最多 512 字；伺服器儲存前會實際讀取，原始檔不可超過 524,288 位元組，格式須為 PNG、JPEG、GIF 或 WebP。讀取前扣 media_preview 額度（依 IP、與 POST /media/previews 共用，不足回 429）。"`
}

type updateCharacterRequest struct {
	PlayerCode opt.Optional[string] `json:"player_code" contract:"nonnull,minLength=6,maxLength=8,pattern=^[A-Za-z0-9]{6,8}$" doc:"限會員。去除頭尾空白後須為 6 到 8 碼半形英數字，統一大寫。修改後立即釋放舊碼，不可清空。編輯或重新啟用無碼角色時必填。"`
	Name       opt.Optional[string] `json:"name" contract:"nonnull,minLength=1,maxLength=20" doc:"有傳時才檢查。名稱長度以原始輸入的字元數計算，上限 20 字；去掉前後空白後不能是空的，儲存的是去掉前後空白後的值。"`
	Code       opt.Optional[string] `json:"code" contract:"nonnull,minLength=1,maxLength=8" doc:"有傳時才檢查。伺服器去掉前後空白後必須是 1 到 8 個半形英數字，小寫字母會轉成大寫。"`
	JobClassID opt.Optional[int16]  `json:"job_class_id" contract:"nonnull,minimum=0" doc:"有傳時才檢查。必須是存在的職業。"`
	Level      opt.Optional[int]    `json:"level" contract:"nonnull,minimum=1,maximum=200"`
	IsActive   opt.Optional[bool]   `json:"is_active" contract:"nonnull"`
	AvatarURL  opt.Optional[string] `json:"avatar_url" contract:"maxLength=512" doc:"可公開讀取的 HTTPS 圖片直連，最多 512 字；與已儲存的值不同時，伺服器儲存前會實際讀取，原始檔不可超過 524,288 位元組，格式須為 PNG、JPEG、GIF 或 WebP。讀取前扣 media_preview 額度（依 IP、與 POST /media/previews 共用，不足回 429）。與已儲存的值相同時不讀取也不扣額度。傳 null 清除。"`
}

type updateSessionRequest struct {
	CurrentCharacterID string `json:"current_character_id" binding:"required,uuid"`
}

type updatePINRequest struct {
	PIN        *string `json:"pin" binding:"required" contract:"pattern=^[0-9]{4,6}$" doc:"新的 PIN，4 到 6 位半形數字，不去除空白。"`
	CurrentPIN *string `json:"current_pin" contract:"pattern=^[0-9]{4,6}$" doc:"目前的 PIN。帳號已設定 PIN 時必填，第一次設定時不需要。錯誤次數與快速登入共用節流。"`
}

type characterResponse struct {
	PlayerCode *string   `json:"player_code" doc:"僅本人可查看的遊戲玩家代碼，未填或已釋放時為 null。"`
	ID         uuid.UUID `json:"id"`
	Code       *string   `json:"code"`
	Name       string    `json:"name"`
	JobClassID int16     `json:"job_class_id"`
	Level      int16     `json:"level"`
	IsPrimary  bool      `json:"is_primary"`
	IsActive   bool      `json:"is_active"`
	AvatarURL  *string   `json:"avatar_url" doc:"已儲存的頭像連結，沒有設定時為 null。畫面顯示請使用 GET /characters/{characterId}/avatar。"`
	CreatedAt  time.Time `json:"created_at"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type characterList struct {
	Items      []characterResponse `json:"items"`
	NextCursor *string             `json:"next_cursor"`
}

type updateSessionResponse struct {
	Character characterResponse `json:"character"`
}

// handleListCharacters 處理 GET /me/characters。
func (m *Module) handleListCharacters(c *gin.Context) error {
	ctx := c.Request.Context()
	chars, err := m.ListMyCharacters(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	items := make([]characterResponse, len(chars))
	for i, ch := range chars {
		items[i] = toCharacterResponse(ch)
	}
	c.JSON(http.StatusOK, characterList{Items: items})
	return nil
}

func (m *Module) handleCharacterReplay(c *gin.Context) error {
	ctx := c.Request.Context()
	return m.authorizeCharacterReplay(ctx, principal.From(ctx))
}

// handleCreateCharacter 處理 POST /me/characters。
func (m *Module) handleCreateCharacter(c *gin.Context) error {
	var req createCharacterRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	ch, err := m.CreateCharacter(ctx, principal.From(ctx), CreateCharacterInput{
		Code:       *req.Code,
		PlayerCode: *req.PlayerCode,
		Name:       *req.Name,
		JobClassID: *req.JobClassID,
		Level:      *req.Level,
		AvatarURL:  req.AvatarURL,

		ImageQuotaSubject: httpx.RateLimitSubject(c.Request, ratelimit.MediaPreview, m.trustedProxyHops),
	})
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, toCharacterResponse(ch))
	return nil
}

// handleUpdateCharacter 處理 PATCH /me/characters/:characterId。
func (m *Module) handleUpdateCharacter(c *gin.Context) error {
	var uri characterURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	characterID, err := parseUUIDParam("characterId", uri.CharacterID)
	if err != nil {
		return err
	}
	var req updateCharacterRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	ch, err := m.UpdateCharacter(ctx, principal.From(ctx), UpdateCharacterInput{
		CharacterID: characterID,
		Name:        req.Name,
		Code:        req.Code,
		PlayerCode:  req.PlayerCode,
		JobClassID:  req.JobClassID,
		Level:       req.Level,
		IsActive:    req.IsActive,
		AvatarURL:   req.AvatarURL,

		ImageQuotaSubject: httpx.RateLimitSubject(c.Request, ratelimit.MediaPreview, m.trustedProxyHops),
	})
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, toCharacterResponse(ch))
	return nil
}

// handleDeleteCharacter 處理 DELETE /me/characters/:characterId。
func (m *Module) handleDeleteCharacter(c *gin.Context) error {
	var uri characterURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	characterID, err := parseUUIDParam("characterId", uri.CharacterID)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.DeleteCharacter(ctx, principal.From(ctx), characterID); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

// handleSwitchSessionCharacter 處理 PATCH /me/session：切換目前使用角色並同步設為主角色，不換發 session cookie。
func (m *Module) handleSwitchSessionCharacter(c *gin.Context) error {
	var req updateSessionRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	characterID, err := parseUUIDParam("current_character_id", req.CurrentCharacterID)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	ch, err := m.SwitchSessionCharacter(ctx, principal.From(ctx), characterID)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, updateSessionResponse{Character: toCharacterResponse(ch)})
	return nil
}

// handleUpdatePIN 處理 PUT /me/pin：成功回 204。變更既有 PIN 時帳號所有 session 都已撤銷，清除 cookie 並加上 X-Oneshort-Session；
// 第一次設定保留 session。
func (m *Module) handleUpdatePIN(c *gin.Context) error {
	var req updatePINRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	revoked, err := m.UpdatePIN(ctx, principal.From(ctx), UpdatePINInput{
		PIN:        *req.PIN,
		CurrentPIN: req.CurrentPIN,
		IP:         httpx.ClientIP(c.Request, m.trustedProxyHops),
	})
	if err != nil {
		return err
	}
	if revoked {
		httpx.ClearSessionCookie(c)
		c.Header(httpx.SessionChangedHeader, "changed")
	}
	c.Status(http.StatusNoContent)
	return nil
}

func toCharacterResponse(ch Character) characterResponse {
	return characterResponse{
		ID:         ch.ID,
		Code:       ch.Code,
		PlayerCode: ch.PlayerCode,
		Name:       ch.Name,
		JobClassID: ch.JobClassID,
		Level:      ch.Level,
		IsPrimary:  ch.IsPrimary,
		IsActive:   ch.IsActive,
		AvatarURL:  ch.AvatarURL,
		CreatedAt:  ch.CreatedAt.UTC(),
		UpdatedAt:  ch.UpdatedAt.UTC(),
	}
}

func parseUUIDParam(field, raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, apperr.ErrValidation.WithFields(apperr.FieldError{
			Field:   field,
			Code:    apperr.CodeRequestValidationFailed,
			Message: "必須為有效的 UUID",
		})
	}
	return id, nil
}
