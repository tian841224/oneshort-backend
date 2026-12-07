// 用途：outbox 派送者。只在 worker leader 上持續執行，透過 PostgreSQL LISTEN 與定期輪詢讀取未發布事件，
// 於交易外以 Redis pipeline 發布到 rt:events，並以短交易更新發布結果、過期積壓與監控指標。

package outbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

const (
	listenMinRetry     = 100 * time.Millisecond
	listenMaxRetry     = 5 * time.Second
	listenWaitTimeout  = 30 * time.Second
	listenCloseTimeout = 5 * time.Second
	dbOpTimeout        = 5 * time.Second
	metricsInterval    = time.Second
	expiredReason      = "過期未發布，已改送 system.resync"
)

// Metrics 是 outbox 派送者回報監控指標所需的介面。
type Metrics interface {
	SetOutboxPending(count int64, oldestAge time.Duration)
	ObserveOutboxFailed(n int)
}

// Option 用來調整 Dispatcher 的行為（主要供測試縮短輪詢與門檻或隔離 Redis 頻道）。
type Option func(*Dispatcher)

// WithBatchSize 設定每次從資料庫讀取的最大事件筆數。
func WithBatchSize(n int32) Option {
	return func(d *Dispatcher) {
		if n > 0 {
			d.batchSize = n
		}
	}
}

// WithPollInterval 設定輪詢間隔。
func WithPollInterval(interval time.Duration) Option {
	return func(d *Dispatcher) {
		if interval > 0 {
			d.pollInterval = interval
		}
	}
}

// WithStaleThreshold 設定一般事件的過期丟棄門檻。
func WithStaleThreshold(threshold time.Duration) Option {
	return func(d *Dispatcher) {
		if threshold > 0 {
			d.staleThreshold = threshold
		}
	}
}

// WithChannels 覆寫發布使用的 Redis 頻道名稱（供整合測試隔離使用）。
func WithChannels(eventsChannel, controlChannel string) Option {
	return func(d *Dispatcher) {
		if eventsChannel != "" {
			d.eventsChannel = eventsChannel
		}
		if controlChannel != "" {
			d.controlChannel = controlChannel
		}
	}
}

// Dispatcher 從 platform.outbox_events 派送事件到 Redis Pub/Sub。
type Dispatcher struct {
	pool    *db.Pool
	tx      db.TxRunner
	rdb     *redis.Client
	clock   clock.Clock
	logger  *slog.Logger
	metrics Metrics

	batchSize      int32
	pollInterval   time.Duration
	staleThreshold time.Duration
	eventsChannel  string
	controlChannel string
}

// NewDispatcher 建立 Dispatcher。
func NewDispatcher(
	pool *db.Pool,
	tx db.TxRunner,
	rdb *redis.Client,
	clk clock.Clock,
	logger *slog.Logger,
	metrics Metrics,
	opts ...Option,
) *Dispatcher {
	d := &Dispatcher{
		pool:           pool,
		tx:             tx,
		rdb:            rdb,
		clock:          clk,
		logger:         logger.With(slog.String("component", "outbox")),
		metrics:        metrics,
		batchSize:      DefaultBatchSize,
		pollInterval:   DefaultPollInterval,
		staleThreshold: StaleThreshold,
		eventsChannel:  realtime.EventsChannel,
		controlChannel: realtime.ControlChannel,
	}
	for _, opt := range opts {
		opt(d)
	}
	return d
}

// Run 持續監聽 outbox 通知並定期輪詢派送事件，直到 ctx 取消為止。
// 失去 leader 或關機時會清空本實例回報的 pending 指標並等待監聽連線安全關閉。
func (d *Dispatcher) Run(ctx context.Context) error {
	if d.metrics != nil {
		defer d.metrics.SetOutboxPending(0, 0)
	}
	wakeup := make(chan struct{}, 1)
	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		d.listenLoop(ctx, wakeup)
	}()
	defer wg.Wait()

	d.drain(ctx)
	ticker := time.NewTicker(d.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return nil
		case <-wakeup:
			d.drain(ctx)
		case <-ticker.C:
			d.drain(ctx)
		}
	}
}

