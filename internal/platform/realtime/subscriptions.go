// 用途：管理房間訂閱、私密房間的訂閱限流與授權版本、撤銷與事件排入佇列。

package realtime

import (
	"context"
	"strconv"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

type roomSubscription struct {
	version uint64
	afterID int64
}

func (g *Gateway) subscribeLocked(c *clientConn, room string, afterID int64) {
	c.roomVersion++
	c.rooms[room] = roomSubscription{version: c.roomVersion, afterID: afterID}
	if g.rooms[room] == nil {
		g.rooms[room] = make(map[uuid.UUID]*clientConn)
	}
	g.rooms[room][c.id] = c
}

func (g *Gateway) unsubscribeLocked(c *clientConn, room string) {
	if _, exists := c.rooms[room]; !exists {
		return
	}
	delete(c.rooms, room)
	if set := g.rooms[room]; set != nil {
		delete(set, c.id)
		if len(set) == 0 {
			delete(g.rooms, room)
		}
	}
}

func (g *Gateway) enqueueRoomEvent(room, eventID string, payload []byte) {
	id, err := strconv.ParseInt(eventID, 10, 64)
	g.mu.RLock()
	defer g.mu.RUnlock()
	for _, c := range g.rooms[room] {
		frame := outboundFrame{payload: payload}
		if !IsPublicRoom(room) {
			sub := c.rooms[room]
			// 其他實例可能在新成員已訂閱後，才發布成員加入前送出的訊息。
			if sub.afterID > 0 && (err != nil || id <= sub.afterID) {
				continue
			}
			frame.room, frame.version = room, sub.version
		}
		g.enqueueToConn(c, frame)
	}
}

// revokeAccountSubscriptions 移除指定帳號所有連線中命中 revoked 條件的私密訂閱，並回傳該帳號目前連線清單。
func (g *Gateway) revokeAccountSubscriptions(accountID uuid.UUID, eventID string, revoked SubscriptionRevoked) []*clientConn {
	ownAccountRoom := AccountRoom(accountID)

	g.mu.Lock()
	defer g.mu.Unlock()
	// 快速通道與 outbox 可能先後抵達，重複事件不可再收回新訂閱。舊版無 ID 時逐筆處理。
	if eventID != "" && !g.subscriptionRevocations.remember(eventID) {
		return nil
	}
	set := g.byAccount[accountID]
	targets := make([]*clientConn, 0, len(set))
	for _, c := range set {
		targets = append(targets, c)
		c.subscriptionEpoch++
		for room := range c.rooms {
			if IsPublicRoom(room) || room == ownAccountRoom {
				continue
			}
			if revoked.Matches(room) {
				g.unsubscribeLocked(c, room)
			}
		}
	}
	return targets
}

// stripAllPrivateSubscriptionsLocked 沿用 Gateway.mu，收回私密訂閱並使先前授權結果失效。
func (g *Gateway) stripAllPrivateSubscriptionsLocked() []resyncTarget {
	conns := make([]resyncTarget, 0, len(g.conns))
	for _, c := range g.conns {
		c.principalMu.Lock()
		version := c.beginPrincipalVerificationLocked()
		p := c.principal
		if c.sessionToken == "" {
			c.finishPrincipalVerificationLocked()
		}
		c.principalMu.Unlock()
		conns = append(conns, resyncTarget{conn: c, principalVersion: version})
		c.subscriptionEpoch++
		ownAccountRoom := ""
		if p.HasSession() {
			ownAccountRoom = AccountRoom(p.AccountID)
		}
		for room := range c.rooms {
			if IsPublicRoom(room) || (ownAccountRoom != "" && room == ownAccountRoom) {
				continue
			}
			g.unsubscribeLocked(c, room)
		}
	}
	return conns
}

func (g *Gateway) handleSubscribe(c *clientConn, frame ClientFrame) {
	room := frame.Room
	if room == "" {
		g.sendError(c, frame.Ref, apperr.ErrValidation)
		return
	}
	if IsPublicRoom(room) {
		if err := g.trySubscribe(c, room, 0, 0); err != nil {
			g.sendError(c, frame.Ref, err)
			return
		}
		g.sendAck(c, frame.Ref, nil)
		return
	}

	prefix, roomID, ok := SplitRoom(room)
	if !ok || prefix == RoomPrefixAccount {
		g.sendError(c, frame.Ref, apperr.ErrForbidden)
		return
	}
	auth, exists := g.authorizers[prefix]
	if !exists {
		g.sendError(c, frame.Ref, apperr.ErrForbidden)
		return
	}

	waitCtx, waitCancel := context.WithTimeout(c.ctx, authorizeTimeout)
	epoch, p, ok := g.waitVerifiedSubscriptionSnapshot(waitCtx, c)
	waitCancel()
	if !ok {
		if c.closeCode.Load() == 0 && c.ctx.Err() == nil && !g.isClosing() {
			g.sendError(c, frame.Ref, apperr.ErrSessionVerifying)
		}
		return
	}
	// 私密房間授權會查資料庫，已登入者先依帳號扣訂閱額度；匿名的授權不查資料庫，不限流。
	if p.HasSession() && g.limiter != nil {
		dec, err := g.limiter.Allow(c.ctx, ratelimit.WSSubscribe, "a:"+p.AccountID.String())
		if err != nil {
			g.sendError(c, frame.Ref, err)
			return
		}
		if !dec.Allowed {
			g.sendError(c, frame.Ref, apperr.ErrRateLimited.WithRetryAfter(dec.RetryAfter))
			return
		}
	}
	if p.HasSession() {
		fresh, err := g.verifySession(c, p)
		if err != nil {
			g.sendError(c, frame.Ref, err)
			return
		}
		p = fresh
	}
	actx, cancel := context.WithTimeout(c.ctx, authorizeTimeout)
	access, err := auth.Authorize(actx, p, roomID)
	cancel()
	if err != nil {
		g.sendError(c, frame.Ref, err)
		return
	}
	if !access.Allowed {
		if !p.HasSession() {
			g.sendError(c, frame.Ref, apperr.ErrSessionRequired)
			return
		}
		g.sendError(c, frame.Ref, apperr.ErrForbidden)
		return
	}

	if err := g.trySubscribe(c, room, epoch, access.AfterID); err != nil {
		g.sendError(c, frame.Ref, err)
		return
	}
	g.sendAck(c, frame.Ref, nil)
}

func (g *Gateway) waitVerifiedSubscriptionSnapshot(ctx context.Context, c *clientConn) (uint64, principal.Principal, bool) {
	for c.waitPrincipalVerification(ctx) {
		g.mu.RLock()
		if g.closing || c.closeCode.Load() != 0 {
			g.mu.RUnlock()
			return 0, principal.Principal{}, false
		}
		c.principalMu.RLock()
		if c.principalPending != nil {
			c.principalMu.RUnlock()
			g.mu.RUnlock()
			continue
		}
		epoch := c.subscriptionEpoch
		p := c.principal
		c.principalMu.RUnlock()
		g.mu.RUnlock()
		return epoch, p, true
	}
	return 0, principal.Principal{}, false
}

func (g *Gateway) trySubscribe(c *clientConn, room string, epoch uint64, afterID int64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, registered := g.conns[c.id]; !registered || c.closeCode.Load() != 0 {
		return apperr.ErrSessionRequired
	}
	if !IsPublicRoom(room) {
		c.principalMu.RLock()
		verifying := c.principalPending != nil
		c.principalMu.RUnlock()
		// 身分仍在重驗時結果未知，先回可重試；重驗完成而訂閱版本改變，代表這次授權結果已作廢
		if verifying {
			return apperr.ErrSessionVerifying
		}
		if c.subscriptionEpoch != epoch {
			return apperr.ErrForbidden
		}
	}
	if previous, already := c.rooms[room]; already {
		if afterID > previous.afterID {
			g.subscribeLocked(c, room, afterID)
		}
		return nil
	}
	if len(c.rooms) >= g.maxRoomsPerConn {
		return apperr.ErrRateLimited
	}
	g.subscribeLocked(c, room, afterID)
	return nil
}

func (g *Gateway) handleUnsubscribe(c *clientConn, frame ClientFrame) {
	room := frame.Room
	if room == "" {
		g.sendError(c, frame.Ref, apperr.ErrValidation)
		return
	}
	p := c.getPrincipal()
	ownAccountRoom := ""
	if p.HasSession() {
		ownAccountRoom = AccountRoom(p.AccountID)
	}
	if room != RoomBroadcast && (ownAccountRoom == "" || room != ownAccountRoom) {
		g.mu.Lock()
		if _, registered := g.conns[c.id]; registered {
			g.unsubscribeLocked(c, room)
		}
		g.mu.Unlock()
	}
	g.sendAck(c, frame.Ref, nil)
}
