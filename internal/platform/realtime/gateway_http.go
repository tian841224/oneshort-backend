// 用途：驗證 WebSocket 升級請求並建立及清理連線。

package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/coder/websocket"
	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// ServeHTTP 處理 GET /ws 的 WebSocket 升級與整個連線生命週期。
func (g *Gateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		g.writeError(w, r, apperr.ErrMethodNotAllowed)
		return
	}
	if g.isClosing() {
		g.writeError(w, r, apperr.Unavailable("SYSTEM_SHUTTING_DOWN", "伺服器正在關閉，請稍後重連"))
		return
	}

	origin := strings.TrimRight(r.Header.Get("Origin"), "/")
	if origin == "" || !slices.Contains(g.allowedOrigins, origin) {
		g.writeError(w, r, apperr.ErrOriginRejected)
		return
	}

	ctx := r.Context()
	ipKey := g.clientIPKey(r)
	decision, err := g.limiter.Allow(ctx, ratelimit.WSConnect, "ip:"+ipKey)
	if err != nil {
		g.writeError(w, r, err)
		return
	}
	if !decision.Allowed {
		g.writeError(w, r, apperr.ErrRateLimited.WithRetryAfter(decision.RetryAfter))
		return
	}
	var (
		p            principal.Principal
		sessionToken string
	)
	g.mu.RLock()
	resyncSeen, accountRevocationsSeen := g.resyncVersion, g.accountRevocations
	g.mu.RUnlock()
	if cookie, err := r.Cookie(sessionCookieName); err == nil && cookie.Value != "" {
		resolved, rerr := g.sessionParser.Resolve(ctx, cookie.Value, ipKey)
		if rerr != nil {
			g.writeError(w, r, rerr)
			return
		}
		if resolved.HasSession() {
			p = resolved
			sessionToken = cookie.Value
		}
	}
	sessionVerifiedAt := g.clock.Now()

	connID, err := uuid.NewV7()
	if err != nil {
		g.writeError(w, r, fmt.Errorf("realtime: 產生連線 ID 失敗: %w", err))
		return
	}

	var (
		limitBucket string
		connLimit   int
	)
	if p.HasSession() {
		limitBucket = "acct:" + p.AccountID.String()
		connLimit = g.maxConnsPerAccount
	} else {
		limitBucket = "ip:" + ipKey
		connLimit = g.maxAnonConnsPerIP
	}
	if !g.connLimiter.Acquire(ctx, limitBucket, connID.String(), connLimit) {
		g.writeError(w, r, apperr.ErrRateLimited)
		return
	}

	ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{
		// Origin 已於升級前嚴格檢查白名單，允許跨子網域前端連線。
		InsecureSkipVerify: true,
	})
	if err != nil {
		g.connLimiter.Release(ctx, limitBucket, connID.String())
		return
	}
	// 讀完才能辨識操作與房間，會員的其他操作由 readLoop 套用一般上限。
	if p.IsMember() {
		ws.SetReadLimit(maxGuildChatFrameBytes)
	} else {
		ws.SetReadLimit(MaxFrameBytes)
	}

	connCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c := &clientConn{
		id:                connID,
		ws:                ws,
		principal:         p,
		sessionToken:      sessionToken,
		limitBucket:       limitBucket,
		sendCh:            make(chan outboundFrame, g.sendBufferSize),
		rooms:             make(map[string]roomSubscription),
		closingCh:         make(chan struct{}),
		lastSessionVerify: sessionVerifiedAt,
		resyncSeen:        resyncSeen,

		accountRevocationsSeen: accountRevocationsSeen,
		ctx:                    connCtx,
		cancel:                 cancel,
	}

	if !g.registerConn(c) {
		cancel()
		g.connLimiter.Release(ctx, limitBucket, connID.String())
		_ = ws.Close(websocket.StatusGoingAway, "伺服器關閉中")
		return
	}

	defer g.wg.Done()

	if g.metrics != nil {
		g.metrics.IncWSConnections()
	}
	if g.presence != nil {
		pctx, pcancel := context.WithTimeout(connCtx, presenceTimeout)
		if err := g.presence.Register(pctx, c.id, p.SessionID); err != nil {
			g.logger.WarnContext(connCtx, "登記在線狀態失敗", slog.Any("error", err))
		}
		pcancel()
	}

	defer func() {
		g.unregisterConn(c)
		g.connLimiter.Release(connCtx, c.limitBucket, c.id.String())
		if g.presence != nil {
			pctx, pcancel := context.WithTimeout(context.WithoutCancel(connCtx), presenceTimeout)
			if err := g.presence.Unregister(pctx, c.id, p.SessionID); err != nil {
				g.logger.WarnContext(connCtx, "移除在線狀態失敗", slog.Any("error", err))
			}
			pcancel()
		}
		if g.metrics != nil {
			g.metrics.DecWSConnections()
			g.metrics.ObserveWSClosed(c.recordedCloseCode())
		}
		cancel()
	}()

	var loopWG sync.WaitGroup
	loopWG.Add(2)
	go func() {
		defer loopWG.Done()
		g.writeLoop(c)
	}()
	go func() {
		defer loopWG.Done()
		g.pingLoop(c)
	}()

	g.readLoop(c)
	c.finishAfterRead()
	loopWG.Wait()
}

func defaultClientIPKey(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown"
	}
	addr = addr.Unmap()
	if addr.Is4() {
		return addr.String()
	}
	p, err := addr.Prefix(64)
	if err != nil {
		return addr.String()
	}
	return p.String()
}

func defaultWriteError(logger *slog.Logger) func(w http.ResponseWriter, r *http.Request, err error) {
	return func(w http.ResponseWriter, r *http.Request, err error) {
		ae, ok := apperr.As(err)
		if !ok || ae.Kind == apperr.KindInternal {
			logger.ErrorContext(r.Context(), "WebSocket 握手失敗", slog.Any("error", err))
			ae = apperr.ErrInternal
		}
		status := ae.Kind.HTTPStatus()
		w.Header().Set("Content-Type", "application/problem+json")
		w.Header().Set("Cache-Control", "no-store")
		if ae.RetryAfter > 0 {
			secs := max(1, int(math.Ceil(ae.RetryAfter.Seconds())))
			w.Header().Set("Retry-After", strconv.Itoa(secs))
		}
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"type":   "about:blank",
			"title":  http.StatusText(status),
			"status": status,
			"code":   ae.Code,
			"detail": ae.Message,
		})
	}
}
