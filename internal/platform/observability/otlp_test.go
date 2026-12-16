// 用途：以本機 HTTPS 接收端驗證各環境送出的 OTLP 訊號、欄位和停止行為。
package observability_test

import (
	"bytes"
	"context"
	"encoding/hex"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"
	collectlogs "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collecttrace "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	"google.golang.org/protobuf/proto"

	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/observability"
)

func TestTelemetry_ExportsOnlyEnabledSignals(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_TRACES_SAMPLER", "always_off")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_COUNT_LIMIT", "1")
	t.Setenv("OTEL_SPAN_ATTRIBUTE_VALUE_LENGTH_LIMIT", "2")
	t.Setenv("OTEL_LOGRECORD_ATTRIBUTE_COUNT_LIMIT", "1")
	t.Setenv("OTEL_LOGRECORD_ATTRIBUTE_VALUE_LENGTH_LIMIT", "2")
	t.Setenv("OTEL_BLRP_MAX_EXPORT_BATCH_SIZE", "1")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_EXPORTER_OTLP_COMPRESSION", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_COMPRESSION", "")
	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_COMPRESSION", "")
	requestID := strings.Repeat("a", 64)
	path := "/" + strings.Repeat("p", 255)
	route := "GET /" + strings.Repeat("r", 251)
	for _, tc := range []struct {
		name  string
		env   config.Env
		extra string
	}{
		{"demo/256", config.EnvDemo, ""},
		{"demo/257", config.EnvDemo, "x"},
		{"production", config.EnvProduction, ""},
		{"local", config.EnvLocal, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := tc.env
			var mu sync.Mutex
			received := make(map[string][][]byte)
			collector := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, err := io.ReadAll(r.Body)
				if err != nil || r.Method != http.MethodPost || r.Header.Get("Authorization") != "Bearer local+test" {
					t.Error("OTLP 請求內容或驗證標頭錯誤")
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				mu.Lock()
				received[r.URL.Path] = append(received[r.URL.Path], body)
				mu.Unlock()
				w.WriteHeader(http.StatusOK)
			}))
			defer collector.Close()
			cfg := config.Config{OTLPEndpoint: collector.URL + "/otlp/", OTLPHeaders: "Authorization=Bearer%20local+test"}
			cfg.AppEnv = env
			cfg.Environment.OTel.LogsOTLP = env == config.EnvDemo
			var output bytes.Buffer
			console := slog.New(slog.NewJSONHandler(&output, nil))
			telemetry, err := observability.NewTelemetry(t.Context(), cfg, console, collector.Client().Transport)
			require.NoError(t, err)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var active trace.Span
			if telemetry.Tracer != nil {
				ctx, active = telemetry.Tracer.Start(ctx, "GET /things/:id", trace.WithAttributes(
					attribute.String("http.request.method", "GET"), attribute.String("http.route", path+tc.extra),
					attribute.String("request_id", requestID)))
			}
			telemetry.Logger.With("account_id", "private-account").ErrorContext(ctx, "private-message",
				slog.String("error", "private-detail"), slog.String("stack", "private-stack"))
			telemetry.Logger.InfoContext(ctx, "HTTP 請求", slog.String("request_id", requestID),
				slog.String("route", route+tc.extra), slog.Int("status", 200), slog.Int64("duration_ms", 7),
				slog.String("account_id", "private-account"), slog.String("url", "/things/private-id"))
			if active != nil {
				active.SetAttributes(attribute.Int("http.response.status_code", 200))
				active.End()
			}
			if env == config.EnvDemo {
				// 一次請求經過 Recover、ErrorWriter 與 AccessLog，核對實際送出的三筆日誌。
				ew := httpx.ErrorWriter{Logger: telemetry.Logger}
				engine := httpx.NewEngine(ew)
				engine.Use(httpx.RequestID(), httpx.Observe(httpx.AccessLog(telemetry.Logger)), httpx.Recover(ew))
				engine.GET("/things/:id", httpx.Observe(func(*http.Request, string, int, time.Duration) {
					panic("private-panic")
				}))
				req := httptest.NewRequestWithContext(t.Context(), http.MethodGet, "/things/private-id", nil)
				req.Header.Set("X-Request-ID", requestID)
				rec := httptest.NewRecorder()
				engine.ServeHTTP(rec, req)
				require.Equal(t, http.StatusInternalServerError, rec.Code)
			}
			cancel()
			stop, done := context.WithTimeout(t.Context(), 5*time.Second)
			defer done()
			require.NoError(t, telemetry.Shutdown(stop))
			mu.Lock()
			defer mu.Unlock()
			require.Contains(t, output.String(), "private-message")
			if env == config.EnvLocal {
				require.Nil(t, telemetry.Tracer)
				require.Empty(t, received)
				return
			}
			require.Len(t, received["/otlp/v1/traces"], 1)
			traces := new(collecttrace.ExportTraceServiceRequest)
			require.NoError(t, proto.Unmarshal(received["/otlp/v1/traces"][0], traces))
			require.Len(t, traces.ResourceSpans, 1)
			rs := traces.ResourceSpans[0]
			attrs := map[string]string{}
			for _, attr := range rs.Resource.Attributes {
				attrs[attr.Key] = attr.Value.GetStringValue()
			}
			require.Equal(t, map[string]string{
				"deployment.environment": string(env), "service.name": "oneshort-backend",
				"service.namespace": "oneshort", "env": string(env), "service": "backend",
			}, attrs)
			require.Len(t, rs.ScopeSpans, 1)
			require.Len(t, rs.ScopeSpans[0].Spans, 1)
			span := rs.ScopeSpans[0].Spans[0]
			require.Equal(t, "GET /things/:id", span.Name)
			require.Equal(t, map[string]any{
				"http.request.method": "GET", "http.route": path,
				"request_id": requestID, "http.response.status_code": int64(200),
			}, receivedFields(span.Attributes))
			require.Contains(t, output.String(), hex.EncodeToString(span.TraceId))
			if env == config.EnvProduction {
				require.Len(t, received, 1)
				return
			}
			require.Len(t, received, 2)
			var records []*logspb.LogRecord
			for _, raw := range received["/otlp/v1/logs"] {
				require.NotContains(t, string(raw), "private-")
				logs := new(collectlogs.ExportLogsServiceRequest)
				require.NoError(t, proto.Unmarshal(raw, logs))
				require.Len(t, logs.ResourceLogs, 1)
				require.True(t, proto.Equal(rs.Resource, logs.ResourceLogs[0].Resource))
				require.Len(t, logs.ResourceLogs[0].ScopeLogs, 1)
				records = append(records, logs.ResourceLogs[0].ScopeLogs[0].LogRecords...)
			}
			require.Len(t, records, 5)
			record := records[0]
			require.Equal(t, "後端事件", record.Body.GetStringValue())
			require.Equal(t, "ERROR", record.SeverityText)
			require.Equal(t, span.TraceId, record.TraceId)
			require.Equal(t, span.SpanId, record.SpanId)
			access := records[1]
			require.Equal(t, "HTTP 請求", access.Body.GetStringValue())
			require.Equal(t, span.TraceId, access.TraceId)
			require.Equal(t, map[string]any{
				"request_id": requestID, "route": route, "status": int64(200), "duration_ms": int64(7),
			}, receivedFields(access.Attributes))
			require.Equal(t, "處理請求時發生 panic", records[2].Body.GetStringValue())
			require.Equal(t, map[string]any{"request_id": requestID}, receivedFields(records[2].Attributes))
			require.Equal(t, "請求處理失敗", records[3].Body.GetStringValue())
			require.Equal(t, map[string]any{"request_id": requestID, "route": "GET /things/:id"}, receivedFields(records[3].Attributes))
			require.Equal(t, "HTTP 請求", records[4].Body.GetStringValue())
			fields := receivedFields(records[4].Attributes)
			require.GreaterOrEqual(t, fields["duration_ms"], int64(0))
			delete(fields, "duration_ms")
			require.Equal(t, map[string]any{
				"request_id": requestID, "route": "GET /things/:id", "status": int64(http.StatusInternalServerError),
			}, fields)
		})
	}
}

