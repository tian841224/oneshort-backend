// 用途：申請、審核、取消與待審列表的 HTTP 路由、請求綁定與回應轉換。

package party

import (
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type applicationURI struct {
	PartyID       string `uri:"partyId" binding:"required,uuid"`
	ApplicationID string `uri:"applicationId" binding:"required,uuid"`
}

// applyRequest 的 Password 上限須與 domain.MaxPasswordLen 一致（struct tag 不能引用常數）。
type applyRequest struct {
	CharacterID     string  `json:"character_id" binding:"required,uuid"`
	PreferredSlotID *string `json:"preferred_slot_id" binding:"omitempty,uuid"`
	Password        string  `json:"password" binding:"max=20"`
}

type reviewRequest struct {
	Action domain.ReviewAction `json:"action" binding:"required"`
}

type listApplicationsQuery struct {
	Limit  *int    `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor *string `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
}

type applicationResponse struct {
	ID              uuid.UUID         `json:"id"`
	PartyID         uuid.UUID         `json:"party_id"`
	CharacterID     uuid.UUID         `json:"character_id"`
	PreferredSlotID *uuid.UUID        `json:"preferred_slot_id"`
	Status          ApplicationStatus `json:"status"`
	CreatedAt       time.Time         `json:"created_at"`
	DecidedAt       *time.Time        `json:"decided_at"`
}

type pendingApplicationResponse struct {
	ID              uuid.UUID               `json:"id"`
	PreferredSlotID *uuid.UUID              `json:"preferred_slot_id"`
	CreatedAt       time.Time               `json:"created_at"`
	Character       memberCharacterResponse `json:"character"`
}

func toApplicationResponse(a Application) applicationResponse { return applicationResponse(a) }

// handleApply 處理 POST /parties/:partyId/applications。
func (m *Module) handleApply(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req applyRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	in := ApplyInput{
		PartyID:     uuid.MustParse(uri.PartyID),
		CharacterID: uuid.MustParse(req.CharacterID),
		Password:    req.Password,
		ClientIP:    httpx.ClientKey(httpx.ClientIP(c.Request, m.proxyHops)),
	}
	if req.PreferredSlotID != nil {
		id := uuid.MustParse(*req.PreferredSlotID)
		in.PreferredSlotID = &id
	}
	ctx := c.Request.Context()
	a, err := m.Apply(ctx, principal.From(ctx), in)
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, toApplicationResponse(a))
	return nil
}

// handleReviewApplication 處理 PATCH /parties/:partyId/applications/:applicationId。
func (m *Module) handleReviewApplication(c *gin.Context) error {
	var uri applicationURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req reviewRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	action, err := domain.ParseReviewAction(string(req.Action))
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	a, err := m.ReviewApplication(ctx, principal.From(ctx), ReviewInput{
		PartyID: uuid.MustParse(uri.PartyID), ApplicationID: uuid.MustParse(uri.ApplicationID), Action: action,
	})
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, toApplicationResponse(a))
	return nil
}

// handleCancelApplication 處理 DELETE /parties/:partyId/applications/:applicationId。
func (m *Module) handleCancelApplication(c *gin.Context) error {
	var uri applicationURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.CancelApplication(ctx, principal.From(ctx), CancelApplicationInput{
		PartyID: uuid.MustParse(uri.PartyID), ApplicationID: uuid.MustParse(uri.ApplicationID),
	}); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

// handleListApplications 處理 GET /parties/:partyId/applications。
func (m *Module) handleListApplications(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var q listApplicationsQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[ListCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.ListApplications(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID), req)
	if err != nil {
		return err
	}
	items := make([]pendingApplicationResponse, len(res.Items))
	for i, a := range res.Items {
		items[i] = pendingApplicationResponse{
			ID: a.ID, PreferredSlotID: a.PreferredSlotID, CreatedAt: a.CreatedAt,
			Character: memberCharacterResponse{ID: a.Character.ID, PlayerCode: a.Character.PlayerCode, Name: a.Character.Name, JobClassID: a.Character.JobClassID, Level: a.Character.Level},
		}
	}
	c.JSON(http.StatusOK, page.Page[pendingApplicationResponse]{Items: items, NextCursor: res.NextCursor})
	return nil
}