// drain 連續派送待處理批次，期間定期更新監控指標，直到沒有更多可推進的事件或 ctx 取消。
func (d *Dispatcher) drain(ctx context.Context) {
	sawRows := false
	hadErr := false
	nextMetrics := d.clock.Now().Add(metricsInterval)
	for ctx.Err() == nil {
		fetched, _, more, err := d.dispatchBatch(ctx)
		if fetched > 0 {
			sawRows = true
		}
		if err != nil {
			hadErr = true
			if ctx.Err() == nil {
				d.logger.WarnContext(ctx, "outbox：派送批次失敗", slog.Any("error", err))
			}
			break
		}
		if !more {
			break
		}
		if !d.clock.Now().Before(nextMetrics) {
			d.refreshMetrics(ctx)
			nextMetrics = d.clock.Now().Add(metricsInterval)
		}
	}
	if ctx.Err() != nil {
		return
	}
	if !sawRows && !hadErr {
		if d.metrics != nil {
			d.metrics.SetOutboxPending(0, 0)
		}
		return
	}
	d.refreshMetrics(ctx)
}

// DispatchOnce 無鎖讀取一批待派送事件，於交易外發布到 Redis，再以一個短交易更新狀態。
// 回傳本批實際有推進（已發布或標記過期）的筆數，以及是否還有下一批應立即繼續處理。
func (d *Dispatcher) DispatchOnce(ctx context.Context) (processed int, more bool, err error) {
	_, processed, more, err = d.dispatchBatch(ctx)
	return processed, more, err
}