func receivedFields(attrs []*commonpb.KeyValue) map[string]any {
	fields := make(map[string]any, len(attrs))
	for _, a := range attrs {
		if _, ok := a.Value.Value.(*commonpb.AnyValue_IntValue); ok {
			fields[a.Key] = a.Value.GetIntValue()
		} else {
			fields[a.Key] = a.Value.GetStringValue()
		}
	}
	return fields
}

func TestTelemetry_RejectsUnapprovedResourceFieldsBeforeExport(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "contact=private-value")
	cfg := config.Config{OTLPEndpoint: "https://collector.example/otlp", OTLPHeaders: "Authorization=Bearer%20example"}
	cfg.AppEnv = config.EnvDemo
	tel, err := observability.NewTelemetry(t.Context(), cfg, slog.Default(), nil)
	if tel != nil {
		stop, done := context.WithTimeout(t.Context(), time.Second)
		defer done()
		require.NoError(t, tel.Shutdown(stop))
	}
	require.ErrorContains(t, err, "OTEL_RESOURCE_ATTRIBUTES")
	require.NotContains(t, err.Error(), "private-value")
}

// stalledCollector 讓每一批都等到傳送逾時，不依賴真實網路或系統時間。
type stalledCollector struct {
	traces  atomic.Int32
	logs    atomic.Int32
	release chan struct{}
}

