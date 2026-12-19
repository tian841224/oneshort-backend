// 用途：處理聊天歷史、通知與偏好設定的 HTTP 請求與回應。

package messaging

import (
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// DirectRoutes 回傳個人私訊的房間、歷史與已讀路由。
func (m *Module) DirectRoutes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodPost, Path: "/me/direct-rooms", Access: httpx.AccessSession, Handler: m.handleOpenDirect, AuthorizeReplay: m.handleDirectReplay,
			Request: openDirectRequest{}, Response: directCard{},
		},
		{
			Method: http.MethodGet, Path: "/me/direct-rooms", Access: httpx.AccessSession, Handler: m.handleListDirect,
			Query: pageQuery{}, Response: page.Page[directCard]{},
		},
		{
			Method: http.MethodGet, Path: "/me/direct-rooms/:roomId/messages", Access: httpx.AccessSession, Handler: m.handleDirectHistory,
			URI: directURI{}, Query: pageQuery{}, Response: page.Page[events.ChatMessageCreated]{},
		},
		{
			Method: http.MethodPatch, Path: "/me/direct-rooms/:roomId/read", Access: httpx.AccessSession, Handler: m.handleMarkDirectRead,
			URI: directURI{}, Request: readDirectRequest{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodDelete, Path: "/me/direct-rooms/:roomId", Access: httpx.AccessSession, Handler: m.handleLeaveDirect,
			URI: directURI{}, Response: httpx.NoContent{},
		},
	}
}

// Routes 回傳 messaging 的 HTTP 路由，由組裝根掛在 /api/v3 下。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/lobby/messages", Access: httpx.AccessPublic, Handler: m.handleListLobbyMessages,
			Response: page.Page[events.ChatMessageCreated]{},
		},
		{
			Method: http.MethodGet, Path: "/parties/:partyId/messages", Access: httpx.AccessSession, Handler: m.handleListPartyMessages,
			URI: partyChatURI{}, Response: page.Page[events.ChatMessageCreated]{},
		},
		{
			Method: http.MethodGet, Path: "/guilds/:guildId/messages", Access: httpx.AccessMember, Handler: m.handleListGuildMessages,
			URI: guildChatURI{}, Query: pageQuery{}, Response: page.Page[guildMessage]{},
		},
		{
			Method: http.MethodGet, Path: "/me/notifications", Access: httpx.AccessSession, Handler: m.handleListNotifications,
			Query: pageQuery{}, Response: page.Page[NotificationItem]{},
		},
		{
			Method: http.MethodGet, Path: "/me/notifications/unread-count", Access: httpx.AccessSession, Handler: m.handleCountUnreadNotifications,
			Response: unreadCountResponse{},
		},
		{
			Method: http.MethodPatch, Path: "/me/notifications/:notificationId", Access: httpx.AccessSession, Handler: m.handleMarkNotificationRead,
			URI: notificationURI{}, Request: markReadRequest{}, Response: NotificationItem{},
		},
		{
			Method: http.MethodPatch, Path: "/me/notifications", Access: httpx.AccessSession, Handler: m.handleMarkAllNotificationsRead,
			Request: markReadRequest{}, Response: markAllReadResponse{},
		},
		{
			Method: http.MethodDelete, Path: "/me/notifications/:notificationId", Access: httpx.AccessSession, Handler: m.handleDeleteNotification,
			URI: notificationURI{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodDelete, Path: "/me/notifications", Access: httpx.AccessSession, Handler: m.handleDeleteReadNotifications,
			Query: deleteNotificationsQuery{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodGet, Path: "/me/notification-preferences", Access: httpx.AccessMember, Handler: m.handleGetPreferences,
			Response: Preferences{},
		},
		{
			Method: http.MethodPut, Path: "/me/notification-preferences", Access: httpx.AccessMember, Handler: m.handleUpdatePreferences,
			Request: updatePreferencesRequest{}, Response: Preferences{},
		},
	}
}

type pageQuery struct {
	Limit  *int    `form:"limit"`
	Cursor *string `form:"cursor"`
}

type notificationURI struct {
	NotificationID string `uri:"notificationId" binding:"required,uuid"`
}

type markReadRequest struct {
	Read *bool `json:"read" binding:"required"`
}

type deleteNotificationsQuery struct {
	Status DeleteStatus `form:"status" binding:"required"`
}

type updatePreferencesRequest struct {
	PartyInvites      *bool `json:"party_invites" binding:"required"`
	ApplicationStatus *bool `json:"application_status" binding:"required"`
	DiscordDM         *bool `json:"discord_dm" binding:"required"`
	Marketing         *bool `json:"marketing" binding:"required"`
}

type unreadCountResponse struct {
	UnreadCount int64 `json:"unread_count"`
}

type markAllReadResponse struct {
	UpdatedCount int64 `json:"updated_count"`
}

