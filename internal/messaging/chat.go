// 用途：處理大廳與隊伍的純文字聊天、訊息重送和歷史查詢。

package messaging

import (
	"context"
	"fmt"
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
)

const (
	channelLobby         = "LOBBY"
	channelParty         = "PARTY"
	textRetention        = 24 * time.Hour
	maxTextMessageLength = 2000
)

type chatChannel struct {
	kind    string
	room    string
	partyID *uuid.UUID
}

type messageAck struct {
	MessageID string    `json:"message_id"`
	CreatedAt time.Time `json:"created_at"`
}

func (m *Module) sendMessage(ctx context.Context, p principal.Principal, channel chatChannel, clientID uuid.UUID, body string) (*messageAck, error) {
	if !p.HasSession() {
		return nil, apperr.ErrSessionRequired
	}
	if clientID == uuid.Nil || strings.ContainsRune(body, 0) {
		return nil, apperr.ErrValidation
	}
	trimmed := strings.TrimSpace(body)
	if trimmed == "" {
		return nil, nil
	}
	if utf8.RuneCountInString(trimmed) > maxTextMessageLength {
		return nil, ErrChatMessageTooLong
	}
	if m.chatSender == nil || m.publisher == nil || (channel.partyID != nil && m.parties == nil) {
		return nil, apperr.ErrInternal
	}

	var ack messageAck
	var event *events.ChatMessageCreated
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		senderID, err := m.chatSender.LockCurrentCharacter(ctx, tx, p)
		if err != nil {
			return err
		}
		if channel.partyID != nil {
			if err := m.parties.LockChatSender(ctx, tx, *channel.partyID, p.AccountID, senderID); err != nil {
				return err
			}
		}
		q := sqlcgen.New(tx)
		inserted, err := q.InsertChatMessage(ctx, sqlcgen.InsertChatMessageParams{
			ChannelType: channel.kind, ChannelID: channel.partyID,
			SenderCharacterID: senderID,
			ClientMsgID:       clientID,
			Body:              &body,
			CreatedAt:         m.clock.Now().UTC(),
		})
		if db.IsNoRows(err) {
			existing, err := q.FindChatMessageByClientID(ctx, sqlcgen.FindChatMessageByClientIDParams{
				ChannelType: channel.kind, ChannelID: channel.partyID,
				SenderCharacterID: senderID, ClientMsgID: clientID, Body: &body,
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
			MessageID: result.MessageID, Body: body, CreatedAt: result.CreatedAt,
			Sender: events.ChatSender{ID: senderID, Name: sender.Name, JobClassID: sender.JobClassID, Level: sender.Level},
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
	return events.ChatMessageCreated{
		MessageID: ack.MessageID, Body: *row.Body, CreatedAt: ack.CreatedAt,
		Sender: events.ChatSender{ID: row.SenderID, Name: row.SenderName, JobClassID: row.JobClassID, Level: row.Level},
	}
}

// DeletePartyChat 在關團交易結束所有席位後清除該隊聊天。
func (m *Module) DeletePartyChat(ctx context.Context, tx db.Tx, partyID uuid.UUID) error {
	if tx == nil || partyID == uuid.Nil {
		return fmt.Errorf("messaging.DeletePartyChat: 必須提供交易與隊伍 ID")
	}
	if err := sqlcgen.New(tx).DeletePartyChat(ctx, partyID); err != nil {
		return fmt.Errorf("messaging.DeletePartyChat: 刪除隊伍聊天失敗: %w", err)
	}
	return nil
}
