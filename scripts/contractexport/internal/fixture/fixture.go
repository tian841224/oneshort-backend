// Package fixture 提供契約匯出器測試用的路由與型別，涵蓋各種型別對應規則；只供測試使用。
package fixture

import (
	"context"
	"encoding/json"
	"net/http"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// Kind 是有具型別常數的列舉。
type Kind string

// Kind 的值。
const (
	KindOpen   Kind = "open"
	KindClosed Kind = "closed"
)

// Level 是有具型別整數常數的列舉。
type Level int16

// Level 的值。
const (
	LevelLow  Level = 1
	LevelHigh Level = 2
)

// Mode 的常數用 iota 推導，匯出器無法取得值，輸出時應失敗。
type Mode int

// Mode 的值。
const (
	ModeA Mode = iota
	ModeB
)

// Loose 是沒有常數的具名字串，只能輸出底層型別。
type Loose string

// Module 是測試用模組，方法只用作路由的 handler。
type Module struct{}

// Routes 回傳測試路由。
func (m *Module) Routes() []httpx.Route {
	return []httpx.Route{
		{
			Method: http.MethodGet, Path: "/items", Access: httpx.AccessPublic, Handler: m.handleListItems,
			Query: listQuery{}, Response: page.Page[itemResponse]{},
		},
		{
			Method: http.MethodPost, Path: "/items", Access: httpx.AccessMember, Handler: m.handleCreateItem,
			Request: createRequest{}, Response: itemResponse{}, Status: http.StatusCreated,
		},
		{
			Method: http.MethodPatch, Path: "/items/:itemId", Access: httpx.AccessSession, Handler: m.handleUpdateItem,
			URI: itemURI{}, Request: updateRequest{}, Response: itemResponse{},
			Errors: map[int]any{http.StatusConflict: conflictProblem{}},
		},
		{
			Method: http.MethodDelete, Path: "/items/:itemId/tags/:tag", Access: httpx.AccessSession, Handler: m.handleDeleteTag,
			Response: httpx.NoContent{},
		},
		{
			Method: http.MethodPut, Path: "/primary", Access: httpx.AccessAdmin, Handler: m.handlePutPrimary,
			Request: createRequest{}, Response: itemResponse{}, Statuses: []int{http.StatusOK, http.StatusCreated},
		},
		{
			Method: http.MethodPost, Path: "/items/:itemId/pings", Access: httpx.AccessSession, Handler: m.handlePing,
			Request: httpx.NoBody{}, Response: httpx.NoContent{},
		},
		{
			Method: http.MethodPost, Path: "/sessions", Access: httpx.AccessPublic, RateLimit: ratelimit.Login, Handler: m.handleCreateSession,
			Request: httpx.NoBody{}, Response: itemResponse{}, Status: http.StatusCreated, SessionChanged: true,
		},
		{
			Method: http.MethodGet, Path: "/items/:itemId/picture", Access: httpx.AccessPublic, Handler: m.handlePicture,
			URI: itemURI{}, Response: httpx.Image{},
		},
		{
			Method: http.MethodPost, Path: "/hooks", Access: httpx.AccessPublic, Handler: m.handleHook,
			VerifyWebhook: m.handleHook,
		},
	}
}

// HiddenRoutes 回傳只在測試掛載的路由。
func (m *Module) HiddenRoutes() []httpx.Route {
	return []httpx.Route{
		{Method: http.MethodGet, Path: "/hidden", Access: httpx.AccessPublic, Handler: m.handleHidden, Response: hiddenResponse{}},
	}
}

type listQuery struct {
	Kind   *string `form:"kind" binding:"omitempty,oneof=open closed"`
	Limit  *int    `form:"limit" binding:"omitempty,min=1,max=50"`
	Cursor *string `form:"cursor"`
	Name   string  `form:"name" binding:"required,max=20"`
}

type itemURI struct {
	ItemID string `uri:"itemId" binding:"required,uuid"`
}

type createRequest struct {
	Name     *string         `json:"name" binding:"required,max=20"`
	Kind     Kind            `json:"kind" binding:"required"`
	Level    *Level          `json:"level"`
	Note     string          `json:"note" binding:"omitempty,startswith=x"`
	Tags     []string        `json:"tags" binding:"max=3"`
	Extra    json.RawMessage `json:"extra"`
	Status   *string         `json:"status" binding:"omitempty,oneof=a b"`
	Specs    []*specRequest  `json:"specs" binding:"dive,required"`
	Code     *string         `json:"code" contract:"pattern=^[0-9]{1,4}$"`
	Count    *int            `json:"count" contract:"minimum=1,maximum=6" doc:"只有一般項目會檢查"`
	IDs      []int16         `json:"ids" contract:"minItems=1,maxItems=64"`
	Body     string          `json:"body" contract:"maxLength=2000,pattern=^[^,]*$"`
	internal string          //nolint:unused // 用來驗證匯出器略過未匯出欄位
}

type specRequest struct {
	Name string `json:"name"`
}

type updateRequest struct {
	Name  opt.Optional[string] `json:"name"`
	Note  opt.Optional[string] `json:"note"`
	Title opt.Optional[string] `json:"title" contract:"nonnull,minLength=1,maxLength=64" doc:"去掉前後空白後不能是空的"`
}

type base struct {
	ID        uuid.UUID `json:"id"`
	CreatedAt time.Time `json:"created_at"`
}

type itemResponse struct {
	base
	Name      string            `json:"name" doc:"顯示名稱"`
	Kind      Kind              `json:"kind" doc:"項目種類"`
	Loose     Loose             `json:"loose"`
	Owner     *ownerResponse    `json:"owner"`
	Note      *string           `json:"note,omitempty"`
	BigID     int64             `json:"big_id,string"`
	Labels    map[string]string `json:"labels"`
	Skipped   string            `json:"-"`
	Level     Level             `json:"level,omitzero"`
	Anonymous struct {
		Count int `json:"count"`
	} `json:"anonymous"`
}

type ownerResponse struct {
	Name string `json:"name"`
}

type conflictProblem struct {
	httpx.Problem
	Preview ownerResponse `json:"preview"`
}

type hiddenResponse struct {
	OK bool `json:"ok"`
}

func (m *Module) handleListItems(*gin.Context) error     { return nil }
func (m *Module) handleCreateItem(*gin.Context) error    { return nil }
func (m *Module) handleUpdateItem(*gin.Context) error    { return nil }
func (m *Module) handleDeleteTag(*gin.Context) error     { return nil }
func (m *Module) handlePutPrimary(*gin.Context) error    { return nil }
func (m *Module) handlePing(*gin.Context) error          { return nil }
func (m *Module) handleHook(*gin.Context) error          { return nil }
func (m *Module) handleCreateSession(*gin.Context) error { return nil }
func (m *Module) handlePicture(*gin.Context) error       { return nil }
func (m *Module) handleHidden(*gin.Context) error        { return nil }

// ItemUpdated 是測試用即時事件 payload。
type ItemUpdated struct {
	ItemID   uuid.UUID `json:"item_id"`
	Revision int64     `json:"revision"`
	State    string    `json:"state"`
	Previous *string   `json:"previous"`
}

// PingEvent 的 schema 名稱與事件 fixture.ping 組出的變體名稱相同，用來驗證同名會失敗。
type PingEvent struct {
	OK bool `json:"ok"`
}

// Events 是測試用的事件清單。
var Events = map[string]any{
	"item.updated":     ItemUpdated{},
	"system.refreshed": struct{}{},
}

// SendOp 是測試用 WebSocket 操作。
type SendOp struct{}

type sendRequest struct {
	ClientMsgID uuid.UUID            `json:"client_msg_id"`
	Body        opt.Optional[string] `json:"body"`
}

type sendAck struct {
	MessageID string `json:"message_id"`
}

// Op 回傳操作名稱。
func (SendOp) Op() string { return "item.send" }

// RateLimitClass 不限流。
func (SendOp) RateLimitClass(json.RawMessage) ratelimit.Class { return "" }

// Handle 不執行任何動作。
func (SendOp) Handle(context.Context, principal.Principal, json.RawMessage) (json.RawMessage, error) {
	return nil, nil
}

// Contract 宣告請求與 ack 型別。
func (SendOp) Contract() (request, ack any) { return sendRequest{}, sendAck{} }
