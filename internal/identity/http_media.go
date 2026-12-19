// 用途：回傳圖片原始內容的路由：公開顯示角色頭像（GET /characters/:characterId/avatar）與
// 預覽尚未儲存的圖片連結（POST /media/previews）。圖片都經 imagefetch 讀取並驗證，不轉送來源的任何標頭。

package identity

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
)

type mediaPreviewRequest struct {
	URL *string `json:"url" binding:"required" contract:"maxLength=512" doc:"要預覽的 HTTPS 圖片直連，最多 512 字；伺服器會實際讀取，原始檔不可超過 524,288 位元組，格式須為 PNG、JPEG、GIF 或 WebP。"`
}

// handleCharacterAvatar 處理 GET /characters/:characterId/avatar。
func (m *Module) handleCharacterAvatar(c *gin.Context) error {
	var uri characterURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	characterID, err := parseUUIDParam("characterId", uri.CharacterID)
	if err != nil {
		return err
	}
	img, err := m.CharacterAvatar(c.Request.Context(), characterID)
	if err != nil {
		return err
	}
	httpx.WritePublicImage(c, img.ContentType, img.Data)
	return nil
}

// handleMediaPreview 處理 POST /media/previews：回傳通過驗證的圖片，不加公開快取。
func (m *Module) handleMediaPreview(c *gin.Context) error {
	var req mediaPreviewRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	img, err := m.images.Fetch(c.Request.Context(), *req.URL)
	if errors.Is(err, imagefetch.ErrTooLarge) {
		return imagefetch.ErrTooLarge
	}
	if err != nil {
		return imagefetch.ErrUnreadable
	}
	writeImage(c, img)
	return nil
}

func writeImage(c *gin.Context, img imagefetch.Image) {
	c.Header("X-Content-Type-Options", "nosniff")
	c.Data(http.StatusOK, img.ContentType, img.Data)
}
