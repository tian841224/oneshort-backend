// Package observability 負責建立 log 與監控指標。
//
// 用途：本檔案建立 JSON 格式的 logger，以及 Prometheus 監控指標（HTTP 請求數與延遲、
// 交易重試、排程工作、資料庫與 Redis 是否可用、限流等），並提供需要 token 才能存取的 /metrics 端點。
package observability

import (
	"context"
	"crypto/subtle"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"
)

// ServiceName 是這個程序輸出的所有 log 與指標的 `service` 標籤。
const ServiceName = "backend"

// NewLogger 回傳帶有 env 與 service 標籤的 JSON 格式 slog logger，並設為預設 logger。
// 寫 log 只能用 slog；fmt.Print* 與 log 套件會被 lint 擋下。
func NewLogger(w io.Writer, env string, level slog.Level) *slog.Logger {
	l := slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: level})).
		With(slog.String("env", env), slog.String("service", ServiceName))
	slog.SetDefault(l)
	return l
}

// Metrics 持有 Prometheus 註冊表與共用的指標。每個指標都帶有 env 與 service 標籤。
type Metrics struct {
	gatherer   prometheus.Gatherer
	registerer prometheus.Registerer

	httpRequests            *prometheus.CounterVec
	httpDuration            *prometheus.HistogramVec
	txRetries               *prometheus.CounterVec
	jobRuns                 *prometheus.CounterVec
	jobDuration             *prometheus.HistogramVec
	schedulerLeader         prometheus.Gauge
	postgresAvailable       prometheus.Gauge
	redisAvailable          prometheus.Gauge
	rateLimitRejected       *prometheus.CounterVec
	rateLimitFallback       prometheus.Counter
	pinFailures             prometheus.Counter
	pinThrottled            *prometheus.CounterVec
	outboxUnpublished       prometheus.Gauge
	outboxOldestUnpublished prometheus.Gauge
	outboxFailed            prometheus.Counter
	wsConnections           prometheus.Gauge
	wsClosed                *prometheus.CounterVec
	wsSendBufferFull        prometheus.Counter
	realtimeDirectFailed    prometheus.Counter
}

// NewMetrics 註冊程序、Go runtime 與應用程式的指標。
func NewMetrics(env string) *Metrics {
	reg := prometheus.NewRegistry()
	wrapped := prometheus.WrapRegistererWith(prometheus.Labels{"env": env, "service": ServiceName}, reg)
	m := &Metrics{
		gatherer:   reg,
		registerer: wrapped,
		httpRequests: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "http_requests_total", Help: "HTTP requests by route template, method and status.",
		}, []string{"route", "method", "status"}),
		httpDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "http_request_duration_seconds", Help: "HTTP request latency by route template and method.",
			Buckets: prometheus.DefBuckets,
		}, []string{"route", "method"}),
		txRetries: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "tx_retries_total", Help: "Transactions retried after a serialization failure or deadlock.",
		}, []string{"reason"}),
		jobRuns: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "job_runs_total", Help: "Scheduled job executions by job and status.",
		}, []string{"job", "status"}),
		jobDuration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "job_duration_seconds", Help: "Scheduled job execution time.",
			Buckets: []float64{0.01, 0.05, 0.1, 0.5, 1, 5, 15, 60, 300},
		}, []string{"job"}),
		schedulerLeader: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "scheduler_is_leader", Help: "1 while this worker holds the scheduler leader lock.",
		}),
		postgresAvailable: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "postgres_available", Help: "1 when the last PostgreSQL ping succeeded.",
		}),
		redisAvailable: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "redis_available", Help: "1 when the last Redis ping succeeded.",
		}),
		rateLimitRejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ratelimit_rejected_total", Help: "Requests rejected by the rate limiter, by class.",
		}, []string{"class"}),
		rateLimitFallback: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "ratelimit_fallback_total", Help: "Rate limit decisions made by the in-memory fallback because Redis was unavailable.",
		}),
		pinFailures: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "identity_pin_failures_total", Help: "Total failed PIN verification attempts.",
		}),
		pinThrottled: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "identity_pin_throttled_total", Help: "Total PIN login requests throttled, by layer.",
		}, []string{"layer"}),
		outboxUnpublished: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "outbox_unpublished", Help: "Current number of unpublished outbox events.",
		}),
		outboxOldestUnpublished: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "outbox_oldest_unpublished_seconds", Help: "Age in seconds of the oldest unpublished outbox event.",
		}),
		outboxFailed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "outbox_failed_total", Help: "Total outbox publish failures and expired events.",
		}),
		wsConnections: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "ws_connections", Help: "Current number of active WebSocket connections on this instance.",
		}),
		wsClosed: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "ws_closed_total", Help: "Total closed WebSocket connections by close code.",
		}, []string{"code"}),
		wsSendBufferFull: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "ws_send_buffer_full_total", Help: "Total WebSocket connections closed because their send buffer was full.",
		}),
		realtimeDirectFailed: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "realtime_direct_publish_failed_total", Help: "Total direct realtime publish failures after commit.",
		}),
	}
	wrapped.MustRegister(
		collectors.NewGoCollector(),
		collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.httpRequests, m.httpDuration, m.txRetries, m.jobRuns, m.jobDuration,
		m.schedulerLeader, m.postgresAvailable, m.redisAvailable,
		m.rateLimitRejected, m.rateLimitFallback, m.pinFailures, m.pinThrottled,
		m.outboxUnpublished, m.outboxOldestUnpublished, m.outboxFailed,
		m.wsConnections, m.wsClosed, m.wsSendBufferFull, m.realtimeDirectFailed,
	)
	return m
}

