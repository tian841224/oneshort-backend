// 用途：解析大廳與隊伍的 WebSocket 發文請求，選擇限流類別並組裝回覆。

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

func (req sendChatRequest) hasPlainText() bool {
	return req.Body != nil && req.BodyHTML == nil
}

func (req sendChatRequest) channel() (chatChannel, error) {
	if req.Room == realtime.RoomLobby {
		return chatChannel{kind: channelLobby, room: req.Room}, nil
	}
	prefix, roomID, ok := realtime.SplitRoom(req.Room)
	if !ok || prefix != realtime.RoomPrefixParty {
		return chatChannel{}, apperr.ErrValidation
	}
	id, err := uuid.Parse(strings.TrimSuffix(roomID, ":chat"))
	if err != nil || id == uuid.Nil || req.Room != realtime.PartyChatRoom(id) {
		return chatChannel{}, apperr.ErrValidation
	}
	return chatChannel{kind: channelParty, room: req.Room, partyID: &id}, nil
}

func (sendChatOp) RateLimitClass(raw json.RawMessage) ratelimit.Class {
	var req sendChatRequest
	if json.Unmarshal(raw, &req) != nil {
		// 識別碼解析失敗時可能還沒讀到房間，僅取房間仍可扣對應的額度。
		var target struct {
			Room string `json:"room"`
		}
		if json.Unmarshal(raw, &target) != nil {
			return ratelimit.ChatLobby
		}
		req = sendChatRequest{Room: target.Room}
	}
	channel, err := req.channel()
	if err != nil {
		return ratelimit.ChatLobby
	}
	if req.hasPlainText() && req.ClientMsgID != uuid.Nil && strings.TrimSpace(*req.Body) == "" {
		return ""
	}
	if channel.kind == channelParty {
		return ratelimit.ChatParty
	}
	return ratelimit.ChatLobby
}

func (h sendChatOp) Handle(ctx context.Context, p principal.Principal, raw json.RawMessage) (json.RawMessage, error) {
	var req sendChatRequest
	if err := json.Unmarshal(raw, &req); err != nil || !req.hasPlainText() {
		return nil, apperr.ErrValidation
	}
	channel, err := req.channel()
	if err != nil {
		return nil, err
	}
	ack, err := h.module.sendMessage(ctx, p, channel, req.ClientMsgID, *req.Body)
	if err != nil || ack == nil {
		return nil, err
	}
	return json.Marshal(ack)
}
