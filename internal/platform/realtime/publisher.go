// 用途：提供交易 commit 後直接發布即時事件到 Redis（rt:events）的元件。
// 僅允許系統訊息（在線人數）、聊天快速通道與撤銷快速通道使用；嚴禁在資料庫交易內呼叫。

package realtime

import (
	"context"
	"encoding/json"
	"log/slog"
	"time"

	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

const directPublishTimeout = 2 * time.Second

// DirectEvent 是 commit 後直接發布到 rt:events 的事件內容。
type DirectEvent struct {
	// ID 在聊天快速通道填聊天訊息 ID，撤銷快速通道填 outbox ID，系統訊息留空。
	ID   string
	Room string
	Type string
	Data any
	TS   time.Time
}

// DirectPublisher 抽象化 commit 後直接發布即時事件的能力，方便注入與測試替換。
type DirectPublisher interface {
	PublishDirect(ctx context.Context, events ...DirectEvent)
}

// DirectPublishMetrics 是直接發布失敗時回報指標的最小介面。
type DirectPublishMetrics interface {
	ObserveRealtimeDirectPublishFailed()
}

// PublisherOption 調整 Publisher 的設定（供測試隔離 Redis 頻道）。
type PublisherOption func(*Publisher)

// WithPublisherChannel 覆寫直接發布使用的 Redis 頻道名稱。
func WithPublisherChannel(channel string) PublisherOption {
	return func(p *Publisher) {
		if channel != "" {
			p.channel = channel
		}
	}
}

// Publisher 將即時事件直接發布到 Redis Pub/Sub（rt:events）。
type Publisher struct {
	rdb     *redis.Client
	clock   clock.Clock
	logger  *slog.Logger
	metrics DirectPublishMetrics
	channel string
}

// NewPublisher 建立直接發布器。
func NewPublisher(
	rdb *redis.Client,
	clk clock.Clock,
	logger *slog.Logger,
	metrics DirectPublishMetrics,
	opts ...PublisherOption,
) *Publisher {
	p := &Publisher{
		rdb:     rdb,
		clock:   clk,
		logger:  logger.With(slog.String("component", "rt_publisher")),
		metrics: metrics,
		channel: EventsChannel,
	}
	for _, opt := range opts {
		opt(p)
	}
	return p
}

// PublishDirect 在資料庫交易之外將 events 直接發布到 rt:events。
// 發布失敗只記錄日誌與指標，不重試也不回傳錯誤，以免影響主流程。
func (p *Publisher) PublishDirect(ctx context.Context, events ...DirectEvent) {
	if len(events) == 0 {
		return
	}
	if db.InTx(ctx) {
		p.logger.ErrorContext(ctx, "禁止在資料庫交易內呼叫 PublishDirect，已略過本次發布")
		if p.metrics != nil {
			p.metrics.ObserveRealtimeDirectPublishFailed()
		}
		return
	}

	now := p.clock.Now().UTC()
	payloads := make([][]byte, 0, len(events))
	for _, ev := range events {
		if ev.Room == "" || ev.Type == "" {
			p.logger.WarnContext(ctx, "略過缺少 room 或 type 的直接發布事件",
				slog.String("room", ev.Room),
				slog.String("type", ev.Type),
			)
			continue
		}
		rawData, err := marshalDirectData(ev.Data)
		if err != nil {
			p.logger.WarnContext(ctx, "序列化直接發布事件資料失敗",
				slog.String("type", ev.Type),
				slog.Any("error", err),
			)
			if p.metrics != nil {
				p.metrics.ObserveRealtimeDirectPublishFailed()
			}
			continue
		}
		ts := ev.TS
		if ts.IsZero() {
			ts = now
		}
		wire := WireEvent{
			ID:   ev.ID,
			Room: ev.Room,
			Type: ev.Type,
			Data: rawData,
			TS:   ts.UTC(),
		}
		b, err := json.Marshal(wire)
		if err != nil {
			p.logger.WarnContext(ctx, "序列化直接發布訊息失敗",
				slog.String("type", ev.Type),
				slog.Any("error", err),
			)
			if p.metrics != nil {
				p.metrics.ObserveRealtimeDirectPublishFailed()
			}
			continue
		}
		payloads = append(payloads, b)
	}
	if len(payloads) == 0 {
		return
	}

	pubCtx, cancel := context.WithTimeout(ctx, directPublishTimeout)
	defer cancel()

	pipe := p.rdb.Pipeline()
	cmds := make([]*redis.IntCmd, len(payloads))
	for i, b := range payloads {
		cmds[i] = pipe.Publish(pubCtx, p.channel, b)
	}
	_, _ = pipe.Exec(pubCtx)

	for _, cmd := range cmds {
		if err := cmd.Err(); err != nil {
			p.logger.WarnContext(ctx, "直接發布即時事件失敗", slog.Any("error", err))
			if p.metrics != nil {
				p.metrics.ObserveRealtimeDirectPublishFailed()
			}
		}
	}
}

func marshalDirectData(data any) (json.RawMessage, error) {
	if data == nil {
		return json.RawMessage("{}"), nil
	}
	if raw, ok := data.(json.RawMessage); ok {
		if len(raw) == 0 {
			return json.RawMessage("{}"), nil
		}
		return raw, nil
	}
	b, err := json.Marshal(data)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}