func (d *Dispatcher) dispatchBatch(ctx context.Context) (fetched, processed int, more bool, err error) {
	rows, err := sqlcgen.New(d.pool).ListPendingOutboxEvents(ctx, d.batchSize)
	if err != nil {
		return 0, 0, false, fmt.Errorf("outbox: 讀取待派送事件失敗: %w", err)
	}
	if len(rows) == 0 {
		return 0, 0, false, nil
	}

	now := d.clock.Now().UTC()
	expiredIDs, toPublish := classifyBatch(rows, now, d.staleThreshold)

	wirePayloads := make([][]byte, len(toPublish))
	for i, row := range toPublish {
		wire := realtime.WireEvent{
			ID:   strconv.FormatInt(row.ID, 10),
			Room: row.Room,
			Type: row.Type,
			Data: json.RawMessage(row.Data),
			TS:   row.CreatedAt.UTC(),
		}
		b, merr := json.Marshal(wire)
		if merr != nil {
			return len(rows), 0, false, fmt.Errorf("outbox: 序列化事件 %d 失敗: %w", row.ID, merr)
		}
		wirePayloads[i] = b
	}

	var resyncPayload []byte
	if len(expiredIDs) > 0 {
		resyncPayload, err = realtime.MarshalControl(realtime.ControlMessage{Type: realtime.ControlSystemResync})
		if err != nil {
			return len(rows), 0, false, err
		}
	}

	// 在任何資料庫交易之外執行 Redis pipeline 發布。
	pipe := d.rdb.Pipeline()
	eventCmds := make([]*redis.IntCmd, len(toPublish))
	for i, b := range wirePayloads {
		eventCmds[i] = pipe.Publish(ctx, d.eventsChannel, b)
	}
	var resyncCmd *redis.IntCmd
	if len(expiredIDs) > 0 {
		resyncCmd = pipe.Publish(ctx, d.controlChannel, resyncPayload)
	}
	_, _ = pipe.Exec(ctx)

	var publishedIDs []int64
	var retryIDs []int64
	var retryErrs []string

	canceled := ctx.Err() != nil
	for i, row := range toPublish {
		if cerr := eventCmds[i].Err(); cerr != nil {
			if canceled && isContextError(cerr) {
				continue
			}
			retryIDs = append(retryIDs, row.ID)
			retryErrs = append(retryErrs, truncateError(cerr.Error()))
			continue
		}
		publishedIDs = append(publishedIDs, row.ID)
	}

	markExpired := false
	if len(expiredIDs) > 0 {
		if rerr := resyncCmd.Err(); rerr != nil {
			if !canceled || !isContextError(rerr) {
				errMsg := truncateError(fmt.Sprintf("發布 system.resync 失敗: %v", rerr))
				for _, id := range expiredIDs {
					retryIDs = append(retryIDs, id)
					retryErrs = append(retryErrs, errMsg)
				}
			}
		} else {
			markExpired = true
		}
	}

	// 若本輪完全因 ctx 取消而中斷且沒有任何結果需落庫，直接返回不記錄失敗。
	if len(publishedIDs) == 0 && !markExpired && len(retryIDs) == 0 {
		return len(rows), 0, false, ctx.Err()
	}

	// 以單一短交易寫回本批結果；使用獨立逾時確保優雅關機時已發布結果仍可落庫。
	updateTime := d.clock.Now().UTC()
	writeCtx, writeCancel := context.WithTimeout(context.WithoutCancel(ctx), dbOpTimeout)
	defer writeCancel()
	if err := d.tx.Run(writeCtx, func(ctx context.Context, tx db.Tx) error {
		q := sqlcgen.New(tx)
		if len(publishedIDs) > 0 {
			if err := q.MarkOutboxEventsPublished(ctx, sqlcgen.MarkOutboxEventsPublishedParams{
				PublishedAt: updateTime,
				Ids:         publishedIDs,
			}); err != nil {
				return fmt.Errorf("outbox: 標記已發布失敗: %w", err)
			}
		}
		if markExpired {
			if err := q.MarkOutboxEventsFailed(ctx, sqlcgen.MarkOutboxEventsFailedParams{
				FailedAt:  updateTime,
				LastError: expiredReason,
				Ids:       expiredIDs,
			}); err != nil {
				return fmt.Errorf("outbox: 標記過期事件失敗: %w", err)
			}
		}
		if len(retryIDs) > 0 {
			if err := q.RecordOutboxEventFailures(ctx, sqlcgen.RecordOutboxEventFailuresParams{
				Ids:        retryIDs,
				LastErrors: retryErrs,
			}); err != nil {
				return fmt.Errorf("outbox: 記錄重試失敗資訊失敗: %w", err)
			}
		}
		return nil
	}); err != nil {
		return len(rows), 0, false, err
	}

	expiredCount := 0
	if markExpired {
		expiredCount = len(expiredIDs)
		d.logger.WarnContext(ctx, "outbox：跳過過期積壓事件並已廣播 system.resync",
			slog.Int("expired_count", expiredCount),
		)
	}
	if len(retryIDs) > 0 {
		d.logger.WarnContext(ctx, "outbox：部分事件發布至 Redis 失敗，待下輪重試",
			slog.Int("retry_count", len(retryIDs)),
			slog.String("sample_error", retryErrs[0]),
		)
	}
	if d.metrics != nil {
		d.metrics.ObserveOutboxFailed(len(retryIDs) + expiredCount)
	}

	processed = len(publishedIDs) + expiredCount
	more = len(rows) == int(d.batchSize) && processed > 0
	return len(rows), processed, more, nil
}

