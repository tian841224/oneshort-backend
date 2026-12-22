// 用途：party 模組的 HTTP 路由、請求綁定與回應轉換（建立、詳情、列表、密碼驗證）。
// handler 只做綁定、呼叫模組方法與轉換輸出；列舉值在這裡以領域的 Parse* 轉型，業務規則在 domain 與用例。

package party

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// 回應改以 player_code 顯示角色，寫入路由不能重放缺少該欄位的舊回應。
const partyReplayVersion = "player-code-v1"

// Routes 回傳 party 模組的 HTTP 路由，由組裝根掛在 /api/v3 下。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodGet, Path: "/me/party-history", Access: httpx.AccessSession, Handler: m.handlePartyHistory, Query: partyHistoryQuery{}, Response: HistoryList{}},
		{Method: http.MethodPut, Path: "/parties/:partyId/visitors/me", Access: httpx.AccessSession, Handler: m.handleEnterQuickParty, URI: partyURI{}, Request: visitRequest{}, Response: httpx.NoContent{}},
		{Method: http.MethodDelete, Path: "/parties/:partyId/visitors/me", Access: httpx.AccessSession, Handler: m.handleLeaveVisit, URI: partyURI{}, Response: httpx.NoContent{}},
		{Method: http.MethodPost, Path: "/parties/:partyId/members", Access: httpx.AccessSession, Handler: m.handleJoinParty, URI: partyURI{}, Request: joinRequest{}, Response: httpx.NoContent{}},
		{Method: http.MethodDelete, Path: "/parties/:partyId/members/me", Access: httpx.AccessSession, Handler: m.handleLeaveParty, URI: partyURI{}, Query: leavePartyQuery{}, Response: httpx.NoContent{}},
		{Method: http.MethodDelete, Path: "/parties/:partyId/members/:memberId", Access: httpx.AccessSession, Handler: m.handleKickMember, URI: kickMemberURI{}, Response: httpx.NoContent{}},
		{Method: http.MethodPost, Path: "/parties/:partyId/slots", Access: httpx.AccessSession, Handler: m.handleAddSlot, AuthorizeReplay: m.handleAuthorizeManagementReplay, URI: partyURI{}, Request: slotEditRequest{}, Response: slotResponse{}, Status: http.StatusCreated, ReplayVersion: partyReplayVersion},
		{Method: http.MethodPatch, Path: "/parties/:partyId/slots/:slotId", Access: httpx.AccessSession, Handler: m.handleUpdateSlot, AuthorizeReplay: m.handleAuthorizeManagementReplay, URI: slotURI{}, Request: slotEditRequest{}, Response: slotResponse{}, ReplayVersion: partyReplayVersion},
		{Method: http.MethodDelete, Path: "/parties/:partyId/slots/:slotId", Access: httpx.AccessSession, Handler: m.handleDeleteSlot, URI: slotURI{}, Response: httpx.NoContent{}},
		{Method: http.MethodPatch, Path: "/parties/:partyId", Access: httpx.AccessSession, Handler: m.handleUpdateParty, AuthorizeReplay: m.handleAuthorizeManagementReplay, URI: partyURI{}, Request: updatePartyRequest{}, Response: detailResponse{}, ReplayVersion: partyReplayVersion},
		{Method: http.MethodPut, Path: "/parties/:partyId", Access: httpx.AccessSession, Handler: m.handleReplaceParty, AuthorizeReplay: m.handleAuthorizeManagementReplay, URI: partyURI{}, Request: replacePartyRequest{}, Response: detailResponse{}, ReplayVersion: partyReplayVersion},
		{Method: http.MethodDelete, Path: "/parties/:partyId", Access: httpx.AccessSession, Handler: m.handleCloseParty, URI: partyURI{}, Response: httpx.NoContent{}},
		{Method: http.MethodPost, Path: "/parties/:partyId/liveness", Access: httpx.AccessSession, Handler: m.handleConfirmLiveness, URI: partyURI{}, Request: httpx.NoBody{}, Response: httpx.NoContent{}},
		{Method: http.MethodGet, Path: "/parties", Access: httpx.AccessPublic, Handler: m.handleListParties, Query: listPartiesQuery{}, Response: page.Page[summaryResponse]{}},
		{Method: http.MethodPost, Path: "/parties/quick-join", Access: httpx.AccessSession, Handler: m.handleQuickJoin, Request: lobbyFilters{}, Response: QuickJoinResult{}},
		{Method: http.MethodGet, Path: "/me/applications", Access: httpx.AccessSession, Handler: m.handleListMyApplications, Query: listMyApplicationsQuery{}, Response: page.Page[myApplicationResponse]{}},
		{Method: http.MethodGet, Path: "/activity/recent", Access: httpx.AccessPublic, Handler: m.handleRecentActivity, Response: page.Page[summaryResponse]{}},
		{Method: http.MethodPost, Path: "/parties", Access: httpx.AccessSession, Handler: m.handleCreateParty, Request: createPartyRequest{}, Response: detailResponse{}, Status: http.StatusCreated, ReplayVersion: partyReplayVersion},
		{Method: http.MethodGet, Path: "/parties/:partyId", Access: httpx.AccessPublic, Handler: m.handleGetParty, URI: partyURI{}, Response: detailResponse{}},
		{Method: http.MethodPost, Path: "/parties/:partyId/password-checks", Access: httpx.AccessSession, Handler: m.handleVerifyPassword, URI: partyURI{}, Request: verifyPasswordRequest{}, Response: httpx.NoContent{}},
		{Method: http.MethodGet, Path: "/parties/:partyId/applications", Access: httpx.AccessSession, Handler: m.handleListApplications, URI: partyURI{}, Query: listApplicationsQuery{}, Response: page.Page[pendingApplicationResponse]{}},
		{Method: http.MethodPost, Path: "/parties/:partyId/applications", Access: httpx.AccessSession, Handler: m.handleApply, URI: partyURI{}, Request: applyRequest{}, Response: applicationResponse{}, Status: http.StatusCreated},
		{Method: http.MethodPatch, Path: "/parties/:partyId/applications/:applicationId", Access: httpx.AccessSession, Handler: m.handleReviewApplication, URI: applicationURI{}, Request: reviewRequest{}, Response: applicationResponse{}},
		{Method: http.MethodDelete, Path: "/parties/:partyId/applications/:applicationId", Access: httpx.AccessSession, Handler: m.handleCancelApplication, URI: applicationURI{}, Response: httpx.NoContent{}},
	}
}

