// 用途：管理連線的發送佇列、心跳、身分版本與關閉狀態。

package realtime

import (
	"context"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func (g *Gateway) enqueueToConn(c *clientConn, frame outboundFrame) {
	if c.ctx.Err() != nil || c.closeCode.Load() != 0 {
		return
	}
	select {
	case c.sendCh <- frame:
	default:
		if g.metrics != nil {
			g.metrics.ObserveWSSendBufferFull()
		}
		c.closeWith(CloseSendBufferFull, "送出緩衝已滿")
	}
}

func (g *Gateway) writeLoop(c *clientConn) {
	for {
		select {
		case <-c.closingCh:
			return
		case <-c.ctx.Done():
			return
		case msg := <-c.sendCh:
			if c.closeCode.Load() != 0 {
				return
			}
			if msg.room != "" {
				g.mu.RLock()
				sub, subscribed := c.rooms[msg.room]
				g.mu.RUnlock()
				if !subscribed || sub.version != msg.version {
					continue
				}
			}
			wctx, cancel := context.WithTimeout(c.ctx, writeFrameTimeout)
			err := c.ws.Write(wctx, websocket.MessageText, msg.payload)
			cancel()
			if err != nil {
				c.recordCloseFromErr(err)
				c.cancel()
				return
			}
		}
	}
}

func (g *Gateway) pingLoop(c *clientConn) {
	ticker := time.NewTicker(g.pingInterval)
	defer ticker.Stop()
	for {
		select {
		case <-c.closingCh:
			return
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			if c.closeCode.Load() != 0 {
				return
			}
			pctx, cancel := context.WithTimeout(c.ctx, g.pongTimeout)
			err := c.ws.Ping(pctx)
			cancel()
			if err != nil {
				c.recordCloseFromErr(err)
				c.closeWith(websocket.StatusGoingAway, "心跳逾時")
				return
			}
			g.onPong(c)
		}
	}
}

func (g *Gateway) onPong(c *clientConn) {
	limit := g.maxAnonConnsPerIP
	if c.getPrincipal().HasSession() {
		limit = g.maxConnsPerAccount
	}
	if !g.connLimiter.Acquire(c.ctx, c.limitBucket, c.id.String(), limit) {
		c.closeWith(CloseSendBufferFull, "連線數超過上限，請重新連線")
		return
	}

	p := c.getPrincipal()
	if p.HasSession() {
		now := g.clock.Now()
		if now.Sub(c.lastSessionVerify) >= g.sessionVerifyInterval {
			c.principalMu.Lock()
			version := c.beginPrincipalVerificationLocked()
			c.principalMu.Unlock()
			rctx, rcancel := context.WithTimeout(c.ctx, touchTimeout)
			resolved, err := g.resolver.Resolve(rctx, c.sessionToken)
			rcancel()
			if c.ctx.Err() != nil || c.closeCode.Load() != 0 {
				return
			}
			c.principalMu.Lock()
			if c.principalVersion != version {
				c.principalMu.Unlock()
				if !c.waitPrincipalVerification(c.ctx) {
					return
				}
				p = c.getPrincipal()
			} else {
				switch {
				case err != nil:
					g.logger.WarnContext(c.ctx, "WebSocket 心跳驗證 session 失敗", slog.Any("error", err))
					c.closeWith(websocket.StatusTryAgainLater, "暫時無法驗證工作階段，請重新連線")
				case !resolved.HasSession() || resolved.AccountID != p.AccountID || resolved.SessionID != p.SessionID:
					c.closeWith(CloseSessionRevoked, "工作階段已失效")
				default:
					c.principal = resolved
					p = resolved
				}
				c.finishPrincipalVerificationLocked()
				c.principalMu.Unlock()
				if c.closeCode.Load() != 0 {
					return
				}
			}
			c.lastSessionVerify = now
		}
		tctx, cancel := context.WithTimeout(c.ctx, touchTimeout)
		if _, err := g.resolver.Touch(tctx, p.SessionID); err != nil {
			g.logger.WarnContext(c.ctx, "WebSocket 心跳延展 session 失敗",
				slog.String("account_id", p.AccountID.String()),
				slog.Any("error", err),
			)
		}
		cancel()
	}

	if g.presence != nil {
		pctx, cancel := context.WithTimeout(c.ctx, presenceTimeout)
		if err := g.presence.Renew(pctx, c.id, p.SessionID); err != nil {
			g.logger.WarnContext(c.ctx, "續租在線狀態失敗", slog.Any("error", err))
		}
		cancel()
	}
}

type outboundFrame struct {
	payload []byte
	room    string
	version uint64
}

type clientConn struct {
	id                uuid.UUID
	ws                *websocket.Conn
	sessionToken      string
	limitBucket       string
	sendCh            chan outboundFrame
	rooms             map[string]roomSubscription // 由 Gateway.mu 保護
	roomVersion       uint64                      // 由 Gateway.mu 保護，重新訂閱會使用新版本
	subscriptionEpoch uint64                      // 由 Gateway.mu 保護，撤銷後不能沿用先前的授權結果
	closingCh         chan struct{}
	lastSessionVerify time.Time // 只由 pingLoop 的單一 goroutine 存取
	// 解析 session 前的重新同步版本與帳號撤銷次數，登記時比對
	resyncSeen             uint64
	accountRevocationsSeen uint64

	ctx    context.Context
	cancel context.CancelFunc

	principalMu      sync.RWMutex
	principal        principal.Principal
	principalVersion uint64        // 開始驗證時遞增，較早的查詢不能套用結果
	principalPending chan struct{} // 非 nil 表示目前版本尚未完成驗證，由 principalMu 保護

	closeOnce sync.Once
	closeCode atomic.Int64
}

func (c *clientConn) beginPrincipalVerificationLocked() uint64 {
	if c.principalPending != nil {
		// 驗證被取代時也喚醒等候者，讓它改等目前版本。
		close(c.principalPending)
	}
	c.principalVersion++
	c.principalPending = make(chan struct{})
	return c.principalVersion
}

func (c *clientConn) finishPrincipalVerificationLocked() {
	close(c.principalPending)
	c.principalPending = nil
}

func (c *clientConn) waitPrincipalVerification(ctx context.Context) bool {
	for {
		if ctx.Err() != nil || c.ctx.Err() != nil || c.closeCode.Load() != 0 {
			return false
		}
		c.principalMu.RLock()
		pending := c.principalPending
		c.principalMu.RUnlock()
		if pending == nil {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-c.ctx.Done():
			return false
		case <-c.closingCh:
			return false
		case <-pending:
		}
	}
}

func (c *clientConn) getPrincipal() principal.Principal {
	c.principalMu.RLock()
	p := c.principal
	c.principalMu.RUnlock()
	return p
}

func (c *clientConn) closeWith(code websocket.StatusCode, reason string) {
	c.closeOnce.Do(func() {
		c.closeCode.CompareAndSwap(0, int64(code))
		if c.closingCh != nil {
			close(c.closingCh)
		}
		// 非同步送出 Close frame 再取消連線 context，避免對端未讀取時阻塞事件派送迴圈或批次關機流程。
		go func() {
			_ = c.ws.Close(code, reason)
			c.cancel()
		}()
	})
}

func (c *clientConn) finishAfterRead() {
	c.closeOnce.Do(func() {
		c.closeCode.CompareAndSwap(0, int64(websocket.StatusNormalClosure))
		if c.closingCh != nil {
			close(c.closingCh)
		}
		_ = c.ws.CloseNow()
	})
	c.cancel()
}

func (c *clientConn) recordCloseFromErr(err error) {
	if code := websocket.CloseStatus(err); code > 0 {
		c.closeCode.CompareAndSwap(0, int64(code))
	}
}

func (c *clientConn) recordedCloseCode() int {
	if code := c.closeCode.Load(); code > 0 {
		return int(code)
	}
	return int(websocket.StatusNormalClosure)
}
