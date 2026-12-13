// Package outbox 負責即時事件的交易型 outbox 寫入、派送與保留清理。
//
// 用途：業務寫入用例在同一個 PostgreSQL 交易內透過 Writer.Enqueue 寫入待派送事件並觸發 pg_notify，
// 由 worker leader 上的 Dispatcher 依 id 順序發布到 Redis Pub/Sub（rt:events），
// 並由保留工作定期清除過期的歷史紀錄。
package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// outbox 的行為常數。
const (
	// NotifyChannel 是 PostgreSQL LISTEN/NOTIFY 使用的頻道名稱。
	NotifyChannel = "outbox"
	// StaleThreshold 是一般事件建立後超過多久未發布就不再個別重送、改發 system.resync 的門檻。
	StaleThreshold = 2 * time.Minute
	// RetentionPeriod 是已發布或已失敗的 outbox 事件保留供除錯的天數。
	RetentionPeriod = 3 * 24 * time.Hour
	// DefaultBatchSize 是派送者每次從資料庫讀取的最大事件筆數。
	DefaultBatchSize int32 = 500
	// DefaultPollInterval 是沒有收到 pg_notify 時派送者的輪詢間隔。
	DefaultPollInterval = 1 * time.Second

	retentionBatchSize int32 = 1000
	maxErrorLen        int   = 500
)

// WriterOption 調整 Writer 的行為。
type WriterOption func(*Writer)

// WithDirectPublisher 注入交易 commit 後用於撤銷快速通道的直接發布器。
func WithDirectPublisher(pub realtime.DirectPublisher) WriterOption {
	return func(w *Writer) {
		w.direct = pub
	}
}

// Writer 在呼叫端的資料庫交易內寫入待派送事件。
type Writer struct {
	clock  clock.Clock
	direct realtime.DirectPublisher
}

// NewWriter 建立 Writer。
func NewWriter(clk clock.Clock, opts ...WriterOption) *Writer {
	w := &Writer{clock: clk}
	for _, opt := range opts {
		opt(w)
	}
	return w
}

// Enqueue 在 tx 交易內批次寫入 events，並在交易提交時送出 pg_notify('outbox', ”) 喚醒派送者。
// 若包含 subscription.revoked 且已設定直接發布器，會同時透過 db.AfterCommit 登記撤銷快速通道。
// events 為空時直接返回 nil，不操作資料庫。
func (w *Writer) Enqueue(ctx context.Context, tx db.Tx, events ...realtime.Event) error {
	if len(events) == 0 {
		return nil
	}
	rooms := make([]string, len(events))
	types := make([]string, len(events))
	payloads := make([][]byte, len(events))
	now := w.clock.Now().UTC()
	for i, ev := range events {
		if ev.Room == "" {
			return errors.New("outbox: 事件的 room 不能為空")
		}
		if ev.Type == "" {
			return errors.New("outbox: 事件的 type 不能為空")
		}
		b, err := marshalEventData(ev.Data)
		if err != nil {
			return fmt.Errorf("outbox: 序列化事件 %s 失敗: %w", ev.Type, err)
		}
		rooms[i] = ev.Room
		types[i] = ev.Type
		payloads[i] = b
	}
	q := sqlcgen.New(tx)
	revocations, err := q.InsertOutboxEvents(ctx, sqlcgen.InsertOutboxEventsParams{
		RevocationType: realtime.EventSubscriptionRevoked,
		Rooms:          rooms,
		Types:          types,
		Payloads:       payloads,
		CreatedAt:      now,
	})
	if err != nil {
		return fmt.Errorf("outbox: 寫入事件失敗: %w", err)
	}
	if err := q.NotifyOutbox(ctx); err != nil {
		return fmt.Errorf("outbox: 送出 outbox 喚醒通知失敗: %w", err)
	}
	if w.direct != nil && len(revocations) > 0 && db.InTx(ctx) {
		direct := w.direct
		_ = db.AfterCommit(ctx, func(afterCtx context.Context) {
			batch := make([]realtime.DirectEvent, len(revocations))
			for i, row := range revocations {
				batch[i] = realtime.DirectEvent{
					ID:   strconv.FormatInt(row.ID, 10),
					Room: row.Room,
					Type: realtime.EventSubscriptionRevoked,
					Data: json.RawMessage(row.Data),
					TS:   row.CreatedAt.UTC(),
				}
			}
			direct.PublishDirect(afterCtx, batch...)
		})
	}
	return nil
}

// marshalEventData 把事件資料轉成合法的 JSON 位元組；nil 資料轉為空物件 {}。
func marshalEventData(data any) ([]byte, error) {
	if data == nil {
		return []byte("{}"), nil
	}
	return json.Marshal(data)
}