type partyURI struct {
	PartyID string `uri:"partyId" binding:"required,uuid"`
}

type slotRequest struct {
	JobClassIDs []int16 `json:"job_class_ids" contract:"maxItems=64" doc:"可入席的職業，角色符合其中任一個即可；只比對職業 ID 完全相同，不依轉職線（例如只列主教時，祭司不符合）。空陣列代表不限職業。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。去除重複後計算數量；只有一般隊伍會檢查，快速隊伍會忽略並清除。"`
	MinLevel    *int16  `json:"min_level" contract:"minimum=1,maximum=200" doc:"角色等級大於或等於這個值才能入席（含邊界）；null 代表不限下限。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。只有一般隊伍會檢查，且不能高於最高等級。"`
	MaxLevel    *int16  `json:"max_level" contract:"minimum=1,maximum=200" doc:"角色等級小於或等於這個值才能入席（含邊界）；null 代表不限上限。只在申請、加入或換到其他席位時檢查；隊長席位與隊長放入自己的角色不受此限。只有一般隊伍會檢查，且不能低於最低等級。"`
	IsRequired  bool    `json:"is_required"`
	IsOpen      *bool   `json:"is_open"`
	Note        string  `json:"note" contract:"maxLength=500" doc:"席位備註，所有隊伍種類都檢查字數。"`
	// CharacterID 只用於建立隊伍：隊長放進此席的自己的其他角色。
	CharacterID *string `json:"character_id" binding:"omitempty,uuid"`
}

type createPartyRequest struct {
	LeaderCharacterID string        `json:"leader_character_id" binding:"required,uuid"`
	Kind              domain.Kind   `json:"kind" binding:"required"`
	Scope             domain.Scope  `json:"scope" binding:"required"`
	GuildID           *string       `json:"guild_id" binding:"omitempty,uuid"`
	Type              domain.Type   `json:"type" binding:"required"`
	TargetRaidID      *string       `json:"target_raid_id" binding:"omitempty,uuid"`
	TargetMapID       *int32        `json:"target_map_id"`
	TargetCustomName  *string       `json:"target_custom_name" contract:"minLength=1,maxLength=64" doc:"自訂目標名稱，以原始輸入計算字數，去掉前後空白後不能是空的；只在類型為 BOSS 或 GROUP 時使用，並與 target_raid_id 二擇一，TRAINING 必須為 null。"`
	Title             string        `json:"title" contract:"minLength=1,maxLength=64" doc:"標題，以原始輸入計算字數，去掉前後空白後不能是空的。"`
	Note              string        `json:"note" contract:"maxLength=500"`
	Channel           *string       `json:"channel" contract:"pattern=^[0-9]{1,4}$"`
	ScheduledAt       *time.Time    `json:"scheduled_at"`
	RequiresPassword  bool          `json:"requires_password"`
	Password          string        `json:"password" contract:"maxLength=20" doc:"requires_password 為 true 時必須為 1 至 20 字，否則必須是空字串。"`
	RequiresApproval  bool          `json:"requires_approval"`
	AllowUnlinked     *bool         `json:"allow_unlinked"`
	Slots             []slotRequest `json:"slots" binding:"dive" contract:"minItems=1,maxItems=6"`
}

