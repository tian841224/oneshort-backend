// 用途：guild 模組的 HTTP 路由、請求綁定與回應轉換（建立、列表、詳情、圖示、更新、解散）。
// handler 只做格式綁定、在邊界將業務列舉透過 Parse* 轉型、呼叫模組方法與寫出回應，不含業務邏輯。

package guild

import (
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// 回應改以 player_code 顯示角色，寫入路由不能重放缺少該欄位的舊回應。
const guildReplayVersion = "player-code-v1"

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
			ReplayVersion: guildReplayVersion,
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId", Access: httpx.AccessPublic, Handler: m.handleGetGuild,
			URI: guildURI{}, Response: detailResponse{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/icon", Access: httpx.AccessPublic, RateLimit: ratelimit.MediaImage, Handler: m.handleGetGuildIcon,
			URI: guildURI{}, Response: httpx.Image{},
		},
		{
			Method: http.MethodPatch, Path: "/guilds/:guildId", Access: httpx.AccessMember, Handler: m.handleUpdateGuild,
			URI: guildURI{}, Request: updateGuildRequest{}, Response: detailResponse{},
			ReplayVersion: guildReplayVersion,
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
			Method: http.MethodPost, Path: "/guilds/:guildId/announcements", Access: httpx.AccessMember, Handler: m.handleCreateAnnouncement, AuthorizeReplay: m.handleAuthorizeMemberReplay,
			URI: guildURI{}, Request: createAnnouncementRequest{}, Response: announcementResponse{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodPatch, Path: "/guilds/:guildId/announcements/:announcementId", Access: httpx.AccessMember, Handler: m.handleUpdateAnnouncement, AuthorizeReplay: m.handleAuthorizeMemberReplay,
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
			Method: http.MethodPut, Path: "/guilds/:guildId/me/preferences", Access: httpx.AccessMember, Handler: m.handleReplaceMyPreferences, AuthorizeReplay: m.handleAuthorizeMemberReplay,
			URI: guildURI{}, Request: replacePreferencesRequest{}, Response: MyPreferencesResult{},
			ReplayVersion: guildReplayVersion,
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
	Name            string          `json:"name" binding:"required" contract:"minLength=1,maxLength=64" doc:"以原始輸入計算字數；去掉前後空白後不能是空的，也不能有控制字元。"`
	DescriptionHTML string          `json:"description_html" binding:"max=4000" doc:"原文最多 4000 字；清理後的 HTML 另外計算，可見文字最多 2000 字、HTML 最多 4000 字；沒有可見文字時視為未填。"`
	IconBase64      *string         `json:"icon_base64" contract:"maxLength=699052" doc:"本機圖檔的標準 Base64 字串，不含 data URI 前綴。限 PNG、JPEG、GIF 或 WebP，最多 512 KiB，長寬各不超過 4096 像素。上傳後任何人皆可讀取。省略或 null 使用內建 ICON。"`
	JoinMode        domain.JoinMode `json:"join_mode" binding:"required"`
	Password        string          `json:"password" contract:"maxLength=20" doc:"只在 join_mode 為 PASSWORD 時使用，另有 72 位元組上限；空字串視為未設定。"`
	Capacity        *int32          `json:"capacity" contract:"minimum=0,maximum=500" doc:"0 或 null 代表不限；更新時不能小於目前人數。"`
	MinLevel        int16           `json:"min_level" contract:"minimum=0,maximum=200" doc:"0 代表不限。"`
}

type updateGuildRequest struct {
	Name            opt.Optional[string]          `json:"name" contract:"nonnull,minLength=1,maxLength=64" doc:"以原始輸入計算字數；去掉前後空白後不能是空的，也不能有控制字元。"`
	DescriptionHTML opt.Optional[string]          `json:"description_html" contract:"maxLength=4000" doc:"原文最多 4000 字；清理後的 HTML 另外計算，可見文字最多 2000 字、HTML 最多 4000 字；沒有可見文字時視為未填。"`
	IconBase64      opt.Optional[string]          `json:"icon_base64" contract:"maxLength=699052" doc:"本機圖檔的標準 Base64 字串，不含 data URI 前綴。限 PNG、JPEG、GIF 或 WebP，最多 512 KiB，長寬各不超過 4096 像素。上傳後任何人皆可讀取。省略保留原設定，傳 null 恢復內建 ICON。"`
	JoinMode        opt.Optional[domain.JoinMode] `json:"join_mode" contract:"nonnull"`
	Password        opt.Optional[string]          `json:"password" contract:"maxLength=20" doc:"只在 join_mode 為 PASSWORD 時使用，另有 72 位元組上限；空字串視為未設定。"`
	Capacity        opt.Optional[int32]           `json:"capacity" contract:"minimum=0,maximum=500" doc:"0 或 null 代表不限；更新時不能小於目前人數。"`
	MinLevel        opt.Optional[int16]           `json:"min_level" contract:"minimum=0,maximum=200" doc:"0 代表不限。"`
}

type listGuildsQuery struct {
	Limit    *int             `form:"limit" contract:"minimum=1,maximum=100" doc:"每頁筆數，省略時為 20。"`
	Cursor   *string          `form:"cursor" contract:"maxLength=512" doc:"上一頁回傳的游標。"`
	Q        *string          `form:"q" contract:"maxLength=64" doc:"去掉前後空白後計算字數，不能有控制字元；去掉前後空白後是空的視為未篩選。"`
	JoinMode *domain.JoinMode `form:"join_mode"`
}

type memberResponse struct {
	AccountID   uuid.UUID   `json:"account_id"`
	Role        domain.Role `json:"role"`
	DisplayName *string     `json:"display_name"`
	PlayerCode  *string     `json:"player_code" doc:"display_name 所屬角色的玩家代碼。尚未填寫時為 null。"`
	JoinedAt    time.Time   `json:"joined_at"`
}

type detailResponse struct {
	ID              uuid.UUID        `json:"id"`
	Name            string           `json:"name"`
	DescriptionHTML *string          `json:"description_html"`
	IconVersion     *string          `json:"icon_version" doc:"上傳圖示的版本。null 時顯示內建 ICON，毋須發送圖片請求。有版本時在公開讀取網址附加 ?v={icon_version}。"`
	JoinMode        domain.JoinMode  `json:"join_mode"`
	Capacity        *int32           `json:"capacity"`
	MinLevel        int16            `json:"min_level"`
	MemberCount     int32            `json:"member_count"`
	CreatedBy       *uuid.UUID       `json:"created_by"`
	CreatedAt       time.Time        `json:"created_at"`
	UpdatedAt       time.Time        `json:"updated_at"`
	Officers        []memberResponse `json:"officers"`
	MyRole          *domain.Role     `json:"my_role"`
}

type summaryResponse struct {
	ID              uuid.UUID       `json:"id"`
	Name            string          `json:"name"`
	DescriptionHTML *string         `json:"description_html"`
	IconVersion     *string         `json:"icon_version" doc:"上傳圖示的版本。null 時顯示內建 ICON，毋須發送圖片請求。有版本時在公開讀取網址附加 ?v={icon_version}。"`
	JoinMode        domain.JoinMode `json:"join_mode"`
	Capacity        *int32          `json:"capacity"`
	MinLevel        int16           `json:"min_level"`
	MemberCount     int32           `json:"member_count"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

func (m *Module) handleCreateGuild(c *gin.Context) error {
	var req createGuildRequest
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	jm, err := domain.ParseJoinMode(string(req.JoinMode))
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	d, err := m.CreateGuild(ctx, principal.From(ctx), CreateInput{
		Name:            req.Name,
		DescriptionHTML: req.DescriptionHTML,
		IconBase64:      req.IconBase64,
		JoinMode:        jm,
		Password:        req.Password,
		Capacity:        req.Capacity,
		MinLevel:        req.MinLevel,

		ImageQuotaSubject: httpx.RateLimitSubject(c.Request, ratelimit.IconUpload, m.proxyHops),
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

// 圖示只在成功時允許公開快取；失敗的 404 沿用全域的 no-store，讓前端下次重新讀取。
func (m *Module) handleGetGuildIcon(c *gin.Context) error {
	var uri guildURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	img, err := m.GuildIcon(c.Request.Context(), uuid.MustParse(uri.GuildID))
	if err != nil {
		return err
	}
	httpx.WritePublicImage(c, img.ContentType, img.Data)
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
	if err := httpx.BindStrictJSON(c, &req); err != nil {
		return err
	}
	if err := requireRawHTMLLen("description_html", req.DescriptionHTML, domain.MaxDescriptionHTMLLen); err != nil {
		return err
	}
	jmPatch := opt.Absent[domain.JoinMode]()
	if req.JoinMode.IsNull() {
		jmPatch = opt.Null[domain.JoinMode]()
	} else if raw, ok := req.JoinMode.Value(); ok {
		jm, err := domain.ParseJoinMode(string(raw))
		if err != nil {
			return err
		}
		jmPatch = opt.Of(jm)
	}

	ctx := c.Request.Context()
	d, err := m.UpdateGuild(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), UpdateInput{
		Name:            req.Name,
		DescriptionHTML: req.DescriptionHTML,
		IconBase64:      req.IconBase64,
		JoinMode:        jmPatch,
		Password:        req.Password,
		Capacity:        req.Capacity,
		MinLevel:        req.MinLevel,

		ImageQuotaSubject: httpx.RateLimitSubject(c.Request, ratelimit.IconUpload, m.proxyHops),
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

// requireRawHTMLLen 在清洗前限制可省略富文字欄位的原文字元數，超長輸入不進入清洗、雜湊或圖示驗證。
func requireRawHTMLLen(field string, v opt.Optional[string], limit int) error {
	raw, ok := v.Value()
	if !ok || utf8.RuneCountInString(raw) <= limit {
		return nil
	}
	return apperr.ErrValidation.WithFields(apperr.FieldError{
		Field: field, Code: apperr.CodeRequestValidationFailed, Message: fmt.Sprintf("長度不能超過 %d 個字元", limit),
	})
}

func (q listGuildsQuery) toFilter() (ListFilter, error) {
	f := ListFilter{Query: q.Q}
	if q.JoinMode != nil {
		jm, err := domain.ParseJoinMode(strings.ToUpper(strings.TrimSpace(string(*q.JoinMode))))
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
		officers[i] = memberResponse(o)
	}
	return detailResponse{
		ID:              d.ID,
		Name:            d.Name,
		DescriptionHTML: d.DescriptionHTML,
		IconVersion:     d.IconVersion,
		JoinMode:        d.JoinMode,
		Capacity:        d.Capacity,
		MinLevel:        d.MinLevel,
		MemberCount:     d.MemberCount,
		CreatedBy:       d.CreatedBy,
		CreatedAt:       d.CreatedAt,
		UpdatedAt:       d.UpdatedAt,
		Officers:        officers,
		MyRole:          d.MyRole,
	}
}

func toSummaryResponse(s Summary) summaryResponse {
	return summaryResponse(s)
}
