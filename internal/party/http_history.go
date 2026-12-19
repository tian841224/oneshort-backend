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
	Limit  *int    `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor *string `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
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