type listPartiesQuery struct {
	Limit   *int    `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor  *string `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
	Mine    bool    `form:"mine"`
	GuildID *string `form:"guild_id" binding:"omitempty,uuid"`
	lobbyFilters
}

// timeScope 是列表的時間範圍篩選。
type timeScope string

// timeScopeNow 只列出現在可以參加的隊伍：即時隊伍，以及已開始且未結束的預約。
const timeScopeNow timeScope = "now"

type lobbyFilters struct {
	Status     *domain.Status `form:"status" json:"status"`
	Kind       *domain.Kind   `form:"kind" json:"kind"`
	Type       *domain.Type   `form:"type" json:"type"`
	TimeScope  *timeScope     `form:"time_scope" json:"time_scope"`
	Target     *string        `form:"target" json:"target" contract:"maxLength=64" doc:"依目標名稱完全比對。伺服器去掉前後空白後計算長度，不能含 NUL；只有空白時視為沒有篩選目標。"`
	JobClassID *int16         `form:"job_class_id" json:"job_class_id" contract:"minimum=0" doc:"必須是存在的職業。只列出有空位接受這個職業的隊伍。"`
	Level      *int16         `form:"level" json:"level" contract:"minimum=1,maximum=200" doc:"只列出有空位接受這個等級的隊伍。"`
}

type verifyPasswordRequest struct {
	Password string `json:"password" binding:"required,max=20"`
}

// handleCreateParty 處理 POST /parties。
func (m *Module) handleCreateParty(c *gin.Context) error {
	var req createPartyRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	in, err := req.toInput()
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	d, err := m.CreateParty(ctx, principal.From(ctx), in)
	if err != nil {
		return err
	}
	// 帶 Idempotency-Key 的回應會原文存進資料庫 24 小時，建立回應不帶明文密碼；隊長用 GET 詳情查看。
	d.Password = nil
	c.JSON(http.StatusCreated, toDetailResponse(d))
	return nil
}

func (r createPartyRequest) toInput() (CreateInput, error) {
	kind, err := domain.ParseKind(string(r.Kind))
	if err != nil {
		return CreateInput{}, err
	}
	scope, err := domain.ParseScope(string(r.Scope))
	if err != nil {
		return CreateInput{}, err
	}
	typ, err := domain.ParseType(string(r.Type))
	if err != nil {
		return CreateInput{}, err
	}
	in := CreateInput{
		LeaderCharacterID: uuid.MustParse(r.LeaderCharacterID), // binding 已驗證格式
		Kind:              kind, Scope: scope, Type: typ,
		TargetMapID: r.TargetMapID, TargetCustomName: r.TargetCustomName,
		Title: r.Title, Note: r.Note, Channel: r.Channel, ScheduledAt: r.ScheduledAt,
		RequiresPassword: r.RequiresPassword, Password: r.Password, RequiresApproval: r.RequiresApproval,
		AllowUnlinked: r.AllowUnlinked == nil || *r.AllowUnlinked, // 未指定時預設允許
		Slots:         make([]domain.SlotInput, len(r.Slots)),
	}
	if r.GuildID != nil {
		id := uuid.MustParse(*r.GuildID)
		in.GuildID = &id
	}
	if r.TargetRaidID != nil {
		id := uuid.MustParse(*r.TargetRaidID)
		in.TargetRaidID = &id
	}
	for i, s := range r.Slots {
		in.Slots[i] = domain.SlotInput{JobClassIDs: s.JobClassIDs, MinLevel: s.MinLevel, MaxLevel: s.MaxLevel, IsRequired: s.IsRequired, IsOpen: s.IsOpen, Note: s.Note}
		if s.CharacterID != nil {
			id, err := uuid.Parse(*s.CharacterID)
			if err != nil {
				return CreateInput{}, domain.ErrInvalid.WithFields(apperr.FieldError{
					Field: fmt.Sprintf("slots[%d].character_id", i), Code: domain.ErrInvalid.Code, Message: "請提供有效的角色",
				})
			}
			in.Slots[i].CharacterID = &id
		}
	}
	return in, nil
}

func (m *Module) handleAuthorizeManagementReplay(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	return m.authorizeManagementReplay(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID))
}

// handleGetParty 處理 GET /parties/:partyId。
func (m *Module) handleGetParty(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	d, err := m.GetParty(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, toDetailResponse(d))
	return nil
}

