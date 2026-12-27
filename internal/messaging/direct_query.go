// 用途：依同一份身分快照讀取私訊清單、歷史與訂閱資格。
package messaging

import (
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

type directCard struct {
	ID          uuid.UUID          `json:"id"`
	Peer        *events.ChatSender `json:"peer"`
	PeerLeft    bool               `json:"peer_left"`
	UnreadCount int64              `json:"unread_count"`
	UpdatedAt   time.Time          `json:"updated_at"`
}

func directCardFrom(row sqlcgen.ListDirectRoomsRow) directCard {
	card := directCard{ID: row.ID, PeerLeft: row.PeerLeft, UnreadCount: row.UnreadCount, UpdatedAt: row.UpdatedAt.UTC()}
	if row.PeerID != nil {
		card.Peer = &events.ChatSender{ID: *row.PeerID, PlayerCode: row.PlayerCode, Name: *row.Name, JobClassID: *row.JobClassID, Level: *row.Level}
	}
	return card
}

type directCursor struct {
	UpdatedAt time.Time `json:"updated_at"`
	ID        uuid.UUID `json:"id"`
}

func (c directCursor) Valid() bool { return c.ID != uuid.Nil && !c.UpdatedAt.IsZero() }

func (m *Module) listDirect(ctx context.Context, p principal.Principal, req page.Request[directCursor]) (page.Page[directCard], error) {
	var rows []sqlcgen.ListDirectRoomsRow
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		if _, err := m.sessions.GetCurrentPrincipal(ctx, tx, p); err != nil {
			return err
		}
		params := sqlcgen.ListDirectRoomsParams{
			AccountID: p.AccountID, Cutoff: m.clock.Now().UTC().Add(-directRetention),
			PageLimit: int32(req.Limit + 1), //nolint:gosec // 每頁最多一百筆，另取一筆判斷是否有下一頁
		}
		if req.After != nil {
			params.BeforeTime = &req.After.UpdatedAt
			params.BeforeID = req.After.ID
		}
		var err error
		rows, err = sqlcgen.New(tx).ListDirectRooms(ctx, params)
		return err
	})
	if err != nil {
		return page.Page[directCard]{}, err
	}
	cards := make([]directCard, len(rows))
	for i, r := range rows {
		cards[i] = directCardFrom(r)
	}
	return page.Build(cards, req.Limit, func(r directCard) directCursor { return directCursor{UpdatedAt: r.UpdatedAt, ID: r.ID} })
}

type directMessageCursor struct {
	ID int64 `json:"id"`
}

func (c directMessageCursor) Valid() bool { return c.ID > 0 }

func (m *Module) directHistory(ctx context.Context, p principal.Principal, id uuid.UUID, req page.Request[directMessageCursor]) (page.Page[events.ChatMessageCreated], error) {
	var rows []sqlcgen.ListDirectMessagesRow
	err := m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		if _, err := m.sessions.GetCurrentPrincipal(ctx, tx, p); err != nil {
			return err
		}
		q := sqlcgen.New(tx)
		if _, err := findDirect(ctx, q, p.AccountID, id); err != nil {
			return err
		}
		params := sqlcgen.ListDirectMessagesParams{
			RoomID: id, Cutoff: m.clock.Now().UTC().Add(-directRetention),
			PageLimit: int32(req.Limit + 1), //nolint:gosec // 每頁最多一百筆，另取一筆判斷是否有下一頁
		}
		if req.After != nil {
			params.BeforeID = req.After.ID
		}
		var err error
		rows, err = q.ListDirectMessages(ctx, params)
		return err
	})
	if err != nil {
		return page.Page[events.ChatMessageCreated]{}, err
	}
	result, err := page.Build(rows, req.Limit, func(r sqlcgen.ListDirectMessagesRow) directMessageCursor { return directMessageCursor{ID: r.ID} })
	if err != nil {
		return page.Page[events.ChatMessageCreated]{}, err
	}
	items := make([]events.ChatMessageCreated, len(result.Items))
	for i, r := range result.Items {
		items[len(items)-1-i] = textMessage(sqlcgen.ListRecentLobbyMessagesRow{
			ID: r.ID, Body: r.Body, CreatedAt: r.CreatedAt, SenderID: r.SenderID, SenderName: r.SenderName,
			PlayerCode: r.PlayerCode, JobClassID: r.JobClassID, Level: r.Level,
		})
	}
	return page.Page[events.ChatMessageCreated]{Items: items, NextCursor: result.NextCursor}, nil
}

type directAuthorizer struct{ module *Module }

func (m *Module) Rooms() []realtime.RoomAuthorizer {
	return []realtime.RoomAuthorizer{directAuthorizer{m}}
}
func (directAuthorizer) Prefix() string { return directPrefix }
func (a directAuthorizer) Authorize(ctx context.Context, p principal.Principal, roomID string) (realtime.RoomAccess, error) {
	id, err := uuid.Parse(roomID)
	if err != nil || id == uuid.Nil || roomID != id.String() || !p.HasSession() {
		return realtime.RoomAccess{}, nil
	}
	err = a.module.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		if _, err := a.module.sessions.GetCurrentPrincipal(ctx, tx, p); err != nil {
			return err
		}
		_, err := findDirect(ctx, sqlcgen.New(tx), p.AccountID, id)
		return err
	})
	return realtime.RoomAccess{Allowed: err == nil}, err
}
