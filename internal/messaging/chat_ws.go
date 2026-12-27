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
	Room               string                  `json:"room" binding:"required"`
	ClientMsgID        uuid.UUID               `json:"client_msg_id" binding:"required"`
	Body               opt.Optional[string]    `json:"body" contract:"nonnull" doc:"只用在大廳、隊伍與私訊房，公會房不能帶。去掉前後空白後最多 2000 字，原文不能含 NUL。只有空白的訊息不儲存也不廣播，只回不含 data 的 ack，不計入發言頻率。"`
	BodyHTML           opt.Optional[string]    `json:"body_html" contract:"nonnull" doc:"只用在公會房。清洗後的 HTML 最多 20000 字，可見文字 1–10000 字。"`
	MentionCharacterID opt.Optional[uuid.UUID] `json:"mention_character_id" contract:"nonnull" doc:"要 tag 的角色，只用在大廳與隊伍房。對方 24 小時內在同一聊天室發過言才成立，不成立時訊息照常送出，mention 為 null。"`
	SenderCharacterID  opt.Optional[uuid.UUID] `json:"sender_character_id" contract:"nonnull" doc:"玩家畫面上顯示的發言角色，只用來核對，不能指定發言角色。私訊房不能帶。和實際發言角色不同時不儲存訊息，回 MESSAGING_CHAT_SENDER_MISMATCH。client_msg_id 已有訊息時改回 MESSAGING_CHAT_CLIENT_ID_CONFLICT。"`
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

// mention 回傳要 tag 的角色，沒有帶時是 nil。大廳與隊伍以外的房間不能 tag。
func (req sendChatRequest) mention(kind string) (*uuid.UUID, bool) {
	if !req.MentionCharacterID.IsSet() {
		return nil, true
	}
	id, ok := req.MentionCharacterID.Value()
	return &id, ok && (kind == channelLobby || kind == channelParty)
}

// shownSender 回傳玩家畫面上的發言角色，沒有帶時是 nil。私訊固定以開聊時的角色發言，不能帶。
func (req sendChatRequest) shownSender(kind string) (*uuid.UUID, bool) {
	if !req.SenderCharacterID.IsSet() {
		return nil, true
	}
	id, ok := req.SenderCharacterID.Value()
	return &id, ok && kind != channelDirect
}

// chatFields 是通過檢查的發言欄位，沒有帶的選填角色是 nil。
type chatFields struct {
	body                 string
	mention, shownSender *uuid.UUID
}

// fields 依房間種類檢查所有發言欄位。限流分類與發言處理共用同一個結果，避免兩邊判斷不一致。
func (req sendChatRequest) fields(kind string) (chatFields, bool) {
	body, bodyOK := req.content(kind)
	mention, mentionOK := req.mention(kind)
	shownSender, senderOK := req.shownSender(kind)
	return chatFields{body: body, mention: mention, shownSender: shownSender}, bodyOK && mentionOK && senderOK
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
	if f, ok := req.fields(channel.kind); ok && req.ClientMsgID != uuid.Nil && strings.TrimSpace(f.body) == "" {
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
	f, ok := req.fields(channel.kind)
	if !ok {
		return nil, apperr.ErrValidation
	}
	ack, err := h.module.sendMessage(ctx, p, channel, req.ClientMsgID, f.body, f.mention, f.shownSender)
	if err != nil || ack == nil {
		return nil, err
	}
	return json.Marshal(ack)
}