func isContextError(err error) bool {
	return errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// classifyBatch 將待派送事件分為「已過期且應跳過的一般事件」與「需要發布的事件」。
// subscription.revoked 不套用過期丟棄規則，一律保留在 toPublish。
func classifyBatch(
	rows []sqlcgen.ListPendingOutboxEventsRow,
	now time.Time,
	staleThreshold time.Duration,
) (expiredIDs []int64, toPublish []sqlcgen.ListPendingOutboxEventsRow) {
	cutoff := now.Add(-staleThreshold)
	for _, row := range rows {
		if row.Type != realtime.EventSubscriptionRevoked && row.CreatedAt.Before(cutoff) {
			expiredIDs = append(expiredIDs, row.ID)
			continue
		}
		toPublish = append(toPublish, row)
	}
	return expiredIDs, toPublish
}

// refreshMetrics 查詢未發布總數與最舊事件年齡並更新監控指標。
func (d *Dispatcher) refreshMetrics(ctx context.Context) {
	if d.metrics == nil {
		return
	}
	statsCtx, cancel := context.WithTimeout(ctx, dbOpTimeout)
	defer cancel()
	stats, err := sqlcgen.New(d.pool).GetPendingOutboxStats(statsCtx)
	if err != nil {
		if ctx.Err() == nil {
			d.logger.WarnContext(ctx, "outbox：查詢待派送指標失敗", slog.Any("error", err))
		}
		return
	}
	if stats.PendingCount == 0 {
		d.metrics.SetOutboxPending(0, 0)
		return
	}
	age := d.clock.Now().UTC().Sub(stats.OldestCreatedAt.UTC())
	d.metrics.SetOutboxPending(stats.PendingCount, age)
}

// listenLoop 以專用連線執行 LISTEN outbox，收到通知時喚醒派送者；連線失敗時退避重連。
func (d *Dispatcher) listenLoop(ctx context.Context, wakeup chan<- struct{}) {
	delay := listenMinRetry
	for {
		connected, err := d.listenOnce(ctx, wakeup)
		if ctx.Err() != nil {
			return
		}
		if connected {
			delay = listenMinRetry
		}
		if err != nil {
			d.logger.WarnContext(ctx, "outbox：LISTEN 連線中斷，稍後重連", slog.Any("error", err))
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(delay):
		}
		delay = min(delay*2, listenMaxRetry)
	}
}

// listenOnce 建立一次 LISTEN 連線並持續等待通知，直到連線出錯或 ctx 取消。
func (d *Dispatcher) listenOnce(ctx context.Context, wakeup chan<- struct{}) (bool, error) {
	connectCtx, connectCancel := context.WithTimeout(ctx, dbOpTimeout)
	conn, err := pgx.ConnectConfig(connectCtx, d.pool.Config().ConnConfig.Copy())
	connectCancel()
	if err != nil {
		return false, fmt.Errorf("建立 LISTEN 連線失敗: %w", err)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), listenCloseTimeout)
		defer cancel()
		_ = conn.Close(closeCtx)
	}()

	listenCtx, listenCancel := context.WithTimeout(ctx, dbOpTimeout)
	_, err = conn.Exec(listenCtx, "LISTEN "+NotifyChannel)
	listenCancel()
	if err != nil {
		return false, fmt.Errorf("執行 LISTEN 失敗: %w", err)
	}
	// 重新建立 LISTEN 後主動喚醒一次，補上斷線期間可能遺漏的通知。
	select {
	case wakeup <- struct{}{}:
	default:
	}

	for {
		waitCtx, cancel := context.WithTimeout(ctx, listenWaitTimeout)
		_, err := conn.WaitForNotification(waitCtx)
		cancel()
		if err != nil {
			if ctx.Err() != nil {
				return true, nil
			}
			if errors.Is(err, context.DeadlineExceeded) {
				pingCtx, pingCancel := context.WithTimeout(ctx, listenCloseTimeout)
				perr := conn.Ping(pingCtx)
				pingCancel()
				if perr != nil {
					return true, fmt.Errorf("LISTEN 連線健康檢查失敗: %w", perr)
				}
				continue
			}
			return true, fmt.Errorf("等待 outbox 通知失敗: %w", err)
		}
		select {
		case wakeup <- struct{}{}:
		default:
		}
	}
}

// truncateError 截斷過長的錯誤訊息，避免寫入資料庫的 last_error 無限膨脹。
func truncateError(msg string) string {
	r := []rune(msg)
	if len(r) <= maxErrorLen {
		return msg
	}
	return string(r[:maxErrorLen])
}
