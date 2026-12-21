// 用途：公開讀取角色自行上傳的圖示。

package identity

import (
	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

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
