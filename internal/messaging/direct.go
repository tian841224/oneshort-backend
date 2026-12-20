// 用途：以帳號取得私訊房間，序列化發言、已讀與離開操作。
package messaging

import (
	"context"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (m *Module) peerAccount(ctx context.Context, q db.Querier, character uuid.UUID) (uuid.UUID, error) {
	id, ok, err := m.sessions.FindDirectPeer(ctx, q, character)
	if err != nil {
		return uuid.Nil, err
	}
	if !ok {
		return uuid.Nil, ErrDirectNotFound
	}
	return id, nil
}

func (m *Module) authorizeDirectReplay(ctx context.Context, p principal.Principal, character uuid.UUID) error {
	return m.tx.RunReadOnly(ctx, func(ctx context.Context, tx db.Tx) error {
		caller, err := m.sessions.GetCurrentPrincipal(ctx, tx, p)
		if err != nil {
			return err
		}
		peer, err := m.peerAccount(ctx, tx, character)
		if err != nil {
			return err
		}
		if err := canOpenDirect(caller, peer); err != nil {
			return err
		}
		active, err := sqlcgen.New(tx).HasOpenDirectPair(ctx, sqlcgen.HasOpenDirectPairParams{Caller: p.AccountID, Peer: peer})
		if err != nil {
			return err
		}
		if !active {
			return ErrDirectClosed
		}
		return nil
	})
}

func (m *Module) openDirect(ctx context.Context, p principal.Principal, character uuid.UUID) (directCard, error) {
	var card directCard
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		peer, err := m.peerAccount(ctx, tx, character)
		if err != nil {
			return err
		}
		caller, err := m.sessions.LockSessionWithAccounts(ctx, tx, p, []uuid.UUID{peer})
		if err != nil {
			return err
		}
		if err := canOpenDirect(caller, peer); err != nil {
			return err
		}
		// 等鎖期間角色可能已停用，重新確認對象所屬帳號。
		current, err := m.peerAccount(ctx, tx, character)
		if err != nil {
			return err
		}
		if peer != current {
			return ErrDirectNotFound
		}
		q := sqlcgen.New(tx)
		room, created, err := ensureDirectPair(ctx, q, p.AccountID, peer, caller.CharacterID, character, m.clock.Now().UTC())
		if err != nil {
			return err
		}
		side, ok := participant(room, p.AccountID)
		if err := canUseDirect(side, ok, true); err != nil {
			return err
		}
		if created {
			if err := m.outbox.Enqueue(ctx, tx, roomChanged(p.AccountID, room.ID), roomChanged(peer, room.ID)); err != nil {
				return err
			}
		}
		rows, err := q.ListDirectRooms(ctx, sqlcgen.ListDirectRoomsParams{AccountID: p.AccountID, RoomID: &room.ID, PageLimit: 1, Cutoff: m.clock.Now().UTC().Add(-directRetention)})
		if err != nil {
			return err
		}
		if len(rows) != 1 {
			return ErrDirectNotFound
		}
		card = directCardFrom(rows[0])
		return nil
	})
	if err != nil {
		return directCard{}, err
	}
	return card, nil
}

func findDirect(ctx context.Context, q *sqlcgen.Queries, account, room uuid.UUID) (directSide, error) {
	r, err := q.FindDirectRoom(ctx, sqlcgen.FindDirectRoomParams{ID: room, AccountID: account})
	if db.IsNoRows(err) {
		return directSide{}, ErrDirectNotFound
	}
	if err != nil {
		return directSide{}, err
	}
	side, ok := participant(r, account)
	return side, canUseDirect(side, ok, false)
}

func lockRoom(ctx context.Context, tx db.Tx, account, room uuid.UUID) (sqlcgen.MessagingDirectRoom, error) {
	r, err := sqlcgen.New(tx).LockDirectRoom(ctx, sqlcgen.LockDirectRoomParams{ID: room, AccountID: account})
	if db.IsNoRows(err) {
		return r, ErrDirectNotFound
	}
	return r, err
}

func (m *Module) lockDirectSender(ctx context.Context, tx db.Tx, p principal.Principal, id uuid.UUID) (uuid.UUID, uuid.UUID, error) {
	initial, err := findDirect(ctx, sqlcgen.New(tx), p.AccountID, id)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	if initial.peerLeft || initial.peer == nil {
		return uuid.Nil, uuid.Nil, ErrDirectClosed
	}
	peer := *initial.peer
	_, err = m.sessions.LockSessionWithAccounts(ctx, tx, p, []uuid.UUID{peer})
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	room, err := lockRoom(ctx, tx, p.AccountID, id)
	if err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	side, ok := participant(room, p.AccountID)
	if err := canUseDirect(side, ok, true); err != nil {
		return uuid.Nil, uuid.Nil, err
	}
	for _, account := range []uuid.UUID{p.AccountID, peer} {
		active, err := m.sessions.HasDirectCharacter(ctx, tx, account)
		if err != nil {
			return uuid.Nil, uuid.Nil, err
		}
		if !active {
			return uuid.Nil, uuid.Nil, ErrDirectClosed
		}
	}
	// 發言身分固定為建立房間時的角色，不透露切換後的其他角色。
	return *side.character, peer, nil
}

func (m *Module) leaveDirect(ctx context.Context, p principal.Principal, id uuid.UUID) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		if _, err := m.sessions.LockSession(ctx, tx, p); err != nil {
			return err
		}
		room, err := lockRoom(ctx, tx, p.AccountID, id)
		if err != nil {
			return err
		}
		return m.leaveLockedDirect(ctx, tx, []sqlcgen.MessagingDirectRoom{room}, p.AccountID)
	})
}

func (m *Module) markDirectRead(ctx context.Context, p principal.Principal, id uuid.UUID, message int64) error {
	return m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		if _, err := m.sessions.LockSession(ctx, tx, p); err != nil {
			return err
		}
		room, err := lockRoom(ctx, tx, p.AccountID, id)
		if err != nil {
			return err
		}
		side, ok := participant(room, p.AccountID)
		// 對方離開後不能再發言，但仍可把留下的訊息標為已讀。
		if err := canUseDirect(side, ok, false); err != nil {
			return err
		}
		n, err := sqlcgen.New(tx).MarkDirectRead(ctx, sqlcgen.MarkDirectReadParams{
			AccountID: p.AccountID, RoomID: id, MessageID: message, Cutoff: m.clock.Now().UTC().Add(-directRetention),
		})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrDirectNotFound
		}
		return m.outbox.Enqueue(ctx, tx, roomChanged(p.AccountID, id))
	})
}
