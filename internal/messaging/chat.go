// 用途：處理大廳、隊伍、公會和私訊的發言、訊息重送和歷史查詢。

package messaging

import (
	"context"
	"crypto/sha256"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/sanitize"
)

const (
	channelLobby          = "LOBBY"
	channelParty          = "PARTY"
	channelGuild          = "GUILD"
	channelDirect         = "DIRECT"
	textRetention         = 24 * time.Hour
	guildChatRetention    = 7 * 24 * time.Hour
	maxTextMessageLength  = 2000
	maxGuildVisibleLength = 10000
	maxGuildHTMLLength    = 20000
	maxMessageIDDigits    = 19
)

type chatChannel struct {
	kind string
	room string
	id   *uuid.UUID
}

type messageAck struct {
	MessageID string    `json:"message_id"`
	CreatedAt time.Time `json:"created_at"`
}

type chatContent struct {
	text, html *string
	htmlHash   []byte
}

func prepareChatContent(kind, body string) (*chatContent, error) {
	if kind == channelGuild {
		clean := sanitize.GuildBodyHTML(body)
		if clean.VisibleRunes == 0 {
			return nil, apperr.ErrValidation
		}
		if clean.VisibleRunes > maxGuildVisibleLength || utf8.RuneCountInString(clean.HTML) > maxGuildHTMLLength {
			return nil, ErrChatMessageTooLong
		}
		// 不同原文可能清洗成相同 HTML，重送必須核對清洗前的內容。
		digest := sha256.Sum256([]byte(body))
		return &chatContent{html: &clean.HTML, htmlHash: digest[:]}, nil
	}
	if strings.ContainsRune(body, 0) {
		return nil, apperr.ErrValidation
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return nil, nil
	}
	if utf8.RuneCountInString(trimmed) > maxTextMessageLength {
		return nil, ErrChatMessageTooLong
	}
	return &chatContent{text: &body}, nil
}

func (m *Module) lockChatSender(ctx context.Context, tx db.Tx, p principal.Principal, channel chatChannel, related ...uuid.UUID) (uuid.UUID, error) {
	senderID, err := m.chatSender.LockCurrentCharacter(ctx, tx, p, related...)
	if err != nil {
		return uuid.Nil, err
	}
	switch channel.kind {
	case channelParty:
		if err := m.parties.LockChatSender(ctx, tx, *channel.id, p.AccountID, senderID); err != nil {
			return uuid.Nil, err
		}
	case channelGuild:
		roles, err := m.guilds.LockMemberRole(ctx, tx, *channel.id, p.AccountID)
		if err != nil {
			return uuid.Nil, err
		}
		if err := canSendGuildChat(roles[p.AccountID]); err != nil {
			return uuid.Nil, err
		}
	}
	return senderID, nil
}

