// 用途：解析各聊天房間的 WebSocket 發言請求，選擇限流類別並組裝回覆。

package messaging

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

type sendChatOp struct{ module *Module }

// sendChatRequest 不經 Gin 綁定；binding tag 只供契約標示必填，實際驗證在 channel() 與 sendMessage。
type sendChatRequest struct {
	Room        string               `json:"room" binding:"required"`
	ClientMsgID uuid.UUID            `json:"client_msg_id" binding:"required"`
	Body        opt.Optional[string] `json:"body" contract:"nonnull,maxLength=2000" doc:"只用在大廳、隊伍與私訊房，公會房不能帶。伺服器去掉前後空白後計算長度，不能含 NUL；只有空白的訊息不儲存也不廣播，只回不含 data 的 ack，不計入發言頻率。"`
	BodyHTML    opt.Optional[string] `json:"body_html" contract:"nonnull,maxLength=20000" doc:"只用在公會房。伺服器以清理後的 HTML 計算長度，可見文字 1–10000 字。"`
}

// ClientOps 回傳 messaging 的 WebSocket 操作。
func (m *Module) ClientOps() []realtime.ClientOpHandler {
	return []realtime.ClientOpHandler{sendChatOp{module: m}}
}

func (sendChatOp) Op() string { return "chat.send" }

// Contract 宣告 chat.send 的請求欄位與 ack data 型別。
func (sendChatOp) Contract() (request, ack any) { return sendChatRequest{}, messageAck{} }

func (req sendChatRequest) content(kind string) (string, bool) {
	if kind == channelGuild {
		html, ok := req.BodyHTML.Value()
		return html, ok && !req.Body.IsSet()
	}
	body, ok := req.Body.Value()
	return body, ok && !req.BodyHTML.IsSet()
}

func (req sendChatRequest) channel() (chatChannel, error) {
	if req.Room == realtime.RoomLobby {
		return chatChannel{kind: channelLobby, room: req.Room}, nil
	}
	if id, ok := realtime.ParseGuildRoom(req.Room); ok {
		return chatChannel{kind: channelGuild, room: req.Room, id: &id}, nil
	}
	prefix, roomID, ok := realtime.SplitRoom(req.Room)
	if ok && prefix == directPrefix {
		id, err := uuid.Parse(roomID)
		if err != nil || id == uuid.Nil || req.Room != directRoomName(id) {
			return chatChannel{}, apperr.ErrValidation
		}
		return chatChannel{kind: channelDirect, room: req.Room, id: &id}, nil
	}
	if !ok || prefix != realtime.RoomPrefixParty {
		return chatChannel{}, apperr.ErrValidation
	}
	id, err := uuid.Parse(strings.TrimSuffix(roomID, ":chat"))
	if err != nil || id == uuid.Nil || req.Room != realtime.PartyChatRoom(id) {
		return chatChannel{}, apperr.ErrValidation
	}
	return chatChannel{kind: channelParty, room: req.Room, id: &id}, nil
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
	if channel.kind == channelGuild {
		return ratelimit.ChatGuild
	}
	if body, ok := req.content(channel.kind); ok && req.ClientMsgID != uuid.Nil && strings.TrimSpace(body) == "" {
		return ""
	}
	if channel.kind == channelParty || channel.kind == channelDirect {
		return ratelimit.ChatParty
	}
	return ratelimit.ChatLobby
}

func (h sendChatOp) Handle(ctx context.Context, p principal.Principal, raw json.RawMessage) (json.RawMessage, error) {
	var req sendChatRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, apperr.ErrValidation
	}
	channel, err := req.channel()
	if err != nil {
		return nil, err
	}
	body, ok := req.content(channel.kind)
	if !ok {
		return nil, apperr.ErrValidation
	}
	ack, err := h.module.sendMessage(ctx, p, channel, req.ClientMsgID, body)
	if err != nil || ack == nil {
		return nil, err
	}
	return json.Marshal(ack)
}