// handleListNotifications 處理 GET /me/notifications。
func (m *Module) handleListNotifications(c *gin.Context) error {
	var q pageQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[NotificationCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.ListNotifications(ctx, principal.From(ctx), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}

// handleCountUnreadNotifications 處理 GET /me/notifications/unread-count。
func (m *Module) handleCountUnreadNotifications(c *gin.Context) error {
	ctx := c.Request.Context()
	count, err := m.CountUnreadNotifications(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, unreadCountResponse{UnreadCount: count})
	return nil
}

// handleMarkNotificationRead 處理 PATCH /me/notifications/:notificationId。
func (m *Module) handleMarkNotificationRead(c *gin.Context) error {
	var uri notificationURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	notificationID, err := parseNotificationID(uri.NotificationID)
	if err != nil {
		return err
	}
	var req markReadRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	if err := requireReadTrue(req.Read); err != nil {
		return err
	}
	ctx := c.Request.Context()
	item, err := m.MarkNotificationRead(ctx, principal.From(ctx), notificationID)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, item)
	return nil
}

// handleMarkAllNotificationsRead 處理 PATCH /me/notifications。
func (m *Module) handleMarkAllNotificationsRead(c *gin.Context) error {
	var req markReadRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	if err := requireReadTrue(req.Read); err != nil {
		return err
	}
	ctx := c.Request.Context()
	updated, err := m.MarkAllNotificationsRead(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, markAllReadResponse{UpdatedCount: updated})
	return nil
}

// handleDeleteNotification 處理 DELETE /me/notifications/:notificationId。
func (m *Module) handleDeleteNotification(c *gin.Context) error {
	var uri notificationURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	notificationID, err := parseNotificationID(uri.NotificationID)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.DeleteNotification(ctx, principal.From(ctx), notificationID); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

// handleDeleteReadNotifications 處理 DELETE /me/notifications?status=read。
func (m *Module) handleDeleteReadNotifications(c *gin.Context) error {
	var q deleteNotificationsQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	status, err := ParseDeleteStatus(string(q.Status))
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	if err := m.DeleteReadNotifications(ctx, principal.From(ctx), status); err != nil {
		return err
	}
	c.Status(http.StatusNoContent)
	return nil
}

// handleGetPreferences 處理 GET /me/notification-preferences。
func (m *Module) handleGetPreferences(c *gin.Context) error {
	ctx := c.Request.Context()
	prefs, err := m.GetPreferences(ctx, principal.From(ctx))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, prefs)
	return nil
}

// handleUpdatePreferences 處理 PUT /me/notification-preferences。
func (m *Module) handleUpdatePreferences(c *gin.Context) error {
	var req updatePreferencesRequest
	if err := httpx.BindJSON(c, &req); err != nil {
		return err
	}
	ctx := c.Request.Context()
	prefs, err := m.UpdatePreferences(ctx, principal.From(ctx), Preferences{
		PartyInvites:      *req.PartyInvites,
		ApplicationStatus: *req.ApplicationStatus,
		DiscordDM:         *req.DiscordDM,
		Marketing:         *req.Marketing,
	})
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, prefs)
	return nil
}

func parseNotificationID(raw string) (uuid.UUID, error) {
	id, err := uuid.Parse(raw)
	if err != nil {
		return uuid.Nil, apperr.ErrValidation.WithFields(apperr.FieldError{
			Field:   "notificationId",
			Code:    apperr.CodeRequestValidationFailed,
			Message: "必須為有效的 UUID",
		})
	}
	return id, nil
}

func requireReadTrue(read *bool) error {
	if read == nil || !*read {
		return apperr.ErrValidation.WithFields(apperr.FieldError{
			Field:   "read",
			Code:    apperr.CodeRequestValidationFailed,
			Message: "read 必須為 true",
		})
	}
	return nil
}

type partyChatURI struct {
	PartyID string `uri:"partyId" binding:"required,uuid"`
}

type guildChatURI struct {
	GuildID string `uri:"guildId" binding:"required,uuid"`
}

func (m *Module) handleListGuildMessages(c *gin.Context) error {
	var uri guildChatURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	var q pageQuery
	if err := httpx.BindQuery(c, &q); err != nil {
		return err
	}
	req, err := page.NewRequest[guildChatCursor](q.Limit, q.Cursor)
	if err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.listGuildMessages(ctx, principal.From(ctx), uuid.MustParse(uri.GuildID), req)
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}

func (m *Module) handleListPartyMessages(c *gin.Context) error {
	var uri partyChatURI
	if err := httpx.BindURI(c, &uri); err != nil {
		return err
	}
	ctx := c.Request.Context()
	res, err := m.listPartyMessages(ctx, principal.From(ctx), uuid.MustParse(uri.PartyID))
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}

func (m *Module) handleListLobbyMessages(c *gin.Context) error {
	res, err := m.listLobbyMessages(c.Request.Context())
	if err != nil {
		return err
	}
	c.JSON(http.StatusOK, res)
	return nil
}
