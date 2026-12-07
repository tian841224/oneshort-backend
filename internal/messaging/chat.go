// 用途：處理大廳發文、訊息重送與公開歷史查詢。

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
	lobbyRoom             = "lobby"
	lobbyRetention        = 24 * time.Hour
	maxLobbyMessageLength = 2000
)

type lobbySenderResolver interface {
	LockCurrentCharacter(ctx context.Context, tx db.Tx, p principal.Principal) (uuid.UUID, error)
}

type lobbyMessageAck struct {
	MessageID string    `json:"message_id"`
	CreatedAt time.Time `json:"created_at"`
}

func (m *Module) sendLobbyMessage(ctx context.Context, p principal.Principal, clientID uuid.UUID, body string) (*lobbyMessageAck, error) {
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
	if utf8.RuneCountInString(trimmed) > maxLobbyMessageLength {
		return nil, ErrChatMessageTooLong
	}
	if m.lobbySender == nil || m.publisher == nil {
		return nil, apperr.ErrInternal
	}

	var ack lobbyMessageAck
	var event *events.ChatMessageCreated
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		senderID, err := m.lobbySender.LockCurrentCharacter(ctx, tx, p)
		if err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		inserted, err := q.InsertLobbyMessage(ctx, sqlcgen.InsertLobbyMessageParams{
			SenderCharacterID: senderID,
			ClientMsgID:       clientID,
			Body:              &body,
			CreatedAt:         m.clock.Now().UTC(),
		})
		if db.IsNoRows(err) {
			existing, err := q.FindLobbyMessageByClientID(ctx, sqlcgen.FindLobbyMessageByClientIDParams{
				SenderCharacterID: senderID, ClientMsgID: clientID, Body: &body,
			})
			if db.IsNoRows(err) {
				return ErrChatClientIDConflict
			}
			if err != nil {
				return fmt.Errorf("查詢既有大廳訊息: %w", err)
			}
			ack, event = newLobbyMessageAck(existing.ID, existing.CreatedAt), nil
			return nil
		}
		if err != nil {
			return fmt.Errorf("儲存大廳訊息: %w", err)
		}

		senders, err := q.FindActorProfilesByIDs(ctx, []uuid.UUID{senderID})
		if err != nil {
			return fmt.Errorf("查詢大廳訊息發送角色: %w", err)
		}
		if len(senders) != 1 {
			return apperr.ErrInternal
		}
		sender := senders[0]
		result := newLobbyMessageAck(inserted.ID, inserted.CreatedAt)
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
			ID: ack.MessageID, Room: lobbyRoom, Type: events.TypeChatMessageCreated, Data: *event, TS: ack.CreatedAt,
		})
	}
	return &ack, nil
}

func newLobbyMessageAck(id int64, createdAt time.Time) lobbyMessageAck {
	return lobbyMessageAck{MessageID: strconv.FormatInt(id, 10), CreatedAt: createdAt.UTC()}
}

func (m *Module) listLobbyMessages(ctx context.Context) (page.Page[events.ChatMessageCreated], error) {
	rows, err := sqlcgen.New(m.pool).ListRecentLobbyMessages(ctx, m.clock.Now().UTC().Add(-lobbyRetention))
	if err != nil {
		return page.Page[events.ChatMessageCreated]{}, fmt.Errorf("讀取大廳歷史: %w", err)
	}
	items := make([]events.ChatMessageCreated, len(rows))
	for i, row := range rows {
		ack := newLobbyMessageAck(row.ID, row.CreatedAt)
		items[len(rows)-1-i] = events.ChatMessageCreated{
			MessageID: ack.MessageID, Body: *row.Body, CreatedAt: ack.CreatedAt,
			Sender: events.ChatSender{ID: row.SenderID, Name: row.SenderName, JobClassID: row.JobClassID, Level: row.Level},
		}
	}
	return page.Page[events.ChatMessageCreated]{Items: items}, nil
}
