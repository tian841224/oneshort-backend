// 用途：組裝 WebSocket gateway、接收 Redis 事件並管理連線登記與關機。

package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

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
	maxGuildChatFrameBytes       = 128 * 1024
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
	// session 與訂閱撤銷各自保留最近的識別碼，滿了淘汰最舊的。
	revocationCapacity = 10_000
)

// RoomAccess 是一次訂閱的授權結果。AfterID 非零時，只轉送十進位編號更大的事件。
type RoomAccess struct {
	Allowed bool
	AfterID int64
}

// RoomAuthorizer 由擁有該房間前綴的業務模組實作，負責在訂閱時檢查權限。
type RoomAuthorizer interface {
	// Prefix 回傳房間前綴（例如 "party"、"guild"），不含冒號。
	Prefix() string
	// Authorize 判斷 p 是否有權訂閱該前綴下的 roomID（已去掉 "<Prefix>:"，例如 "<partyId>" 或 "<partyId>:chat"）。
	Authorize(ctx context.Context, p principal.Principal, roomID string) (RoomAccess, error)
}

// ClientOpHandler 由業務模組實作，處理透過 WebSocket 送入的客戶端寫入操作（例如 chat.send）。
type ClientOpHandler interface {
	// Op 回傳操作名稱（例如 "chat.send"）。
	Op() string
	// RateLimitClass 依請求內容決定要套用的限流類別；回傳空字串表示由 Handle 自行處理或略過限流。
	RateLimitClass(req json.RawMessage) ratelimit.Class
	// Handle 執行操作並回傳 ack 的 data JSON；錯誤一律回傳 *apperr.Error。
	Handle(ctx context.Context, p principal.Principal, req json.RawMessage) (json.RawMessage, error)
	// Contract 回傳請求（ClientFrame 之外的欄位）與 ack data 的型別零值，供契約匯出器使用。
	Contract() (request, ack any)
}

// PresenceTracker 追蹤每條連線。登入者的工作階段在連線期間固定，匿名連線傳入零值。
type PresenceTracker interface {
	Register(ctx context.Context, connID, sessionID uuid.UUID) error
	Renew(ctx context.Context, connID, sessionID uuid.UUID) error
	Unregister(ctx context.Context, connID, sessionID uuid.UUID) error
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
	Redis          *redis.Client
	Clock          clock.Clock
	Logger         *slog.Logger
	Resolver       principal.Resolver
	SessionParser  *principal.SessionParser // 握手時與 HTTP API 共用，獨立建立 Gateway 時可省略
	Limiter        *ratelimit.Limiter
	AllowedOrigins []string
	ClientIPKey    func(*http.Request) string
	WriteError     func(w http.ResponseWriter, r *http.Request, err error)
	Presence       PresenceTracker
	Metrics        GatewayMetrics
	Authorizers    []RoomAuthorizer
	OpHandlers     []ClientOpHandler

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
	rdb            *redis.Client
	clock          clock.Clock
	logger         *slog.Logger
	resolver       principal.Resolver
	sessionParser  *principal.SessionParser
	limiter        *ratelimit.Limiter
	connLimiter    *connLimiter
	allowedOrigins []string
	clientIPKey    func(*http.Request) string
	writeError     func(w http.ResponseWriter, r *http.Request, err error)
	presence       PresenceTracker
	metrics        GatewayMetrics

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

	mu                      sync.RWMutex
	closing                 bool
	conns                   map[uuid.UUID]*clientConn
	rooms                   map[string]map[uuid.UUID]*clientConn
	byAccount               map[uuid.UUID]map[uuid.UUID]*clientConn
	bySession               map[uuid.UUID]map[uuid.UUID]*clientConn
	revokedSessions         recentRevocations[uuid.UUID]
	subscriptionRevocations recentRevocations[string]
	accountRevocations      uint64 // 每次撤銷整個帳號時遞增

	resyncVersion uint64
	resyncPending *resyncRequest
	resyncCancel  context.CancelFunc
	resyncRunning bool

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
	if cfg.SessionParser == nil {
		cfg.SessionParser = principal.NewSessionParser(cfg.Resolver, cfg.Clock)
	}
	return &Gateway{
		rdb:                   cfg.Redis,
		clock:                 cfg.Clock,
		logger:                logger,
		resolver:              cfg.Resolver,
		sessionParser:         cfg.SessionParser,
		limiter:               cfg.Limiter,
		connLimiter:           newConnLimiter(cfg.Redis, cfg.Clock, logger, connLeaseTTL, cfg.ConnLimitPrefix),
		allowedOrigins:        allowedOrigins,
		clientIPKey:           clientIPKey,
		writeError:            writeError,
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
		targets := g.revokeAccountSubscriptions(accountID, ev.ID, revoked)
		for _, c := range targets {
			g.enqueueToConn(c, outboundFrame{payload: raw})
		}
		return
	}

	g.enqueueRoomEvent(ev.Room, ev.ID, raw)
}