func (s *stalledCollector) RoundTrip(r *http.Request) (*http.Response, error) {
	_ = r.Body.Close()
	switch r.URL.Path {
	case "/v1/traces":
		s.traces.Add(1)
	case "/v1/logs":
		s.logs.Add(1)
	}
	select {
	case <-r.Context().Done():
		return nil, r.Context().Err()
	case <-s.release:
		return &http.Response{StatusCode: http.StatusOK, Body: http.NoBody}, nil
	}
}

func TestTelemetry_FullQueuesDoNotBlockRequestsOrExtendShutdown(t *testing.T) {
	t.Setenv("OTEL_RESOURCE_ATTRIBUTES", "")
	t.Setenv("OTEL_BSP_MAX_EXPORT_BATCH_SIZE", "512")
	t.Setenv("OTEL_BLRP_MAX_EXPORT_BATCH_SIZE", "512")
	synctest.Test(t, func(t *testing.T) {
		cfg := config.Config{OTLPEndpoint: "https://collector.example", OTLPHeaders: "Authorization=Bearer%20example"}
		cfg.AppEnv = config.EnvDemo
		cfg.Environment.OTel.LogsOTLP = true
		collector := &stalledCollector{release: make(chan struct{})}
		tel, err := observability.NewTelemetry(t.Context(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)), collector)
		require.NoError(t, err)

		// 先讓兩種訊號各有一批等待回應，再各送出超過佇列容量的筆數。
		start := time.Now()
		for _, n := range []int{2048, 2049} {
			for range n {
				ctx, span := tel.Tracer.Start(t.Context(), "GET /things/:id")
				tel.Logger.InfoContext(ctx, "HTTP 請求")
				span.End()
			}
			synctest.Wait()
		}
		elapsed := time.Since(start)
		traces, logs := collector.traces.Load(), collector.logs.Load()
		stop, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		err = tel.Shutdown(stop)
		// 停機期限不等於 SDK 背景工作已經結束。讓尚未傳完的批次離開測試。
		close(collector.release)
		synctest.Wait()
		require.Zero(t, elapsed)
		require.EqualValues(t, 1, traces)
		require.EqualValues(t, 1, logs)
		require.ErrorIs(t, err, context.DeadlineExceeded)
		require.Equal(t, 5*time.Second, time.Since(start))
	})
}
