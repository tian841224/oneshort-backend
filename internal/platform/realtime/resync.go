// 用途：收回私密訂閱並以單一背景工作重新驗證連線身分。

package realtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"sync"

	"github.com/coder/websocket"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type resyncRequest struct {
	ctx     context.Context
	version uint64
	conns   []resyncTarget
}

type resyncTarget struct {
	conn             *clientConn
	principalVersion uint64
}

// HandleResync 清空 session 快取並同步收回私密訂閱，再排入背景驗證，讓接收迴圈可繼續處理訊息。
// 重疊請求取消前批，只保留最新批次；過時的驗證結果不能更新身分或送出 system.resync。
// ctx 必須與服務同生命週期（不可傳入單次請求的短生命週期 context）；ctx 取消時會中止背景驗證，並以 1013 關閉尚未完成驗證的連線。
func (g *Gateway) HandleResync(ctx context.Context) {
	if g.isClosing() || ctx.Err() != nil {
		return
	}
	// 先清快取再更新版本：還能解析到舊身分的握手，不是列入本批重驗，就是在登記時發現版本改變。
	if g.onResetSessions != nil {
		g.onResetSessions()
	}

	g.mu.Lock()
	if g.closing {
		g.mu.Unlock()
		return
	}
	g.resyncVersion++
	version := g.resyncVersion
	if g.resyncCancel != nil {
		g.resyncCancel()
	}
	g.resyncPending = nil
	conns := g.stripAllPrivateSubscriptionsLocked()
	if ctx.Err() != nil {
		g.mu.Unlock()
		g.closeUnverifiedResyncTargets(resyncRequest{version: version, conns: conns})
		return
	}
	g.resyncPending = &resyncRequest{ctx: ctx, version: version, conns: conns}
	if !g.resyncRunning {
		g.resyncRunning = true
		g.wg.Add(1)
		go g.runResync()
	}
	g.mu.Unlock()
}

func (g *Gateway) runResync() {
	defer g.wg.Done()
	for {
		g.mu.Lock()
		request := g.resyncPending
		if request == nil || g.closing {
			g.resyncRunning = false
			g.mu.Unlock()
			return
		}
		g.resyncPending = nil
		ctx, cancel := context.WithCancel(request.ctx)
		g.resyncCancel = cancel
		g.mu.Unlock()

		g.resolveResync(ctx, *request)
		cancel()
		g.mu.Lock()
		if request.version == g.resyncVersion {
			g.resyncCancel = nil
		}
		g.mu.Unlock()
	}
}

func (g *Gateway) resolveResync(ctx context.Context, request resyncRequest) {
	conns := request.conns
	if len(conns) == 0 {
		return
	}
	defer g.closeUnverifiedResyncTargets(request)

	// 依 sessionToken 去重，避免同一 session 多條分頁重複查詢資料庫。
	type tokenGroup struct {
		token string
		conns []resyncTarget
	}
	byToken := make(map[string]*tokenGroup)
	var alive []*clientConn
	for _, target := range conns {
		c := target.conn
		if c.sessionToken == "" {
			alive = append(alive, c)
			continue
		}
		grp, ok := byToken[c.sessionToken]
		if !ok {
			grp = &tokenGroup{token: c.sessionToken}
			byToken[c.sessionToken] = grp
		}
		grp.conns = append(grp.conns, target)
	}

	if len(byToken) > 0 {
		sem := make(chan struct{}, resyncResolveMax)
		var (
			wg      sync.WaitGroup
			aliveMu sync.Mutex
		)
	resolveGroups:
		for _, grp := range byToken {
			if ctx.Err() != nil {
				break
			}
			select {
			case <-ctx.Done():
				break resolveGroups
			case sem <- struct{}{}:
			}
			wg.Add(1)
			go func(grp *tokenGroup) {
				defer wg.Done()
				defer func() { <-sem }()

				rctx, cancel := context.WithTimeout(ctx, resyncResolveTO)
				resolved, err := g.resolver.Resolve(rctx, grp.token)
				cancel()
				if ctx.Err() != nil {
					return
				}
				if err != nil {
					g.logger.WarnContext(ctx, "resync 重新解析 session 失敗，要求重新連線", slog.Any("error", err))
				}
				for _, target := range grp.conns {
					if g.completeResyncTarget(ctx, request.version, target, resolved, err) {
						aliveMu.Lock()
						alive = append(alive, target.conn)
						aliveMu.Unlock()
					}
				}
			}(grp)
		}
		wg.Wait()
	}
	if ctx.Err() != nil {
		return
	}

	resyncFrame, err := json.Marshal(WireEvent{
		ID:   "",
		Room: "",
		Type: EventSystemResync,
		Data: json.RawMessage("{}"),
		TS:   g.clock.Now().UTC(),
	})
	if err != nil {
		return
	}
	for _, c := range alive {
		for c.waitPrincipalVerification(ctx) {
			g.mu.RLock()
			if request.version != g.resyncVersion || g.closing || ctx.Err() != nil {
				g.mu.RUnlock()
				return
			}
			c.principalMu.RLock()
			if c.principalPending != nil {
				c.principalMu.RUnlock()
				g.mu.RUnlock()
				continue
			}
			g.enqueueToConn(c, outboundFrame{payload: resyncFrame})
			c.principalMu.RUnlock()
			g.mu.RUnlock()
			break
		}
	}
}

// closeUnverifiedResyncTargets 關閉本批尚未完成驗證的連線並釋放等待，不改動後續批次或心跳的驗證。
func (g *Gateway) closeUnverifiedResyncTargets(request resyncRequest) {
	g.mu.RLock()
	defer g.mu.RUnlock()
	if request.version != g.resyncVersion || g.closing {
		return
	}
	for _, target := range request.conns {
		c := target.conn
		c.principalMu.Lock()
		if c.principalVersion == target.principalVersion && c.principalPending != nil {
			c.closeWith(websocket.StatusTryAgainLater, "暫時無法驗證工作階段，請重新連線")
			c.finishPrincipalVerificationLocked()
		}
		c.principalMu.Unlock()
	}
}

func (g *Gateway) completeResyncTarget(ctx context.Context, version uint64, target resyncTarget, resolved principal.Principal, resolveErr error) bool {
	c := target.conn
	for {
		g.mu.RLock()
		if version != g.resyncVersion || g.closing || ctx.Err() != nil || c.closeCode.Load() != 0 {
			g.mu.RUnlock()
			return false
		}
		c.principalMu.Lock()
		if c.principalVersion != target.principalVersion {
			pending := c.principalPending != nil
			c.principalMu.Unlock()
			g.mu.RUnlock()
			if pending {
				if !c.waitPrincipalVerification(ctx) {
					return false
				}
				continue
			}
			return c.closeCode.Load() == 0
		}
		switch {
		case resolveErr != nil:
			c.closeWith(websocket.StatusTryAgainLater, "暫時無法驗證工作階段，請重新連線")
		case !resolved.HasSession() || resolved.AccountID != c.principal.AccountID || resolved.SessionID != c.principal.SessionID:
			c.closeWith(CloseSessionRevoked, "工作階段已失效")
		default:
			c.principal = resolved
		}
		c.finishPrincipalVerificationLocked()
		c.principalMu.Unlock()
		g.mu.RUnlock()
		return c.closeCode.Load() == 0
	}
}
