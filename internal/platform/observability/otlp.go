// 用途：管理後端伺服器的追蹤與日誌，停止時送出剩餘的批次。
package observability

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"

	"github.com/tian841224/oneshort-backend/internal/platform/config"
)

const (
	exportTimeout = 3 * time.Second
	// 追蹤與日誌各有四個 HTTP 欄位，長度須能容納路由樣板與請求識別碼。
	maxSignalFields      = 4
	maxSignalFieldLength = 256
)

// Telemetry 由伺服器持有。未啟用外送時沿用原本的 logger，Tracer 為 nil。
type Telemetry struct {
	Logger *slog.Logger
	Tracer trace.Tracer

	traces *sdktrace.TracerProvider
	logs   *sdklog.LoggerProvider
}

// NewTelemetry 僅對注入的服務啟用追蹤與日誌。預設 logger 仍只寫 stdout，
// 避免匯出器自己的錯誤被排入同一批待送日誌。
func NewTelemetry(ctx context.Context, cfg config.Config, console *slog.Logger, transport http.RoundTripper) (*Telemetry, error) {
	auth, err := cfg.OTLPAuthorization()
	if err != nil {
		return nil, err
	}
	t := &Telemetry{Logger: console}
	if auth == "" {
		return t, nil
	}
	base := strings.TrimRight(cfg.OTLPEndpoint, "/")
	headers := map[string]string{"Authorization": auth}
	client := &http.Client{
		Transport: transport,
		Timeout:   exportTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	res := resource.NewSchemaless(
		attribute.String("deployment.environment", string(cfg.AppEnv)),
		attribute.String("service.namespace", "oneshort"),
		attribute.String("service.name", "oneshort-backend"),
		attribute.String("env", string(cfg.AppEnv)),
		attribute.String("service", ServiceName),
	)
	// SDK 會合併環境提供的資源屬性。同名欄位由服務覆寫，其餘欄位不得外送。
	for _, attr := range resource.Environment().Attributes() {
		if !res.Set().HasValue(attr.Key) {
			return nil, errors.New("OTEL_RESOURCE_ATTRIBUTES 含有未允許的監控欄位")
		}
	}
	traces, err := otlptracehttp.New(ctx,
		otlptracehttp.WithEndpointURL(base+"/v1/traces"), otlptracehttp.WithHeaders(headers),
		otlptracehttp.WithHTTPClient(client), otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
	)
	if err != nil {
		return nil, errors.New("無法初始化 OTLP 追蹤")
	}
	h := signalHandler{Handler: console.Handler()}
	if cfg.Environment.OTel.LogsOTLP {
		logs, err := otlploghttp.New(ctx,
			otlploghttp.WithEndpointURL(base+"/v1/logs"), otlploghttp.WithHeaders(headers),
			otlploghttp.WithHTTPClient(client), otlploghttp.WithRetry(otlploghttp.RetryConfig{Enabled: false}),
		)
		if err != nil {
			stop, cancel := context.WithTimeout(context.WithoutCancel(ctx), exportTimeout)
			defer cancel()
			_ = traces.Shutdown(stop)
			return nil, errors.New("無法初始化 OTLP 日誌")
		}
		t.logs = sdklog.NewLoggerProvider(sdklog.WithResource(res),
			sdklog.WithAttributeCountLimit(maxSignalFields), sdklog.WithAttributeValueLengthLimit(maxSignalFieldLength),
			sdklog.WithProcessor(sdklog.NewBatchProcessor(logExporter{logs},
				sdklog.WithMaxQueueSize(2048), sdklog.WithExportTimeout(exportTimeout))),
		)
		h.remote = otelslog.NewHandler("oneshort", otelslog.WithLoggerProvider(t.logs))
	}
	t.traces = sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithSampler(sdktrace.AlwaysSample()),
		sdktrace.WithRawSpanLimits(sdktrace.SpanLimits{
			AttributeCountLimit: maxSignalFields, AttributeValueLengthLimit: maxSignalFieldLength,
		}),
		sdktrace.WithBatcher(spanExporter{traces}, sdktrace.WithMaxQueueSize(2048), sdktrace.WithExportTimeout(exportTimeout)))
	t.Tracer = t.traces.Tracer("oneshort/http")
	t.Logger = slog.New(h)
	return t, nil
}

// Shutdown 同時送出兩種訊號的剩餘批次，避免追蹤耗盡期限後，日誌處理器無法開始關閉。
func (t *Telemetry) Shutdown(ctx context.Context) error {
	var wg sync.WaitGroup
	var traceErr, logErr error
	if t.traces != nil {
		wg.Go(func() { traceErr = t.traces.Shutdown(ctx) })
	}
	if t.logs != nil {
		logErr = t.logs.Shutdown(ctx)
	}
	wg.Wait()
	return errors.Join(traceErr, logErr)
}

// 匯出器的錯誤可能含有網址與對方回應的原文。SDK 記錄前只保留失敗的訊號類別。
type spanExporter struct{ sdktrace.SpanExporter }

func (e spanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	if err := e.SpanExporter.ExportSpans(ctx, spans); err != nil {
		return errors.New("OTLP 追蹤傳送失敗")
	}
	return nil
}

type logExporter struct{ sdklog.Exporter }

func (e logExporter) Export(ctx context.Context, logs []sdklog.Record) error {
	if err := e.Exporter.Export(ctx, logs); err != nil {
		return errors.New("OTLP 日誌傳送失敗")
	}
	return nil
}

// signalHandler 將追蹤識別碼寫入 stdout。With 與 WithGroup 的任意附加欄位僅供本機使用。
type signalHandler struct {
	slog.Handler
	remote slog.Handler
}

func (h signalHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	h.Handler = h.Handler.WithAttrs(attrs)
	return h
}

func (h signalHandler) WithGroup(name string) slog.Handler {
	h.Handler = h.Handler.WithGroup(name)
	return h
}

func (h signalHandler) Handle(ctx context.Context, r slog.Record) error {
	if sc := trace.SpanContextFromContext(ctx); sc.IsSampled() {
		r = r.Clone()
		r.AddAttrs(slog.String("trace_id", sc.TraceID().String()), slog.String("span_id", sc.SpanID().String()))
	}
	err := h.Handler.Handle(ctx, r)
	if h.remote == nil || !h.remote.Enabled(ctx, r.Level) {
		return err
	}
	// 重新建立外送紀錄，避免訊息、錯誤原因、堆疊與結構化個資從 stdout 流入雲端。
	out := slog.NewRecord(r.Time, r.Level, "後端事件", 0)
	switch r.Message {
	case "HTTP 請求", "請求處理失敗", "處理請求時發生 panic":
		out.Message = r.Message
		r.Attrs(func(a slog.Attr) bool {
			switch a.Key {
			case "request_id", "route", "status", "duration_ms":
				out.AddAttrs(a)
			}
			return true
		})
	}
	return errors.Join(err, h.remote.Handle(ctx, out))
}