// Register 加入其他套件提供的指標（例如資料庫連線池統計）。
func (m *Metrics) Register(cs ...prometheus.Collector) { m.registerer.MustRegister(cs...) }

// ObserveHTTP 記錄一個已完成的請求（當作 httpx.Observer 使用）。
// WebSocket 連線的「請求時間」是整段連線時長，只計次數，不記入延遲直方圖。
func (m *Metrics) ObserveHTTP(r *http.Request, route string, status int, elapsed time.Duration) {
	m.httpRequests.WithLabelValues(route, r.Method, strconv.Itoa(status)).Inc()
	if r.Method == http.MethodGet && r.URL.Path == "/ws" {
		return
	}
	m.httpDuration.WithLabelValues(route, r.Method).Observe(elapsed.Seconds())
}

// ObserveTxRetry 記錄一次交易重試；reason 是 SQLSTATE，例如 40001。
func (m *Metrics) ObserveTxRetry(reason string) { m.txRetries.WithLabelValues(reason).Inc() }

// ObserveJob 記錄一次排程工作的執行結果與耗時。
func (m *Metrics) ObserveJob(job, status string, elapsed time.Duration) {
	m.jobRuns.WithLabelValues(job, status).Inc()
	m.jobDuration.WithLabelValues(job).Observe(elapsed.Seconds())
}

// SetLeader 記錄這個程序是否持有排程器的 leader 鎖。
func (m *Metrics) SetLeader(leader bool) { m.schedulerLeader.Set(boolValue(leader)) }

// PostgresPingInterval、RedisPingInterval 是 WatchPostgres、WatchRedis 的檢查間隔。
const (
	PostgresPingInterval = 15 * time.Second
	RedisPingInterval    = 15 * time.Second
)

// WatchPostgres 定期 ping 資料庫並更新 postgres_available，直到 ctx 被取消。
func (m *Metrics) WatchPostgres(ctx context.Context, interval time.Duration, ping func(context.Context) error) {
	watch(ctx, interval, ping, m.postgresAvailable)
}

// WatchRedis 定期 ping Redis 並更新 redis_available，直到 ctx 被取消。
func (m *Metrics) WatchRedis(ctx context.Context, interval time.Duration, ping func(context.Context) error) {
	watch(ctx, interval, ping, m.redisAvailable)
}

// watch 立刻檢查一次，之後每隔 interval 檢查一次，把結果（1 可用、0 不可用）寫進 gauge。
func watch(ctx context.Context, interval time.Duration, ping func(context.Context) error, gauge prometheus.Gauge) {
	check := func() {
		pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		gauge.Set(boolValue(ping(pctx) == nil))
	}
	check()
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			check()
		}
	}
}

// ObserveRateLimitRejected 記錄一次被限流擋下的請求。
func (m *Metrics) ObserveRateLimitRejected(class string) {
	m.rateLimitRejected.WithLabelValues(class).Inc()
}

// ObserveRateLimitFallback 記錄一次因 Redis 不可用而改用單機記憶體限流的判斷。
func (m *Metrics) ObserveRateLimitFallback() { m.rateLimitFallback.Inc() }

// ObservePINFailure 記錄一次 PIN 驗證失敗。
func (m *Metrics) ObservePINFailure() { m.pinFailures.Inc() }

// ObservePINThrottled 記錄一次被 PIN 節流層擋下的請求。
func (m *Metrics) ObservePINThrottled(layer string) { m.pinThrottled.WithLabelValues(layer).Inc() }

// SetOutboxPending 更新目前未發布 outbox 事件數與最舊未發布事件的等待秒數。
func (m *Metrics) SetOutboxPending(count int64, oldestAge time.Duration) {
	m.outboxUnpublished.Set(float64(count))
	if oldestAge < 0 {
		oldestAge = 0
	}
	m.outboxOldestUnpublished.Set(oldestAge.Seconds())
}

// ObserveOutboxFailed 累加 outbox 發布失敗或過期標記失敗的次數。
func (m *Metrics) ObserveOutboxFailed(n int) {
	if n > 0 {
		m.outboxFailed.Add(float64(n))
	}
}

// IncWSConnections 記錄本實例新增一條 WebSocket 連線。
func (m *Metrics) IncWSConnections() { m.wsConnections.Inc() }

// DecWSConnections 記錄本實例減少一條 WebSocket 連線。
func (m *Metrics) DecWSConnections() { m.wsConnections.Dec() }

// ObserveWSClosed 記錄一次 WebSocket 連線關閉與對應的 close code。
func (m *Metrics) ObserveWSClosed(code int) {
	m.wsClosed.WithLabelValues(strconv.Itoa(code)).Inc()
}

// ObserveWSSendBufferFull 記錄一次因送出緩衝滿而關閉 WebSocket 連線的事件。
func (m *Metrics) ObserveWSSendBufferFull() { m.wsSendBufferFull.Inc() }

// ObserveRealtimeDirectPublishFailed 記錄一次 commit 後直接發布即時事件失敗。
func (m *Metrics) ObserveRealtimeDirectPublishFailed() { m.realtimeDirectFailed.Inc() }

// boolValue 把 bool 轉成指標用的 1 或 0。
func boolValue(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

// Handler 提供 /metrics。token 不是空字串時，請求必須帶 "Authorization: Bearer <token>"；
// 設定檢查會要求 local 以外的環境一定要有 token。
func (m *Metrics) Handler(token string) http.Handler {
	h := promhttp.HandlerFor(m.gatherer, promhttp.HandlerOpts{})
	if token == "" {
		return h
	}
	want := []byte("Bearer " + token)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), want) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	})
}
