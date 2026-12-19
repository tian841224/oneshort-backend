// 用途：處理我的待審申請與大廳最近活動的 HTTP 查詢，兩者都只顯示隊伍摘要。

package party

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type listMyApplicationsQuery struct {
	PartyID *string `form:"party_id" binding:"omitempty,uuid"`
	Limit   *int    `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor  *string `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
}

type myApplicationResponse struct {
	applicationResponse
	Party summaryResponse `json:"party"`
}

func (m *Module) handleListMyApplications(c *gin.Context) error {
	var q listMyApplicationsQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[ListCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	var partyID *uuid.UUID
	if q.PartyID != nil {
		id := uuid.MustParse(*q.PartyID)
		partyID = &id
	}
	ctx := c.Request.Context()
	res, err := m.ListMyApplications(ctx, principal.From(ctx), partyID, req)
	if err != nil {
		return err
	}
	items := make([]myApplicationResponse, len(res.Items))
	for i, a := range res.Items {
		items[i] = myApplicationResponse{applicationResponse: toApplicationResponse(a.Application), Party: toSummaryResponse(a.Party)}
	}
	c.JSON(http.StatusOK, page.Page[myApplicationResponse]{Items: items, NextCursor: res.NextCursor})
	return nil
}

func (m *Module) handleRecentActivity(c *gin.Context) error {
	ctx := c.Request.Context()
	res, err := m.ListParties(ctx, principal.From(ctx), ListFilter{}, page.Request[ListCursor]{Limit: 5})
	if err != nil {
		return err
	}
	items := make([]summaryResponse, len(res.Items))
	for i, party := range res.Items {
		items[i] = toSummaryResponse(party)
	}
	c.JSON(http.StatusOK, page.Page[summaryResponse]{Items: items})
	return nil
}
