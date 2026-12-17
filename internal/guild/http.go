// 用途：guild 模組的 HTTP 路由、請求綁定與回應轉換（建立、列表、詳情、更新、解散）。
// handler 只做格式綁定、在邊界將業務列舉透過 Parse* 轉型、呼叫模組方法與寫出回應，不含業務邏輯。

package guild

import (
	"net/http"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// Routes 回傳 guild 模組的 HTTP 路由，由組裝根掛在 /api/v3 下。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/guilds", Access: httpx.AccessPublic, Handler: m.handleListGuilds,
			Query: listGuildsQuery{}, Response: page.Page[summaryResponse]{},
		},
		{
			Method: http.MethodPost, Path: "/guilds", Access: httpx.AccessMember, Handler: m.handleCreateGuild,
			Request: createGuildRequest{}, Response: detailResponse{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId", Access: httpx.AccessPublic, Handler: m.handleGetGuild,
			URI: guildURI{}, Response: detailResponse{},
		},
		{
			Method: http.MethodPatch, Path: "/guilds/:guildId", Access: httpx.AccessMember, Handler: m.handleUpdateGuild,
			URI: guildURI{}, Request: updateGuildRequest{}, Response: detailResponse{},
		},
		{
			Method: http.MethodDelete, Path: "/guilds/:guildId", Access: httpx.AccessMember, Handler: m.handleDisbandGuild,
			URI: guildURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/me/guilds", Access: httpx.AccessMember, Handler: m.handleListMyGuilds,
			Query: membershipQuery{}, Response: page.Page[myGuildItem]{},
		},
		{
			Method: http.MethodPost, Path: "/guilds/:guildId/join-requests", Access: httpx.AccessMember, Handler: m.handleJoinGuild,
			URI: guildURI{}, Request: joinGuildRequest{}, Response: joinGuildResponse{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/join-requests", Access: httpx.AccessMember, Handler: m.handleListJoinRequests,
			URI: guildURI{}, Query: membershipQuery{}, Response: page.Page[pendingRequestItem]{},
		},
		{
			Method: http.MethodPatch, Path: "/guilds/:guildId/join-requests/:requestId", Access: httpx.AccessMember, Handler: m.handleReviewJoinRequest,
			URI: joinRequestURI{}, Request: reviewJoinRequest{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/members", Access: httpx.AccessMember, Handler: m.handleListGuildMembers,
			URI: guildURI{}, Query: membershipQuery{}, Response: page.Page[memberResponse]{},
		},
		{
			Method: http.MethodPatch, Path: "/guilds/:guildId/members/:accountId", Access: httpx.AccessMember, Handler: m.handleChangeGuildRole,
			URI: memberURI{}, Request: changeGuildRoleRequest{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodDelete, Path: "/guilds/:guildId/members/:accountId", Access: httpx.AccessMember, Handler: m.handleKickGuildMember,
			URI: memberURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodDelete, Path: "/guilds/:guildId/members/me", Access: httpx.AccessMember, Handler: m.handleLeaveGuild,
			URI: guildURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodPost, Path: "/guilds/:guildId/leadership-transfers", Access: httpx.AccessMember, Handler: m.handleTransferLeadership,
			URI: guildURI{}, Request: transferLeadershipRequest{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/announcements", Access: httpx.AccessMember, Handler: m.handleListAnnouncements,
			URI: guildURI{}, Response: page.Page[announcementResponse]{},
		},
		{
			Method: http.MethodPost, Path: "/guilds/:guildId/announcements", Access: httpx.AccessMember, Handler: m.handleCreateAnnouncement,
			URI: guildURI{}, Request: createAnnouncementRequest{}, Response: announcementResponse{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodPatch, Path: "/guilds/:guildId/announcements/:announcementId", Access: httpx.AccessMember, Handler: m.handleUpdateAnnouncement,
			URI: announcementURI{}, Request: updateAnnouncementRequest{}, Response: announcementResponse{},
		},
		{
			Method: http.MethodDelete, Path: "/guilds/:guildId/announcements/:announcementId", Access: httpx.AccessMember, Handler: m.handleDeleteAnnouncement,
			URI: announcementURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/me/calendar", Access: httpx.AccessMember, Handler: m.handleGetCalendar,
			URI: guildURI{}, Response: page.Page[party.GuildScheduleItem]{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/me/preferences", Access: httpx.AccessMember, Handler: m.handleGetMyPreferences,
			URI: guildURI{}, Response: MyPreferencesResult{},
		},
		{
			Method: http.MethodPut, Path: "/guilds/:guildId/me/preferences", Access: httpx.AccessMember, Handler: m.handleReplaceMyPreferences,
			URI: guildURI{}, Request: replacePreferencesRequest{}, Response: MyPreferencesResult{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/boss-configs", Access: httpx.AccessMember, Handler: m.handleListBossConfigs,
			URI: guildURI{}, Response: BossConfigList{},
		},
		{
			Method: http.MethodPut, Path: "/guilds/:guildId/boss-configs", Access: httpx.AccessMember, Handler: m.handleReplaceBossConfigs, AuthorizeReplay: m.handleAuthorizeMatchReplay,
			URI: guildURI{}, Request: replaceBossConfigsRequest{}, Response: BossConfigList{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/match-candidates", Access: httpx.AccessMember, Handler: m.handleListMatchCandidates,
			URI: guildURI{}, Query: listMatchCandidatesQuery{}, Response: MatchCandidatesResult{},
		},
		{
			Method: http.MethodPost, Path: "/guilds/:guildId/match-runs", Access: httpx.AccessMember, Handler: m.handleRunMatch, AuthorizeReplay: m.handleAuthorizeMatchReplay,
			URI: guildURI{}, Request: runMatchRequest{}, Response: MatchResult{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/match-runs", Access: httpx.AccessMember, Handler: m.handleListMatchRuns,
			URI: guildURI{}, Query: listMatchRunsQuery{}, Response: page.Page[MatchHistoryItem]{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/match-runs/current-draft", Access: httpx.AccessMember, Handler: m.handleGetCurrentDraft,
			URI: guildURI{}, Query: getCurrentDraftQuery{}, Response: MatchResult{},
		},
		{
			Method: http.MethodPost, Path: "/guilds/:guildId/match-runs/:runId/generation", Access: httpx.AccessMember, Handler: m.handleGenerateRun, AuthorizeReplay: m.handleAuthorizeMatchReplay,
			URI: generateRunURI{}, Request: generateRunRequest{}, Response: MatchResult{},
		},
	}
}

type guildURI struct {
	GuildID string `uri:"guildId" binding:"required,uuid"`
}

type createGuildRequest struct {
	Name            string `json:"name" binding:"required"`
	DescriptionHTML string `json:"description_html"`
	IconURL         string `json:"icon_url"`
	JoinMode        string `json:"join_mode" binding:"required"`
	Password        string `json:"password"`
	Capacity        *int32 `json:"capacity"`
	MinLevel        int16  `json:"min_level"`
}

type updateGuildRequest struct {
	Name            opt.Optional[string] `json:"name"`
	DescriptionHTML opt.Optional[string] `json:"description_html"`
	IconURL         opt.Optional[string] `json:"icon_url"`
	JoinMode        opt.Optional[string] `json:"join_mode"`
	Password        opt.Optional[string] `json:"password"`
	Capacity        opt.Optional[int32]  `json:"capacity"`
	MinLevel        opt.Optional[int16]  `json:"min_level"`
}

type listGuildsQuery struct {
	Limit    *int    `form:"limit"`
	Cursor   *string `form:"cursor"`
	Q        *string `form:"q"`
	JoinMode *string `form:"join_mode"`
}

type memberResponse struct {
	AccountID   uuid.UUID `json:"account_id"`
	Role        string    `json:"role"`
	DisplayName *string   `json:"display_name"`
	JoinedAt    time.Time `json:"joined_at"`
}

type detailResponse struct {
	ID              uuid.UUID        `json:"id"`
	Name            string           `json:"name"`
	DescriptionHTML *string          `json:"description_html"`
	IconURL         *string          `json:"icon_url"`
	JoinMode        string           `json:"join_mode"`
	Capacity        *int32           `json:"capacity"`
	MinLevel        int16            `json:"min_level"`
	MemberCount     int32            `json:"member_count"`
	CreatedBy       *uuid.UUID       `json:"created_by"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
	Officers        []memberResponse `json:"officers"`
	MyRole          *string          `json:"my_role"`
}

type summaryResponse struct {
	ID              uuid.UUID `json:"id"`
	Name            string    `json:"name"`
	DescriptionHTML *string   `json:"description_html"`
	IconURL         *string   `json:"icon_url"`
	JoinMode        string    `json:"join_mode"`
	Capacity        *int32    `json:"capacity"`
	MinLevel        int16     `json:"min_level"`
	MemberCount     int32     `json:"member_count"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

func (m *Module) handleCreateGuild(c *gin.Context) error {
	var req createGuildRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	jm, err := domain.ParseJoinMode(req.JoinMode)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	d, err := m.CreateGuild(ctx, principal.From(ctx), CreateInput{
		Name:            req.Name,
		DescriptionHTML: req.DescriptionHTML,
		IconURL:         req.IconURL,
		JoinMode:        jm,
		Password:        req.Password,
		Capacity:        req.Capacity,
		MinLevel:        req.MinLevel,
	})
	if err != nil {
		return err
	}
	c.JSON(http.StatusCreated, toDetailResponse(d))
	return nil
}

func (m *Module) handleGetGuild(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	d, err := m.GetGuild(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, toDetailResponse(d))
	return nil
}

func (m *Module) handleListGuilds(c *gin.Context) error {
	var query listGuildsQuery
	if err := httpx.BindQuery(c, &query); err != nil {
		return err
	}
	req, err := page.NewRequest[ListCursor](query.Limit, query.Cursor)
	if err != nil {
		return err
	}
	f, err := query.toFilter()
	if err != nil {
		return err
	}
	res, err := m.ListGuilds(c.Request.Context(), f, req)
	if err != nil {
		return err
	}
	items := make([]summaryResponse, len(res.Items))
	for i, item := range res.Items {
		items[i] = toSummaryResponse(item)
	}
	c.JSON(http.StatusOK, page.Page[summaryResponse]{Items: items, NextCursor: res.NextCursor})
	return nil
}

func (m *Module) handleUpdateGuild(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var req updateGuildRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	jmPatch := opt.Absent[domain.JoinMode]()
	if req.JoinMode.IsNull() {
		jmPatch = opt.Null[domain.JoinMode]()
	} else if raw, ok := req.JoinMode.Value(); ok {
		jm, err := domain.ParseJoinMode(raw)
		if err != nil {
			return err
		}
		jmPatch = opt.Of(jm)
	}

	ctx := c.Request.Context()
	d, err := m.UpdateGuild(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), UpdateInput{
		Name:            req.Name,
		DescriptionHTML: req.DescriptionHTML,
		IconURL:         req.IconURL,
		JoinMode:        jmPatch,
		Password:        req.Password,
		Capacity:        req.Capacity,
		MinLevel:        req.MinLevel,
	})
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, toDetailResponse(d))
	return nil
}

func (m *Module) handleDisbandGuild(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.DisbandGuild(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID)); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

func (q listGuildsQuery) toFilter() (ListFilter, error) {
	f := ListFilter{Query: q.Q}
	if q.JoinMode != nil {
		jm, err := domain.ParseJoinMode(strings.ToUpper(strings.TrimSpace(*q.JoinMode)))
		if err != nil {
			return ListFilter{}, apperr.ErrValidation.WithFields(apperr.FieldError{
				Field: "join_mode", Code: apperr.CodeRequestValidationFailed, Message: "加入方式篩選值不正確",
			})
		}
		f.JoinMode = &jm
	}
	return f, nil
}

func toDetailResponse(d Detail) detailResponse {
	officers := make([]memberResponse, len(d.Officers))
	for i, o := range d.Officers {
		officers[i] = memberResponse{
			AccountID:   o.AccountID,
			Role:        string(o.Role),
			DisplayName: o.DisplayName,
			JoinedAt:    o.JoinedAt,
		}
	}
	var myRole *string
	if d.MyRole != nil {
		r := string(*d.MyRole)
		myRole = &r
	}
	return detailResponse{
		ID:              d.ID,
		Name:            d.Name,
		DescriptionHTML: d.DescriptionHTML,
		IconURL:         d.IconURL,
		JoinMode:        string(d.JoinMode),
		Capacity:        d.Capacity,
		MinLevel:        d.MinLevel,
		MemberCount:     d.MemberCount,
		CreatedBy:       d.CreatedBy,
		CreatedAt:       d.CreatedAt,
		UpdatedAt:       d.UpdatedAt,
		Officers:        officers,
		MyRole:          myRole,
	}
}

func toSummaryResponse(s Summary) summaryResponse {
	return summaryResponse{
		ID:              s.ID,
		Name:            s.Name,
		DescriptionHTML: s.DescriptionHTML,
		IconURL:         s.IconURL,
		JoinMode:        string(s.JoinMode),
		Capacity:        s.Capacity,
		MinLevel:        s.MinLevel,
		MemberCount:     s.MemberCount,
		CreatedAt:       s.CreatedAt,
		UpdatedAt:       s.UpdatedAt,
	}
}
