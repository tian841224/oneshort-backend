// 用途：處理個人參與歷史的 HTTP 分頁查詢。

package party

import (
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type partyHistoryQuery struct {
	Limit  *int    `form:"limit"`
	Cursor *string `form:"cursor"`
}

func (m *Module) handlePartyHistory(c *gin.Context) error {
	var q partyHistoryQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[HistoryCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	result, err := m.ListPartyHistory(ctx, principal.From(ctx), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, result)
	return nil
}
