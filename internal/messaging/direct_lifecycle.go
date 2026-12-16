// 用途：私訊離開和帳號合併時，保留雙方的永久禁止關係。
package messaging

import (
	"bytes"
	"context"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

const (
	directPrefix    = "direct"
	directRetention = 7 * 24 * time.Hour
)

func directRoomName(id uuid.UUID) string { return directPrefix + ":" + id.String() }

func roomChanged(account, id uuid.UUID) realtime.Event {
	return realtime.ToRoom(realtime.AccountRoom(account), events.TypeDirectRoomChanged, events.DirectRoomChanged{RoomID: id})
}

type directSide struct {
	character, peer *uuid.UUID
	left, peerLeft  bool
}

func participant(r sqlcgen.MessagingDirectRoom, id uuid.UUID) (directSide, bool) {
	if r.LowAccountID != nil && *r.LowAccountID == id {
		return directSide{r.LowCharacterID, r.HighAccountID, r.LowLeft, r.HighLeft}, true
	}
	if r.HighAccountID != nil && *r.HighAccountID == id {
		return directSide{r.HighCharacterID, r.LowAccountID, r.HighLeft, r.LowLeft}, true
	}
	return directSide{}, false
}

// 雙向開聊都依相同帳號順序建立配對。
func ensureDirectPair(ctx context.Context, q *sqlcgen.Queries, a, b, ca, cb uuid.UUID, now time.Time) (sqlcgen.MessagingDirectRoom, bool, error) {
	if bytes.Compare(a[:], b[:]) > 0 {
		a, b = b, a
		ca, cb = cb, ca
	}
	id, err := uuid.NewV7()
	if err != nil {
		return sqlcgen.MessagingDirectRoom{}, false, err
	}
	n, err := q.InsertDirectRoom(ctx, sqlcgen.InsertDirectRoomParams{
		ID: id, LowAccount: a, HighAccount: b, LowCharacter: ca, HighCharacter: cb, UpdatedAt: now,
	})
	if err != nil {
		return sqlcgen.MessagingDirectRoom{}, false, err
	}
	r, err := q.LockDirectPair(ctx, sqlcgen.LockDirectPairParams{LowAccount: a, HighAccount: b})
	return r, n == 1, err
}

// 房間已依 ID 鎖定。同帳號的離開狀態與撤銷事件分別整批寫入。
func (m *Module) leaveLockedDirect(ctx context.Context, tx db.Tx, rooms []sqlcgen.MessagingDirectRoom, account uuid.UUID) error {
	var ids []uuid.UUID
	var changes []realtime.Event
	for _, r := range rooms {
		side, ok := participant(r, account)
		change, err := canLeaveDirect(side, ok)
		if err != nil {
			return err
		}
		if !change {
			continue
		}
		ids = append(ids, r.ID)
		changes = append(changes, roomChanged(account, r.ID),
			realtime.RevokeSubscriptions(account, realtime.SubscriptionRevoked{Room: directRoomName(r.ID)}))
		if !side.peerLeft && side.peer != nil {
			changes = append(changes, roomChanged(*side.peer, r.ID))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	n, err := sqlcgen.New(tx).LeaveDirectRooms(ctx, sqlcgen.LeaveDirectRoomsParams{RoomIds: ids, AccountID: account})
	if err != nil {
		return err
	}
	if n != int64(len(ids)) {
		return ErrDirectNotFound
	}
	return m.outbox.Enqueue(ctx, tx, changes...)
}

// LeaveDirectRooms 由已鎖定帳號的身分交易呼叫，讓對方保留唯讀歷史。
func (m *Module) LeaveDirectRooms(ctx context.Context, tx db.Tx, accountID uuid.UUID) error {
	rooms, err := sqlcgen.New(tx).LockAccountDirectRooms(ctx, []uuid.UUID{accountID})
	if err != nil {
		return err
	}
	return m.leaveLockedDirect(ctx, tx, rooms, accountID)
}

// 已鎖定的房間不能消失，但對方可能在每次等鎖時再次合併。
// 每次取得新鎖都要用下一份快照確認有沒有新繼承的禁止關係。
func lockMergeRooms(ctx context.Context, q *sqlcgen.Queries, accounts []uuid.UUID) ([]sqlcgen.MessagingDirectRoom, error) {
	locked := 0
	for {
		rooms, err := q.LockAccountDirectRooms(ctx, accounts)
		if err != nil || len(rooms) == locked {
			return rooms, err
		}
		locked = len(rooms)
	}
}

func (m *Module) mergeDirectRooms(ctx context.Context, tx db.Tx, source, target uuid.UUID) error {
	q := sqlcgen.New(tx)
	rooms, err := lockMergeRooms(ctx, q, []uuid.UUID{source, target})
	if err != nil {
		return err
	}
	var sourceRooms, targetRooms []sqlcgen.MessagingDirectRoom
	peers := make(map[uuid.UUID]bool)
	for _, r := range rooms {
		if side, ok := participant(r, source); ok {
			sourceRooms = append(sourceRooms, r)
			if side.peer != nil && *side.peer != target {
				peers[*side.peer] = true
			}
		}
	}
	for _, r := range rooms {
		if side, ok := participant(r, target); ok && side.peer != nil && peers[*side.peer] {
			targetRooms = append(targetRooms, r)
			delete(peers, *side.peer)
		}
	}
	if err := m.leaveLockedDirect(ctx, tx, sourceRooms, source); err != nil {
		return err
	}
	if err := m.leaveLockedDirect(ctx, tx, targetRooms, target); err != nil || len(peers) == 0 {
		return err
	}

	// 只為沒有對話的組合新增禁止關係，不移轉角色或歷史。
	bans := sqlcgen.InheritDirectBansParams{Target: target, UpdatedAt: m.clock.Now().UTC()}
	for peer := range peers {
		id, err := uuid.NewV7()
		if err != nil {
			return err
		}
		bans.Peers = append(bans.Peers, peer)
		bans.RoomIds = append(bans.RoomIds, id)
	}
	return q.InheritDirectBans(ctx, bans)
}