// CloseSession 關閉本機所有屬於 sessionID 的 WebSocket 連線（close code 4401）。
func (g *Gateway) CloseSession(sessionID uuid.UUID) {
	if sessionID == uuid.Nil {
		return
	}
	g.mu.Lock()
	g.revokedSessions.remember(sessionID)
	set := g.bySession[sessionID]
	targets := make([]*clientConn, 0, len(set))
	for _, c := range set {
		targets = append(targets, c)
	}
	g.mu.Unlock()

	for _, c := range targets {
		c.closeWith(CloseSessionRevoked, "工作階段已失效")
	}
}

// CloseAccountSessions 關閉本機所有屬於 accountID 的 WebSocket 連線（close code 4401）。
// 帳號之後可能重新登入，不記住帳號，只讓握手中的連線重來一次。
func (g *Gateway) CloseAccountSessions(accountID uuid.UUID) {
	g.mu.Lock()
	g.accountRevocations++
	targets := slices.Collect(maps.Values(g.byAccount[accountID]))
	g.mu.Unlock()

	for _, c := range targets {
		c.closeWith(CloseSessionRevoked, "工作階段已失效")
	}
}

// Close 停止接受新連線、對所有現存連線送出 close code 1001，並等待連線結束直到 ctx 逾時。
func (g *Gateway) Close(ctx context.Context) {
	g.mu.Lock()
	g.closing = true
	if g.resyncCancel != nil {
		g.resyncCancel()
	}
	g.resyncPending = nil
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

// recentRevocations 由 Gateway.mu 保護，用環形佇列依收到的順序淘汰識別碼。
type recentRevocations[K comparable] struct {
	seen  map[K]struct{}
	order []K
	next  int
}

// remember 回報是否新記入一筆撤銷，重複收到時不改變淘汰順序。
func (r *recentRevocations[K]) remember(id K) bool {
	if _, known := r.seen[id]; known {
		return false
	}
	if r.seen == nil {
		r.seen = make(map[K]struct{})
	}
	if len(r.order) < revocationCapacity {
		r.order = append(r.order, id)
	} else {
		delete(r.seen, r.order[r.next])
		r.order[r.next] = id
		r.next = (r.next + 1) % revocationCapacity
	}
	r.seen[id] = struct{}{}
	return true
}

// registerConn 登記連線；Gateway 關閉中回傳 false。
// 握手期間 session 已撤銷、有帳號被撤銷或發生過重新同步時，登記後立即關閉，不處理任何收發。
func (g *Gateway) registerConn(c *clientConn) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.closing {
		return false
	}
	g.wg.Add(1)
	g.conns[c.id] = c
	g.subscribeLocked(c, RoomBroadcast, 0)
	p := c.getPrincipal()
	if p.HasSession() {
		g.subscribeLocked(c, AccountRoom(p.AccountID), 0)
		if g.byAccount[p.AccountID] == nil {
			g.byAccount[p.AccountID] = make(map[uuid.UUID]*clientConn)
		}
		g.byAccount[p.AccountID][c.id] = c
		if g.bySession[p.SessionID] == nil {
			g.bySession[p.SessionID] = make(map[uuid.UUID]*clientConn)
		}
		g.bySession[p.SessionID][c.id] = c
		if _, revoked := g.revokedSessions.seen[p.SessionID]; revoked {
			c.closeWith(CloseSessionRevoked, "工作階段已失效")
		} else if c.resyncSeen != g.resyncVersion || c.accountRevocationsSeen != g.accountRevocations {
			c.closeWith(websocket.StatusTryAgainLater, "暫時無法驗證工作階段，請重新連線")
		}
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
