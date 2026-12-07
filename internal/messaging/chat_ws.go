// 用途：將大廳 WebSocket 發文請求轉交給用例，並組裝回覆。

package messaging

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

type sendChatOp struct{ module *Module }

type sendChatRequest struct {
	Room        string          `json:"room"`
	ClientMsgID uuid.UUID       `json:"client_msg_id"`
	Body        *string         `json:"body"`
	BodyHTML    json.RawMessage `json:"body_html"`
}

// ClientOps 回傳 messaging 的 WebSocket 操作。
func (m *Module) ClientOps() []realtime.ClientOpHandler {
	return []realtime.ClientOpHandler{sendChatOp{module: m}}
}

func (sendChatOp) Op() string { return "chat.send" }

func (sendChatOp) RateLimitClass(raw json.RawMessage) ratelimit.Class {
	var req sendChatRequest
	if json.Unmarshal(raw, &req) == nil && req.Room == lobbyRoom && req.Body != nil && strings.TrimSpace(*req.Body) == "" {
		return ""
	}
	return ratelimit.ChatLobby
}

func (h sendChatOp) Handle(ctx context.Context, p principal.Principal, raw json.RawMessage) (json.RawMessage, error) {
	var req sendChatRequest
	if err := json.Unmarshal(raw, &req); err != nil || req.Room != lobbyRoom || req.Body == nil || req.BodyHTML != nil {
		return nil, apperr.ErrValidation
	}
	ack, err := h.module.sendLobbyMessage(ctx, p, req.ClientMsgID, *req.Body)
	if err != nil || ack == nil {
		return nil, err
	}
	return json.Marshal(ack)
}