func (m *Module) sendMessage(ctx context.Context, p principal.Principal, channel chatChannel, clientID uuid.UUID, body string, mentionID, shownSenderID *uuid.UUID) (*messageAck, error) {
	if !p.HasSession() {
		return nil, apperr.ErrSessionRequired
	}
	if clientID == uuid.Nil {
		return nil, apperr.ErrValidation
	}
	content, err := prepareChatContent(channel.kind, body)
	if err != nil || content == nil {
		return nil, err
	}
	if m.chatSender == nil || m.publisher == nil || (channel.kind == channelParty && m.parties == nil) ||
		(channel.kind == channelGuild && m.guilds == nil) || (mentionID != nil && m.sessions == nil) {
		return nil, apperr.ErrInternal
	}

	var ack messageAck
	var event *events.ChatMessageCreated
	err = m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		var senderID, peerID uuid.UUID
		var mention *chatMention
		var err error
		if channel.kind == channelDirect {
			senderID, peerID, err = m.lockDirectSender(ctx, tx, p, *channel.id)
		} else {
			senderID, mention, err = m.lockSenderAndMention(ctx, tx, p, channel, mentionID)
		}
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		if shownSenderID != nil && *shownSenderID != senderID {
			return rejectSender(ctx, q, clientID)
		}
		inserted, err := q.InsertChatMessage(ctx, sqlcgen.InsertChatMessageParams{
			ChannelType: channel.kind, ChannelID: channel.id,
			SenderCharacterID:  senderID,
			ClientMsgID:        clientID,
			Body:               content.text,
			BodyHtml:           content.html,
			BodyHtmlSha256:     content.htmlHash,
			MentionCharacterID: mention.characterID(),
			CreatedAt:          m.clock.Now().UTC(),
		})
		if db.IsNoRows(err) {
			existing, err := q.FindChatMessageByClientID(ctx, sqlcgen.FindChatMessageByClientIDParams{
				ChannelType: channel.kind, ChannelID: channel.id,
				SenderCharacterID: senderID, ClientMsgID: clientID,
				Body: content.text, BodyHtmlSha256: content.htmlHash,
			})
			if db.IsNoRows(err) {
				return ErrChatClientIDConflict
			}
			if err != nil {
				return fmt.Errorf("查詢既有聊天訊息: %w", err)
			}
			ack, event = newMessageAck(existing.ID, existing.CreatedAt), nil
			return nil
		}
		if err != nil {
			return fmt.Errorf("儲存聊天訊息: %w", err)
		}

		if channel.kind == channelDirect {
			if err := q.TouchDirectRoom(ctx, sqlcgen.TouchDirectRoomParams{ID: *channel.id, UpdatedAt: inserted.CreatedAt}); err != nil {
				return err
			}
			if err := m.outbox.Enqueue(ctx, tx, roomChanged(p.AccountID, *channel.id), roomChanged(peerID, *channel.id)); err != nil {
				return err
			}
		}
		if err := m.notifyMention(ctx, tx, p, channel, senderID, mention); err != nil {
			return err
		}
		senders, err := q.FindActorProfilesByIDs(ctx, []uuid.UUID{senderID})
		if err != nil {
			return fmt.Errorf("查詢聊天發送角色: %w", err)
		}
		if len(senders) != 1 {
			return apperr.ErrInternal
		}
		sender := senders[0]
		result := newMessageAck(inserted.ID, inserted.CreatedAt)
		ack, event = result, &events.ChatMessageCreated{
			MessageID: result.MessageID, CreatedAt: result.CreatedAt,
			Sender:  events.ChatSender{ID: senderID, PlayerCode: sender.PlayerCode, Name: sender.Name, JobClassID: sender.JobClassID, Level: sender.Level},
			Mention: mention.payload(),
		}
		if content.html != nil {
			event.BodyHTML = *content.html
		} else {
			event.Body = *content.text
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if event != nil {
		m.publisher.PublishDirect(context.WithoutCancel(ctx), realtime.DirectEvent{
			ID: ack.MessageID, Room: channel.room, Type: events.TypeChatMessageCreated, Data: *event, TS: ack.CreatedAt,
		})
	}
	return &ack, nil
}

// rejectSender 回報發言角色不符。識別碼已有訊息代表先前已送達，改回識別碼衝突，避免玩家重新送出同一則。
func rejectSender(ctx context.Context, q *sqlcgen.Queries, clientID uuid.UUID) error {
	exists, err := q.HasChatClientID(ctx, clientID)
	if err != nil {
		return fmt.Errorf("查詢聊天訊息識別碼: %w", err)
	}
	if exists {
		return ErrChatClientIDConflict
	}
	return ErrChatSenderMismatch
}

func newMessageAck(id int64, createdAt time.Time) messageAck {
	return messageAck{MessageID: strconv.FormatInt(id, 10), CreatedAt: createdAt.UTC()}
}

func (m *Module) listLobbyMessages(ctx context.Context) (page.Page[events.ChatMessageCreated], error) {
	rows, err := sqlcgen.New(m.pool).ListRecentLobbyMessages(ctx, m.clock.Now().UTC().Add(-textRetention))
	if err != nil {
		return page.Page[events.ChatMessageCreated]{}, fmt.Errorf("讀取大廳歷史: %w", err)
	}
	items := make([]events.ChatMessageCreated, len(rows))
	for i, row := range rows {
		items[len(rows)-1-i] = textMessage(row)
	}
	return page.Page[events.ChatMessageCreated]{Items: items}, nil
}

func (m *Module) listPartyMessages(ctx context.Context, p principal.Principal, partyID uuid.UUID) (page.Page[events.ChatMessageCreated], error) {
	if !p.HasSession() {
		return page.Page[events.ChatMessageCreated]{}, apperr.ErrSessionRequired
	}
	if m.parties == nil {
		return page.Page[events.ChatMessageCreated]{}, apperr.ErrInternal
	}
	// 成員資格、讀取起點和訊息必須來自同一份快照，避免離隊後用先前的資格讀到新訊息。
	var rows []sqlcgen.ListRecentPartyMessagesRow
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		after, err := m.parties.GetChatAfterID(ctx, tx, partyID, p)
		if err != nil {
			return err
		}
		rows, err = sqlcgen.New(tx).ListRecentPartyMessages(ctx, sqlcgen.ListRecentPartyMessagesParams{PartyID: partyID, AfterID: after, Cutoff: m.clock.Now().UTC().Add(-textRetention)})
		if err != nil {
			return fmt.Errorf("讀取隊伍聊天歷史: %w", err)
		}
		return nil
	})
	if err != nil {
		return page.Page[events.ChatMessageCreated]{}, err
	}
	items := make([]events.ChatMessageCreated, len(rows))
	for i, row := range rows {
		items[len(rows)-1-i] = textMessage(sqlcgen.ListRecentLobbyMessagesRow(row))
	}
	return page.Page[events.ChatMessageCreated]{Items: items}, nil
}

