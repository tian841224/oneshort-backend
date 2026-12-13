// 用途：解析隊長解散隊伍的請求。

package party

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (m *Module) handleCloseParty(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.CloseParty(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}
