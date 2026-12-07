// 用途：WebSocket gateway，負責 /ws 升級驗證、房間訂閱授權、Redis rt:events 派送、
// 心跳與 session 延展、送出緩衝背壓（4429）、session 撤銷關閉（4401）、
// subscription.revoked 訂閱撤銷、system.resync 私密訂閱收回，以及客戶端操作（ClientOpHandler）分派。

package realtime

import (
	"context"
	"encoding/json"
	"errors"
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
	"sync/atomic"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

// WebSocket 行為與限制常數。
const (
	// CloseSessionRevoked 表示 session 已撤銷或過期，伺服器主動關閉連線。
	CloseSessionRevoked = websocket.StatusCode(4401)
	// CloseSendBufferFull 表示送出緩衝已滿或恢復後連線數超限，客戶端應重新連線。
	CloseSendBufferFull = websocket.StatusCode(4429)

	DefaultPingInterval          = 30 * time.Second
	DefaultPongTimeout           = 60 * time.Second
	DefaultSessionVerifyInterval = 2 * time.Minute
	DefaultConnLeaseTTL          = 90 * time.Second
	MaxFrameBytes                = 8 * 1024
	DefaultSendBufferSize        = 256
	MaxConnsPerAccount           = 10
	MaxAnonymousConnsPerIP       = 50
	MaxRoomsPerConn              = 100

	sessionCookieName = "oneshort_session"
	writeFrameTimeout = 5 * time.Second
	authorizeTimeout  = 5 * time.Second
	clientOpTimeout   = 10 * time.Second
	resyncResolveMax  = 4
	resyncResolveTO   = 5 * time.Second
	presenceTimeout   = 2 * time.Second
	touchTimeout      = 2 * time.Second
)

// RoomAuthorizer 由擁有該房間前綴的業務模組實作，負責在訂閱時檢查權限。
type RoomAuthorizer interface {
	// Prefix 回傳房間前綴（例如 "party"、"guild"），不含冒號。
	Prefix() string
	// Authorize 判斷 p 是否有權訂閱該前綴下的 roomID（已去掉 "<Prefix>:"，例如 "<partyId>" 或 "<partyId>:chat"）。
	Authorize(ctx context.Context, p principal.Principal, roomID string) (bool, error)
}

// ClientOpHandler 由業務模組實作，處理透過 WebSocket 送入的客戶端寫入操作（例如 chat.send）。
type ClientOpHandler interface {
	// Op 回傳操作名稱（例如 "chat.send"）。
	Op() string
	// RateLimitClass 依請求內容決定要套用的限流類別；回傳空字串表示由 Handle 自行處理或略過限流。
	RateLimitClass(req json.RawMessage) ratelimit.Class
	// Handle 執行操作並回傳 ack 的 data JSON；錯誤一律回傳 *apperr.Error。
	Handle(ctx context.Context, p principal.Principal, req json.RawMessage) (json.RawMessage, error)
}

// PresenceTracker 由 stats 模組實作，追蹤目前在線的 WebSocket 連線租約。
type PresenceTracker interface {
	Register(ctx context.Context, connID uuid.UUID) error
	Renew(ctx context.Context, connID uuid.UUID) error
	Unregister(ctx context.Context, connID uuid.UUID) error
}

// GatewayMetrics 是 Gateway 回報 WebSocket 監控指標所需的最小介面。
type GatewayMetrics interface {
	IncWSConnections()
	DecWSConnections()
	ObserveWSClosed(code int)
	ObserveWSSendBufferFull()
}

// GatewayConfig 設定 WebSocket Gateway 的依賴與參數。
type GatewayConfig struct {
	Redis           *redis.Client
	Clock           clock.Clock
	Logger          *slog.Logger
	Resolver        principal.Resolver
	Limiter         *ratelimit.Limiter
	AllowedOrigins  []string
	ClientIPKey     func(*http.Request) string
	WriteError      func(w http.ResponseWriter, r *http.Request, err error)
	OnResetSessions func()
	Presence        PresenceTracker
	Metrics         GatewayMetrics
	Authorizers     []RoomAuthorizer
	OpHandlers      []ClientOpHandler

	// 以下為可選覆寫參數（零值時使用預設常數，主要供測試縮短時間或隔離 Redis key／頻道）。
	EventsChannel          string
	ConnLimitPrefix        string
	PingInterval           time.Duration
	PongTimeout            time.Duration
	SessionVerifyInterval  time.Duration
	ConnLeaseTTL           time.Duration
	SendBufferSize         int
	MaxConnsPerAccount     int
	MaxAnonymousConnsPerIP int
	MaxRoomsPerConn        int
}

// Gateway 管理本實例的所有 WebSocket 連線、房間訂閱與 Redis rt:events 派送。
type Gateway struct {
	rdb             *redis.Client
	clock           clock.Clock
	logger          *slog.Logger
	resolver        principal.Resolver
	sessionParser   *principal.SessionParser
	limiter         *ratelimit.Limiter
	connLimiter     *connLimiter
	allowedOrigins  []string
	clientIPKey     func(*http.Request) string
	writeError      func(w http.ResponseWriter, r *http.Request, err error)
	onResetSessions func()
	presence        PresenceTracker
	metrics         GatewayMetrics

	authorizers map[string]RoomAuthorizer
	opHandlers  map[string]ClientOpHandler

	eventsChannel         string
	pingInterval          time.Duration
	pongTimeout           time.Duration
	sessionVerifyInterval time.Duration
	sendBufferSize        int
	maxConnsPerAccount    int
	maxAnonConnsPerIP     int
	maxRoomsPerConn       int

	mu        sync.RWMutex
	closing   bool
	conns     map[uuid.UUID]*clientConn
	rooms     map[string]map[uuid.UUID]*clientConn
	byAccount map[uuid.UUID]map[uuid.UUID]*clientConn
	bySession map[uuid.UUID]map[uuid.UUID]*clientConn

	wg sync.WaitGroup
}

// NewGateway 建立並驗證 Gateway 設定。
func NewGateway(cfg GatewayConfig) (*Gateway, error) {
	if cfg.Redis == nil || cfg.Clock == nil || cfg.Logger == nil || cfg.Resolver == nil || cfg.Limiter == nil {
		return nil, errors.New("realtime: Gateway 缺少必要依賴（Redis、Clock、Logger、Resolver 或 Limiter）")
	}

	authorizers := make(map[string]RoomAuthorizer, len(cfg.Authorizers))
	for _, a := range cfg.Authorizers {
		if a == nil {
			continue
		}
		prefix := a.Prefix()
		if prefix == "" {
			return nil, errors.New("realtime: RoomAuthorizer 的前綴不能為空")
		}
		if isReservedRoomPrefix(prefix) {
			return nil, fmt.Errorf("realtime: 不可覆寫內建房間前綴 %q", prefix)
		}
		if _, dup := authorizers[prefix]; dup {
			return nil, fmt.Errorf("realtime: 重複註冊房間前綴 %q", prefix)
		}
		authorizers[prefix] = a
	}

	opHandlers := make(map[string]ClientOpHandler, len(cfg.OpHandlers))
	for _, h := range cfg.OpHandlers {
		if h == nil {
			continue
		}
		op := h.Op()
		if op == "" {
			return nil, errors.New("realtime: ClientOpHandler 的 op 名稱不能為空")
		}
		if op == "subscribe" || op == "unsubscribe" {
			return nil, fmt.Errorf("realtime: 不可覆寫內建操作 %q", op)
		}
		if _, dup := opHandlers[op]; dup {
			return nil, fmt.Errorf("realtime: 重複註冊客戶端操作 %q", op)
		}
		opHandlers[op] = h
	}

	eventsChannel := cfg.EventsChannel
	if eventsChannel == "" {
		eventsChannel = EventsChannel
	}
	pingInterval := cfg.PingInterval
	if pingInterval <= 0 {
		pingInterval = DefaultPingInterval
	}
	pongTimeout := cfg.PongTimeout
	if pongTimeout <= 0 {
		pongTimeout = DefaultPongTimeout
	}
	sessionVerifyInterval := cfg.SessionVerifyInterval
	if sessionVerifyInterval <= 0 {
		sessionVerifyInterval = DefaultSessionVerifyInterval
	}
	connLeaseTTL := cfg.ConnLeaseTTL
	if connLeaseTTL <= 0 {
		connLeaseTTL = DefaultConnLeaseTTL
	}
	sendBufferSize := cfg.SendBufferSize
	if sendBufferSize <= 0 {
		sendBufferSize = DefaultSendBufferSize
	}
	maxConnsPerAccount := cfg.MaxConnsPerAccount
	if maxConnsPerAccount <= 0 {
		maxConnsPerAccount = MaxConnsPerAccount
	}
	maxAnonConnsPerIP := cfg.MaxAnonymousConnsPerIP
	if maxAnonConnsPerIP <= 0 {
		maxAnonConnsPerIP = MaxAnonymousConnsPerIP
	}
	maxRoomsPerConn := cfg.MaxRoomsPerConn
	if maxRoomsPerConn <= 0 {
		maxRoomsPerConn = MaxRoomsPerConn
	}

	allowedOrigins := make([]string, 0, len(cfg.AllowedOrigins))
	for _, o := range cfg.AllowedOrigins {
		allowedOrigins = append(allowedOrigins, strings.TrimRight(o, "/"))
	}

	logger := cfg.Logger.With(slog.String("component", "ws_gateway"))
	clientIPKey := cfg.ClientIPKey
	if clientIPKey == nil {
		clientIPKey = defaultClientIPKey
	}
	writeError := cfg.WriteError
	if writeError == nil {
		writeError = defaultWriteError(logger)
	}
	return &Gateway{
		rdb:                   cfg.Redis,
		clock:                 cfg.Clock,
		logger:                logger,
		resolver:              cfg.Resolver,
		sessionParser:         principal.NewSessionParser(cfg.Resolver, cfg.Clock),
		limiter:               cfg.Limiter,
		connLimiter:           newConnLimiter(cfg.Redis, cfg.Clock, logger, connLeaseTTL, cfg.ConnLimitPrefix),
		allowedOrigins:        allowedOrigins,
		clientIPKey:           clientIPKey,
		writeError:            writeError,
		onResetSessions:       cfg.OnResetSessions,
		presence:              cfg.Presence,
		metrics:               cfg.Metrics,
		authorizers:           authorizers,
		opHandlers:            opHandlers,
		eventsChannel:         eventsChannel,
		pingInterval:          pingInterval,
		pongTimeout:           pongTimeout,
		sessionVerifyInterval: sessionVerifyInterval,
		sendBufferSize:        sendBufferSize,
		maxConnsPerAccount:    maxConnsPerAccount,
		maxAnonConnsPerIP:     maxAnonConnsPerIP,
		maxRoomsPerConn:       maxRoomsPerConn,
		conns:                 make(map[uuid.UUID]*clientConn),
		rooms:                 make(map[string]map[uuid.UUID]*clientConn),
		byAccount:             make(map[uuid.UUID]map[uuid.UUID]*clientConn),
		bySession:             make(map[uuid.UUID]map[uuid.UUID]*clientConn),
	}, nil
}

func isReservedRoomPrefix(prefix string) bool {
	return prefix == RoomPrefixAccount || prefix == RoomBroadcast || prefix == RoomLobby || prefix == "parties"
}

// Run 訂閱 Redis rt:events 並將事件派送給本機連線，直到 ctx 取消為止。
// 每次訂閱建立（含斷線重連）時，若本機已有連線會收回私密訂閱、重驗 session 並送出 system.resync。
func (g *Gateway) Run(ctx context.Context) error {
	delay := minRetryDelay
	for {
		err := g.subscribeOnce(ctx)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			delay = minRetryDelay
		} else {
			g.logger.WarnContext(ctx, "rt:events 訂閱中斷，稍後重試", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(delay*2, maxRetryDelay)
	}
}

func (g *Gateway) subscribeOnce(ctx context.Context) error {
	ps := g.rdb.Subscribe(ctx, g.eventsChannel)
	stop := context.AfterFunc(ctx, func() { _ = ps.Close() })
	defer func() {
		stop()
		_ = ps.Close()
	}()

	subscribed, pinging := false, false
	for {
		raw, err := ps.ReceiveTimeout(ctx, healthInterval)
		if err != nil {
			if isTimeout(err) && subscribed && !pinging {
				if err = ps.Ping(ctx); err == nil {
					pinging = true
					continue
				}
			}
			if subscribed {
				if ctx.Err() == nil {
					g.logger.WarnContext(ctx, "rt:events 連線中斷", slog.Any("error", err))
				}
				return nil
			}
			return err
		}
		pinging = false
		switch m := raw.(type) {
		case *redis.Subscription:
			if m.Kind == "subscribe" {
				subscribed = true
				g.HandleResync(ctx)
			}
		case *redis.Message:
			g.handleRedisEvent(ctx, m.Payload)
		}
	}
}

// handleRedisEvent 解析一則來自 rt:events 的 WireEvent 並派送給本機訂閱者。
func (g *Gateway) handleRedisEvent(ctx context.Context, payload string) {
	var ev WireEvent
	if err := json.Unmarshal([]byte(payload), &ev); err != nil {
		g.logger.WarnContext(ctx, "rt:events 訊息格式錯誤", slog.Any("error", err))
		return
	}
	if ev.Room == "" || ev.Type == "" {
		return
	}

	raw := []byte(payload)

	// subscription.revoked 必須先移除訂閱，再只轉送給目標帳號的連線（不送給其他人）。
	if ev.Type == EventSubscriptionRevoked {
		accountID, ok := ParseAccountRoom(ev.Room)
		if !ok {
			g.logger.WarnContext(ctx, "略過目標房間非 account:{id} 的 subscription.revoked 事件", slog.String("room", ev.Room))
			return
		}
		var revoked SubscriptionRevoked
		if err := json.Unmarshal(ev.Data, &revoked); err != nil {
			g.logger.WarnContext(ctx, "subscription.revoked payload 格式錯誤", slog.Any("error", err))
			return
		}
		targets := g.revokeAccountSubscriptions(accountID, revoked)
		for _, c := range targets {
			g.enqueueToConn(c, raw)
		}
		return
	}

	targets := g.roomSubscribers(ev.Room)
	for _, c := range targets {
		g.enqueueToConn(c, raw)
	}
}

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
	ws.SetReadLimit(MaxFrameBytes)

	connCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	c := &clientConn{
		id:                connID,
		ws:                ws,
		principal:         p,
		sessionToken:      sessionToken,
		limitBucket:       limitBucket,
		sendCh:            make(chan []byte, g.sendBufferSize),
		rooms:             make(map[string]struct{}),
		closingCh:         make(chan struct{}),
		lastSessionVerify: g.clock.Now(),
		ctx:               connCtx,
		cancel:            cancel,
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
		if err := g.presence.Register(pctx, c.id); err != nil {
			g.logger.WarnContext(connCtx, "登記在線狀態失敗", slog.Any("error", err))
		}
		pcancel()
	}

	defer func() {
		g.unregisterConn(c)
		g.connLimiter.Release(connCtx, c.limitBucket, c.id.String())
		if g.presence != nil {
			pctx, pcancel := context.WithTimeout(context.WithoutCancel(connCtx), presenceTimeout)
			if err := g.presence.Unregister(pctx, c.id); err != nil {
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

// CloseSession 關閉本機所有屬於 sessionID 的 WebSocket 連線（close code 4401）。
func (g *Gateway) CloseSession(sessionID uuid.UUID) {
	if sessionID == uuid.Nil {
		return
	}
	g.mu.RLock()
	set := g.bySession[sessionID]
	targets := make([]*clientConn, 0, len(set))
	for _, c := range set {
		targets = append(targets, c)
	}
	g.mu.RUnlock()

	for _, c := range targets {
		c.closeWith(CloseSessionRevoked, "工作階段已失效")
	}
}

// HandleResync 收回本機所有連線的私密房間訂閱、清空本機 session 快取並重驗各連線的 session
// （已撤銷或過期者以 4401 關閉），最後對剩餘存活連線送出 system.resync。
func (g *Gateway) HandleResync(ctx context.Context) {
	conns := g.stripAllPrivateSubscriptions()
	if g.onResetSessions != nil {
		g.onResetSessions()
	}
	if len(conns) == 0 {
		return
	}

	// 依 sessionToken 去重，避免同一 session 多條分頁重複查詢資料庫。
	type tokenGroup struct {
		token string
		conns []*clientConn
	}
	byToken := make(map[string]*tokenGroup)
	var alive []*clientConn
	for _, c := range conns {
		if c.sessionToken == "" {
			alive = append(alive, c)
			continue
		}
		grp, ok := byToken[c.sessionToken]
		if !ok {
			grp = &tokenGroup{token: c.sessionToken}
			byToken[c.sessionToken] = grp
		}
		grp.conns = append(grp.conns, c)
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
					for _, c := range grp.conns {
						c.closeWith(websocket.StatusTryAgainLater, "暫時無法驗證工作階段，請重新連線")
					}
					return
				}
				if !resolved.HasSession() {
					for _, c := range grp.conns {
						c.closeWith(CloseSessionRevoked, "工作階段已失效")
					}
					return
				}
				aliveMu.Lock()
				for _, c := range grp.conns {
					p := c.getPrincipal()
					if resolved.AccountID != p.AccountID || resolved.SessionID != p.SessionID {
						c.closeWith(CloseSessionRevoked, "工作階段已失效")
						continue
					}
					c.setPrincipal(resolved)
					alive = append(alive, c)
				}
				aliveMu.Unlock()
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
		g.enqueueToConn(c, resyncFrame)
	}
}

// Close 停止接受新連線、對所有現存連線送出 close code 1001，並等待連線結束直到 ctx 逾時。
func (g *Gateway) Close(ctx context.Context) {
	g.mu.Lock()
	g.closing = true
	targets := make([]*clientConn, 0, len(g.conns))
	for _, c := range g.conns {
		targets = append(targets, c)
	}
	g.mu.Unlock()

	for _, c := range targets {
		c.closeWith(websocket.StatusGoingAway, "伺服器關閉中")
	}

	done := make(chan struct{})
	go func() {
		g.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-ctx.Done():
	}
}

func (g *Gateway) isClosing() bool {
	g.mu.RLock()
	closing := g.closing
	g.mu.RUnlock()
	return closing
}

func (g *Gateway) registerConn(c *clientConn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing {
		return false
	}
	g.wg.Add(1)
	g.conns[c.id] = c
	g.subscribeLocked(c, RoomBroadcast)
	p := c.getPrincipal()
	if p.HasSession() {
		g.subscribeLocked(c, AccountRoom(p.AccountID))
		if g.byAccount[p.AccountID] == nil {
			g.byAccount[p.AccountID] = make(map[uuid.UUID]*clientConn)
		}
		g.byAccount[p.AccountID][c.id] = c
		if g.bySession[p.SessionID] == nil {
			g.bySession[p.SessionID] = make(map[uuid.UUID]*clientConn)
		}
		g.bySession[p.SessionID][c.id] = c
	}
	return true
}

func (g *Gateway) unregisterConn(c *clientConn) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.conns, c.id)
	for room := range c.rooms {
		if set := g.rooms[room]; set != nil {
			delete(set, c.id)
			if len(set) == 0 {
				delete(g.rooms, room)
			}
		}
	}
	clear(c.rooms)
	p := c.getPrincipal()
	if p.HasSession() {
		if set := g.byAccount[p.AccountID]; set != nil {
			delete(set, c.id)
			if len(set) == 0 {
				delete(g.byAccount, p.AccountID)
			}
		}
		if set := g.bySession[p.SessionID]; set != nil {
			delete(set, c.id)
			if len(set) == 0 {
				delete(g.bySession, p.SessionID)
			}
		}
	}
}

func (g *Gateway) subscribeLocked(c *clientConn, room string) {
	if _, exists := c.rooms[room]; exists {
		return
	}
	c.rooms[room] = struct{}{}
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

func (g *Gateway) roomSubscribers(room string) []*clientConn {
	g.mu.RLock()
	set := g.rooms[room]
	targets := make([]*clientConn, 0, len(set))
	for _, c := range set {
		targets = append(targets, c)
	}
	g.mu.RUnlock()
	return targets
}

// revokeAccountSubscriptions 移除指定帳號所有連線中命中 revoked 條件的私密訂閱，並回傳該帳號目前連線清單。
func (g *Gateway) revokeAccountSubscriptions(accountID uuid.UUID, revoked SubscriptionRevoked) []*clientConn {
	ownAccountRoom := AccountRoom(accountID)

	g.mu.Lock()
	defer g.mu.Unlock()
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

// stripAllPrivateSubscriptions 移除本機所有連線的私密房間訂閱，只保留內建公開房與自己的 account:{id} 房。
func (g *Gateway) stripAllPrivateSubscriptions() []*clientConn {
	g.mu.Lock()
	defer g.mu.Unlock()
	conns := make([]*clientConn, 0, len(g.conns))
	for _, c := range g.conns {
		conns = append(conns, c)
		c.subscriptionEpoch++
		p := c.getPrincipal()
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

func (g *Gateway) enqueueToConn(c *clientConn, payload []byte) {
	if c.ctx.Err() != nil || c.closeCode.Load() != 0 {
		return
	}
	select {
	case c.sendCh <- payload:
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
			wctx, cancel := context.WithTimeout(c.ctx, writeFrameTimeout)
			err := c.ws.Write(wctx, websocket.MessageText, msg)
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
			rctx, rcancel := context.WithTimeout(c.ctx, touchTimeout)
			resolved, err := g.resolver.Resolve(rctx, c.sessionToken)
			rcancel()
			if c.ctx.Err() != nil || c.closeCode.Load() != 0 {
				return
			}
			if err != nil {
				g.logger.WarnContext(c.ctx, "WebSocket 心跳驗證 session 失敗", slog.Any("error", err))
				c.closeWith(websocket.StatusTryAgainLater, "暫時無法驗證工作階段，請重新連線")
				return
			}
			if !resolved.HasSession() || resolved.AccountID != p.AccountID || resolved.SessionID != p.SessionID {
				c.closeWith(CloseSessionRevoked, "工作階段已失效")
				return
			}
			c.lastSessionVerify = now
			c.setPrincipal(resolved)
			p = resolved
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
		if err := g.presence.Renew(pctx, c.id); err != nil {
			g.logger.WarnContext(c.ctx, "續租在線狀態失敗", slog.Any("error", err))
		}
		cancel()
	}
}

type clientFrame struct {
	Op   string `json:"op"`
	Ref  string `json:"ref"`
	Room string `json:"room"`
}

type ackFrame struct {
	Op   string          `json:"op"`
	Ref  string          `json:"ref,omitempty"`
	Data json.RawMessage `json:"data,omitempty"`
}

type errorFrame struct {
	Op         string `json:"op"`
	Ref        string `json:"ref,omitempty"`
	Code       string `json:"code"`
	Message    string `json:"message"`
	RetryAfter int    `json:"retry_after,omitempty"`
}

func (g *Gateway) readLoop(c *clientConn) {
	for {
		msgType, raw, err := c.ws.Read(c.ctx)
		if err != nil {
			c.recordCloseFromErr(err)
			return
		}
		if c.closeCode.Load() != 0 {
			return
		}
		if msgType != websocket.MessageText {
			g.sendError(c, "", apperr.ErrValidation)
			continue
		}
		var frame clientFrame
		if err := json.Unmarshal(raw, &frame); err != nil || frame.Op == "" {
			g.sendError(c, frame.Ref, apperr.ErrValidation)
			continue
		}
		switch frame.Op {
		case "subscribe":
			g.handleSubscribe(c, frame)
		case "unsubscribe":
			g.handleUnsubscribe(c, frame)
		default:
			g.handleClientOp(c, frame, raw)
		}
	}
}

func (g *Gateway) handleSubscribe(c *clientConn, frame clientFrame) {
	room := frame.Room
	if room == "" {
		g.sendError(c, frame.Ref, apperr.ErrValidation)
		return
	}
	if IsPublicRoom(room) {
		if err := g.trySubscribe(c, room, 0); err != nil {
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

	g.mu.RLock()
	epoch := c.subscriptionEpoch
	g.mu.RUnlock()
	p := c.getPrincipal()
	actx, cancel := context.WithTimeout(c.ctx, authorizeTimeout)
	allowed, err := auth.Authorize(actx, p, roomID)
	cancel()
	if err != nil {
		g.sendError(c, frame.Ref, err)
		return
	}
	if !allowed {
		if !p.HasSession() {
			g.sendError(c, frame.Ref, apperr.ErrSessionRequired)
			return
		}
		g.sendError(c, frame.Ref, apperr.ErrForbidden)
		return
	}

	if err := g.trySubscribe(c, room, epoch); err != nil {
		g.sendError(c, frame.Ref, err)
		return
	}
	g.sendAck(c, frame.Ref, nil)
}

func (g *Gateway) trySubscribe(c *clientConn, room string, epoch uint64) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if _, registered := g.conns[c.id]; !registered || c.closeCode.Load() != 0 {
		return apperr.ErrSessionRequired
	}
	if !IsPublicRoom(room) && c.subscriptionEpoch != epoch {
		return apperr.ErrForbidden
	}
	if _, already := c.rooms[room]; already {
		return nil
	}
	if len(c.rooms) >= g.maxRoomsPerConn {
		return apperr.ErrRateLimited
	}
	g.subscribeLocked(c, room)
	return nil
}

func (g *Gateway) handleUnsubscribe(c *clientConn, frame clientFrame) {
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

func (g *Gateway) handleClientOp(c *clientConn, frame clientFrame, raw json.RawMessage) {
	handler, ok := g.opHandlers[frame.Op]
	if !ok {
		g.sendError(c, frame.Ref, apperr.ErrValidation)
		return
	}
	p := c.getPrincipal()
	if !p.HasSession() {
		g.sendError(c, frame.Ref, apperr.ErrSessionRequired)
		return
	}

	if class := handler.RateLimitClass(raw); class != "" && g.limiter != nil {
		dec, err := g.limiter.Allow(c.ctx, class, "a:"+p.AccountID.String())
		if err != nil {
			g.sendError(c, frame.Ref, err)
			return
		}
		if !dec.Allowed {
			g.sendError(c, frame.Ref, apperr.ErrRateLimited.WithRetryAfter(dec.RetryAfter))
			return
		}
	}

	opCtx, cancel := context.WithTimeout(c.ctx, clientOpTimeout)
	data, err := handler.Handle(opCtx, p, raw)
	cancel()
	if err != nil {
		g.sendError(c, frame.Ref, err)
		return
	}
	g.sendAck(c, frame.Ref, data)
}

func (g *Gateway) sendAck(c *clientConn, ref string, data json.RawMessage) {
	b, err := json.Marshal(ackFrame{Op: "ack", Ref: ref, Data: data})
	if err != nil {
		return
	}
	g.enqueueToConn(c, b)
}

func (g *Gateway) sendError(c *clientConn, ref string, err error) {
	ae, ok := apperr.As(err)
	if !ok || ae.Kind == apperr.KindInternal {
		g.logger.ErrorContext(c.ctx, "WebSocket 操作失敗", slog.Any("error", err))
		ae = apperr.ErrInternal
	}
	frame := errorFrame{
		Op:      "error",
		Ref:     ref,
		Code:    ae.Code,
		Message: ae.Message,
	}
	if ae.RetryAfter > 0 {
		frame.RetryAfter = max(1, int(math.Ceil(ae.RetryAfter.Seconds())))
	}
	b, merr := json.Marshal(frame)
	if merr != nil {
		return
	}
	g.enqueueToConn(c, b)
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

type clientConn struct {
	id                uuid.UUID
	ws                *websocket.Conn
	sessionToken      string
	limitBucket       string
	sendCh            chan []byte
	rooms             map[string]struct{} // 由 Gateway.mu 保護
	subscriptionEpoch uint64              // 由 Gateway.mu 保護，撤銷後不能沿用先前的授權結果
	closingCh         chan struct{}
	lastSessionVerify time.Time // 只由 pingLoop 的單一 goroutine 存取

	ctx    context.Context
	cancel context.CancelFunc

	principalMu sync.RWMutex
	principal   principal.Principal

	closeOnce sync.Once
	closeCode atomic.Int64
}

func (c *clientConn) getPrincipal() principal.Principal {
	c.principalMu.RLock()
	p := c.principal
	c.principalMu.RUnlock()
	return p
}

func (c *clientConn) setPrincipal(p principal.Principal) {
	c.principalMu.Lock()
	c.principal = p
	c.principalMu.Unlock()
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