func textMessage(row sqlcgen.ListRecentLobbyMessagesRow) events.ChatMessageCreated {
	ack := newMessageAck(row.ID, row.CreatedAt)
	message := events.ChatMessageCreated{
		MessageID: ack.MessageID, Body: *row.Body, CreatedAt: ack.CreatedAt,
		Sender: events.ChatSender{ID: row.SenderID, PlayerCode: row.PlayerCode, Name: row.SenderName, JobClassID: row.JobClassID, Level: row.Level},
	}
	if row.MentionID != nil {
		message.Mention = &events.ChatMention{ID: *row.MentionID, Name: *row.MentionName}
	}
	return message
}

type guildChatCursor struct {
	CreatedAt time.Time `json:"created_at"`
	ID        int64     `json:"id"`
}

func (c guildChatCursor) Valid() bool { return !c.CreatedAt.IsZero() && c.ID > 0 }

type guildMessage struct {
	messageAck
	BodyHTML string            `json:"body_html"`
	Sender   events.ChatSender `json:"sender"`
}

func (m *Module) listGuildMessages(ctx context.Context, p principal.Principal, guildID uuid.UUID, req page.Request[guildChatCursor]) (page.Page[guildMessage], error) {
	if !p.IsMember() {
		return page.Page[guildMessage]{}, apperr.ErrMemberRequired
	}
	if m.guilds == nil {
		return page.Page[guildMessage]{}, apperr.ErrInternal
	}
	params := sqlcgen.ListRecentGuildMessagesParams{
		GuildID:   guildID,
		PageLimit: int32(req.Limit + 1), //nolint:gosec // page.NewRequest 已限制每頁 1–100 筆
	}
	if req.After != nil {
		params.CursorCreatedAt = &req.After.CreatedAt
		params.CursorID = req.After.ID
	}
	var rows []sqlcgen.ListRecentGuildMessagesRow
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		_, err := m.guilds.GetMemberRole(ctx, tx, guildID, p.AccountID)
		if err != nil {
			return err
		}
		params.Cutoff = m.clock.Now().UTC().Add(-guildChatRetention)
		rows, err = sqlcgen.New(tx).ListRecentGuildMessages(ctx, params)
		if err != nil {
			return fmt.Errorf("讀取公會聊天歷史: %w", err)
		}
		return nil
	})
	if err != nil {
		return page.Page[guildMessage]{}, err
	}
	// 游標取本頁最舊的訊息，再反轉為由舊到新的顯示順序。
	result, err := page.Build(rows, req.Limit, func(row sqlcgen.ListRecentGuildMessagesRow) guildChatCursor {
		return guildChatCursor{CreatedAt: row.CreatedAt.UTC(), ID: row.ID}
	})
	if err != nil {
		return page.Page[guildMessage]{}, err
	}
	items := make([]guildMessage, len(result.Items))
	for i, row := range result.Items {
		html := *row.BodyHtml
		if row.NeedsSanitizing {
			html = sanitize.GuildHTML(html).HTML
		}
		items[len(items)-1-i] = guildMessage{
			messageAck: newMessageAck(row.ID, row.CreatedAt),
			BodyHTML:   html,
			Sender:     events.ChatSender{ID: row.SenderID, PlayerCode: row.PlayerCode, Name: row.SenderName, JobClassID: row.JobClassID, Level: row.Level},
		}
	}
	return page.Page[guildMessage]{Items: items, NextCursor: result.NextCursor}, nil
}

// DeletePartiesChat 在關團交易結束所有席位後，一次清除多支隊伍的聊天。
func (m *Module) DeletePartiesChat(ctx context.Context, tx db.Tx, partyIDs []uuid.UUID) error {
	if tx == nil || slices.Contains(partyIDs, uuid.Nil) {
		return fmt.Errorf("messaging.DeletePartiesChat: 必須提供交易與隊伍 ID")
	}
	if len(partyIDs) == 0 {
		return nil
	}
	if err := sqlcgen.New(tx).DeletePartiesChat(ctx, partyIDs); err != nil {
		return fmt.Errorf("messaging.DeletePartiesChat: 刪除隊伍聊天失敗: %w", err)
	}
	return nil
}