// handleListParties 處理 GET /parties。
func (m *Module) handleListParties(c *gin.Context) error {
	var q listPartiesQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[ListCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	f, err := q.toFilter()
	if err != nil {
		return err
	}
	f.Mine = q.Mine
	if q.GuildID != nil {
		id := uuid.MustParse(*q.GuildID)
		f.GuildID = &id
	}
	ctx := c.Request.Context()
	res, err := m.ListParties(ctx, principal.From(ctx), f, req)
	if err != nil {
		return err
	}
	items := make([]summaryResponse, len(res.Items))
	for i, s := range res.Items {
		items[i] = toSummaryResponse(s)
	}
	c.JSON(http.StatusOK, page.Page[summaryResponse]{Items: items, NextCursor: res.NextCursor})
	return nil
}

func (m *Module) handleQuickJoin(c *gin.Context) error {
	var req *lobbyFilters
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	f, err := req.toFilter()
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	out, err := m.QuickJoin(ctx, principal.From(ctx), f)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, out)
	return nil
}

func (q lobbyFilters) toFilter() (ListFilter, error) {
	f := ListFilter{JobClassID: q.JobClassID, Level: q.Level}
	if q.Status != nil {
		// 狀態篩選不分大小寫、忽略前後空白。
		s, err := domain.ParseStatus(strings.ToUpper(strings.TrimSpace(string(*q.Status))))
		if err != nil {
			return ListFilter{}, queryFieldError("status")
		}
		f.Status = &s
	}
	if q.Kind != nil {
		k, err := domain.ParseKind(string(*q.Kind))
		if err != nil {
			return ListFilter{}, queryFieldError("kind")
		}
		f.Kind = &k
	}
	if q.Type != nil {
		t, err := domain.ParseType(string(*q.Type))
		if err != nil {
			return ListFilter{}, queryFieldError("type")
		}
		f.Type = &t
	}
	if q.TimeScope != nil {
		if *q.TimeScope != timeScopeNow {
			return ListFilter{}, queryFieldError("time_scope")
		}
		f.NowOnly = true
	}
	// 只有空白的目標視為沒有篩選目標。
	if q.Target != nil {
		if name := strings.TrimSpace(*q.Target); name != "" {
			f.TargetName = &name
		}
	}
	return f, nil
}

// queryFieldError 回報 query 參數的值不合法（query 參數錯誤統一回 REQUEST_VALIDATION_FAILED）。
func queryFieldError(field string) error {
	return apperr.ErrValidation.WithFields(apperr.FieldError{
		Field: field, Code: apperr.CodeRequestValidationFailed, Message: "篩選值不正確",
	})
}

// handleVerifyPassword 處理 POST /parties/:partyId/password-checks。
func (m *Module) handleVerifyPassword(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req verifyPasswordRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.VerifyPassword(ctx, principal.From(ctx), VerifyPasswordInput{
		PartyID:  uuid.MustParse(uri.PartyID),
		Password: req.Password,
		ClientIP: httpx.ClientKey(httpx.ClientIP(c.Request, m.proxyHops)),
	}); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

type visitRequest struct {
	CharacterID string `json:"character_id" binding:"required,uuid"`
	Password    string `json:"password" binding:"max=20"`
}

type joinRequest struct {
	CharacterID string  `json:"character_id" binding:"required,uuid"`
	SlotID      *string `json:"slot_id" binding:"omitnil,uuid"`
	Password    string  `json:"password" binding:"max=20"`
}

// handleLeaveVisit 處理 DELETE /parties/:partyId/visitors/me。
func (m *Module) handleLeaveVisit(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.LeaveVisit(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

// handleEnterQuickParty 處理 PUT /parties/:partyId/visitors/me。
func (m *Module) handleEnterQuickParty(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req visitRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.EnterQuickParty(ctx, principal.From(ctx), JoinInput{
		PartyID:     uuid.MustParse(uri.PartyID),
		CharacterID: uuid.MustParse(req.CharacterID),
		Password:    req.Password,
		ClientIP:    httpx.ClientKey(httpx.ClientIP(c.Request, m.proxyHops)),
	}); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

// handleJoinParty 處理 POST /parties/:partyId/members。
func (m *Module) handleJoinParty(c *gin.Context) error {
	var uri partyURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req joinRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	in := JoinInput{
		PartyID:     uuid.MustParse(uri.PartyID),
		CharacterID: uuid.MustParse(req.CharacterID),
		Password:    req.Password,
		ClientIP:    httpx.ClientKey(httpx.ClientIP(c.Request, m.proxyHops)),
	}
	if req.SlotID != nil {
		id := uuid.MustParse(*req.SlotID)
		in.SlotID = &id
	}
	ctx := c.Request.Context()
	if err := m.JoinParty(ctx, principal.From(ctx), in); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}
