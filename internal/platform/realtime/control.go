// Package realtime 是即時推播的技術元件。
//
// 用途：本檔案是 api 實例之間的控制頻道 rt:control：Redis pub/sub 發布與訂閱程序間協調訊息
// （例如 session 已撤銷，各實例要清掉自己的 session 快取）。訊息不經 outbox、直接發布，
// 只是讓其他實例更快得知變更；漏掉時各實例的快取 TTL 仍會讓結果在期限內一致。
package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"
)

// ControlChannel 是程序間控制訊息的 Redis 頻道。
const ControlChannel = "rt:control"

// ControlType 是控制訊息的種類。
type ControlType string

// ControlSessionRevoked：session 已撤銷，各實例要丟掉這個 session 的快取。
const ControlSessionRevoked ControlType = "session.revoked"

// ControlAccountSessionsInvalidated：帳號資料或目前角色變更，各實例要清掉該帳號的全部 session 快取。
const ControlAccountSessionsInvalidated ControlType = "account.sessions_invalidated"

// ControlSystemResync：outbox 跳過過期積壓事件時廣播，各實例收回私密房間訂閱並要求客戶端重新同步。
const ControlSystemResync ControlType = "system.resync"

// ControlMessage 是 rt:control 上的一則訊息。
type ControlMessage struct {
	Type      ControlType `json:"type"`
	SessionID uuid.UUID   `json:"session_id,omitzero"`
	AccountID uuid.UUID   `json:"account_id,omitzero"`
}

// ControlHandlers 是訂閱端收到訊息時的處理方式。
type ControlHandlers struct {
	// SessionRevoked 在收到 session.revoked 時呼叫。
	SessionRevoked func(sessionID uuid.UUID)
	// AccountSessionsInvalidated 在收到 account.sessions_invalidated 時呼叫。
	AccountSessionsInvalidated func(accountID uuid.UUID)
	// SystemResync 在收到 system.resync 時呼叫。
	SystemResync func()
	// Reset 在每次訂閱建立（含斷線重連）後呼叫：斷線期間的訊息可能已漏掉，依賴訊息維持的快取要整個清空。
	Reset func()
}

// 訂閱失敗後重試的等待時間，以及檢查連線是否還活著的間隔。
const (
	minRetryDelay  = 100 * time.Millisecond
	maxRetryDelay  = 5 * time.Second
	healthInterval = 30 * time.Second
)

// Control 發布與訂閱 rt:control。
type Control struct {
	rdb    *redis.Client
	logger *slog.Logger
}

// NewControl 建立 Control。
func NewControl(rdb *redis.Client, logger *slog.Logger) *Control {
	return &Control{rdb: rdb, logger: logger.With(slog.String("component", "rt_control"))}
}

// PublishSessionRevoked 通知所有實例 sessionID 已撤銷。只能在交易 commit 之後呼叫。
func (c *Control) PublishSessionRevoked(ctx context.Context, sessionID uuid.UUID) error {
	return c.publish(ctx, ControlMessage{Type: ControlSessionRevoked, SessionID: sessionID})
}

// PublishAccountSessionsInvalidated 通知所有實例清掉 accountID 的全部 session 快取。只能在交易 commit 之後呼叫。
func (c *Control) PublishAccountSessionsInvalidated(ctx context.Context, accountID uuid.UUID) error {
	return c.publish(ctx, ControlMessage{Type: ControlAccountSessionsInvalidated, AccountID: accountID})
}

// PublishSystemResync 通知所有實例收回私密房間訂閱並向客戶端發送 system.resync。只能在交易 commit 之後呼叫。
func (c *Control) PublishSystemResync(ctx context.Context) error {
	return c.publish(ctx, ControlMessage{Type: ControlSystemResync})
}

// MarshalControl 把控制訊息序列化成 rt:control 的 JSON 格式。
func MarshalControl(msg ControlMessage) ([]byte, error) {
	b, err := json.Marshal(msg)
	if err != nil {
		return nil, fmt.Errorf("realtime: 序列化控制訊息失敗: %w", err)
	}
	return b, nil
}

func (c *Control) publish(ctx context.Context, msg ControlMessage) error {
	b, err := MarshalControl(msg)
	if err != nil {
		return err
	}
	if err := c.rdb.Publish(ctx, ControlChannel, b).Err(); err != nil {
		return fmt.Errorf("realtime: 發布控制訊息 %s 失敗: %w", msg.Type, err)
	}
	return nil
}

// Run 訂閱 rt:control 直到 ctx 取消，期間依 h 處理訊息。Redis 斷線時持續重試，
// 每次訂閱建立後呼叫 h.Reset。ctx 取消時回傳 nil。
func (c *Control) Run(ctx context.Context, h ControlHandlers) error {
	delay := minRetryDelay
	for {
		err := c.subscribeOnce(ctx, h)
		if ctx.Err() != nil {
			return nil
		}
		if err == nil {
			// 有收到過訂閱確認，代表曾經連上，下次從最短等待開始
			delay = minRetryDelay
		} else {
			c.logger.WarnContext(ctx, "rt:control 訂閱中斷，稍後重試", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(delay):
		}
		delay = min(delay*2, maxRetryDelay)
	}
}

// subscribeOnce 建立一次訂閱並處理訊息，直到連線出錯或 ctx 取消。
// 成功訂閱過後才斷線時回傳 nil，訂閱都沒建立就失敗時回傳錯誤。
// 閒置超過 healthInterval 就送 PING，再過一個間隔仍沒有任何回覆時視為斷線（半開連線不會自己報錯）。
func (c *Control) subscribeOnce(ctx context.Context, h ControlHandlers) error {
	ps := c.rdb.Subscribe(ctx, ControlChannel)
	// go-redis 的讀取只看 ctx 的期限、不會因 ctx 取消而返回，要關閉訂閱才能讓 ReceiveTimeout 立即返回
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
					c.logger.WarnContext(ctx, "rt:control 連線中斷", slog.Any("error", err))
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
				if h.Reset != nil {
					h.Reset()
				}
			}
		case *redis.Message:
			c.dispatch(ctx, m.Payload, h)
		}
	}
}

// isTimeout 回報 err 是否為讀取逾時。
func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// dispatch 解析一則訊息並交給對應的處理函式；看不懂的訊息只記 log。
func (c *Control) dispatch(ctx context.Context, payload string, h ControlHandlers) {
	var msg ControlMessage
	if err := json.Unmarshal([]byte(payload), &msg); err != nil {
		c.logger.WarnContext(ctx, "rt:control 訊息格式錯誤", slog.Any("error", err))
		return
	}
	switch msg.Type {
	case ControlSessionRevoked:
		if h.SessionRevoked != nil && msg.SessionID != uuid.Nil {
			h.SessionRevoked(msg.SessionID)
		}
	case ControlAccountSessionsInvalidated:
		if h.AccountSessionsInvalidated != nil && msg.AccountID != uuid.Nil {
			h.AccountSessionsInvalidated(msg.AccountID)
		}
	case ControlSystemResync:
		if h.SystemResync != nil {
			h.SystemResync()
		}
	default:
		c.logger.WarnContext(ctx, "rt:control 收到未知的訊息種類", slog.String("type", string(msg.Type)))
	}
}
