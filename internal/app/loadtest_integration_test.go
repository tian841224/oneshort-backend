//go:build integration && loadtest

// 用途：本機一次性資料庫與 Redis 的高並發壓力測試，量測建隊、申請、審核與大廳聊天的延遲與 outbox 積壓。
// 一般整合測試不會執行本檔；需明確帶上 -tags "integration loadtest" 執行。
// 預設僅記錄延遲統計不做門檻判定；設定環境變數 ONESHORT_LOADTEST_MAX_P95（例如 200ms）時，各階段 p95 超過上限即判定失敗。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

type latencyReport struct {
	name      string
	total     int
	errors    int64
	firstErr  error
	elapsed   time.Duration
	latencies []time.Duration
}

type stubClientOp struct {
	realtime.ClientOpHandler
	name string
}

func (s stubClientOp) Op() string { return s.name }

func loadtestMaxP95(t *testing.T) time.Duration {
	t.Helper()
	raw := strings.TrimSpace(os.Getenv("ONESHORT_LOADTEST_MAX_P95"))
	if raw == "" {
		return 0
	}
	d, err := time.ParseDuration(raw)
	require.NoError(t, err, "ONESHORT_LOADTEST_MAX_P95=%q 格式無效", raw)
	require.Greater(t, d, time.Duration(0), "ONESHORT_LOADTEST_MAX_P95 必須大於 0")
	return d
}

func summarizeLatency(t *testing.T, r latencyReport) time.Duration {
	t.Helper()
	slices.Sort(r.latencies)
	pct := func(p float64) time.Duration {
		if len(r.latencies) == 0 {
			return 0
		}
		idx := int(float64(len(r.latencies)-1) * p)
		return r.latencies[idx]
	}
	ops := float64(r.total) / r.elapsed.Seconds()
	p50, p95, p99, maxLat := pct(0.50), pct(0.95), pct(0.99), pct(1.0)
	t.Logf("[壓測] %-16s total=%d errors=%d elapsed=%s qps=%.1f p50=%s p95=%s p99=%s max=%s",
		r.name, r.total, r.errors, r.elapsed.Round(time.Millisecond), ops,
		p50.Round(time.Millisecond), p95.Round(time.Millisecond), p99.Round(time.Millisecond), maxLat.Round(time.Millisecond))
	return p95
}

func assertStageOK(t *testing.T, r latencyReport, maxP95 time.Duration) time.Duration {
	t.Helper()
	p95 := summarizeLatency(t, r)
	require.Zero(t, r.errors, "階段 %s 發生 %d 筆錯誤，首筆錯誤：%v", r.name, r.errors, r.firstErr)
	if maxP95 > 0 {
		require.LessOrEqual(t, p95, maxP95, "階段 %s p95=%s 超過上限 %s", r.name, p95, maxP95)
	}
	return p95
}

func findClientOp(ops []realtime.ClientOpHandler, name string) (realtime.ClientOpHandler, bool) {
	for _, op := range ops {
		if op.Op() == name {
			return op, true
		}
	}
	return nil, false
}

func runStage(name string, total, workers int, fn func(i int) error) latencyReport {
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		errCount  atomic.Int64
		firstErr  error
		latencies = make([]time.Duration, 0, total)
		jobs      = make(chan int, total)
	)
	for i := range total {
		jobs <- i
	}
	close(jobs)

	start := time.Now()
	for range workers {
		wg.Go(func() {
			for i := range jobs {
				t0 := time.Now()
				err := fn(i)
				dur := time.Since(t0)
				mu.Lock()
				latencies = append(latencies, dur)
				if err != nil && firstErr == nil {
					firstErr = err
				}
				mu.Unlock()
				if err != nil {
					errCount.Add(1)
				}
			}
		})
	}
	wg.Wait()
	return latencyReport{
		name:      name,
		total:     total,
		errors:    errCount.Load(),
		firstErr:  firstErr,
		elapsed:   time.Since(start),
		latencies: latencies,
	}
}

func TestLoadtestHelpers_StageErrorAndClientOpLookup(t *testing.T) {
	t.Run("runStage captures error count and first error", func(t *testing.T) {
		report := runStage("helper_check", 6, 3, func(i int) error {
			if i == 2 || i == 4 {
				return fmt.Errorf("boom-%d", i)
			}
			return nil
		})
		require.Len(t, report.latencies, 6)
		require.Equal(t, int64(2), report.errors)
		require.Error(t, report.firstErr)
		require.Contains(t, report.firstErr.Error(), "boom-")
	})

	t.Run("findClientOp matches by name regardless of order", func(t *testing.T) {
		ops := []realtime.ClientOpHandler{
			stubClientOp{name: "other.op"},
			stubClientOp{name: "chat.send"},
		}
		got, ok := findClientOp(ops, "chat.send")
		require.True(t, ok)
		require.Equal(t, "chat.send", got.Op())

		_, ok = findClientOp(ops, "missing.op")
		require.False(t, ok)
	})

	t.Run("loadtestMaxP95 parses optional threshold", func(t *testing.T) {
		t.Setenv("ONESHORT_LOADTEST_MAX_P95", "")
		require.Zero(t, loadtestMaxP95(t))

		t.Setenv("ONESHORT_LOADTEST_MAX_P95", "200ms")
		require.Equal(t, 200*time.Millisecond, loadtestMaxP95(t))
	})
}

func TestLoadPeak2x_PartyAndChat(t *testing.T) {
	const (
		partyCount = 40
		workers    = 10
		chatCount  = 80
	)
	maxP95 := loadtestMaxP95(t)
	ctx := t.Context()
	chatCtx := context.WithoutCancel(ctx)
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)

	leaders := make([]partyActor, partyCount)
	applicants := make([]partyActor, partyCount)
	for i := range partyCount {
		leaders[i] = s.member(t, fmt.Sprintf("LDL%04d", i), 80)
		applicants[i] = s.member(t, fmt.Sprintf("LDA%04d", i), 60)
	}

	// 1. 建隊
	parties := make([]partyBody, partyCount)
	createReport := runStage("create_party", partyCount, workers, func(i int) error {
		body := createBody(leaders[i].characterID, raid, `"requires_approval":true`, `"slots":[{},{}]`)
		r, _, err := s.sendRequest(ctx, http.MethodPost, "/parties", randomIP(), leaders[i].token, body)
		if err != nil {
			return fmt.Errorf("create[%d] request: %w", i, err)
		}
		if r.status != http.StatusCreated {
			return fmt.Errorf("create[%d] status=%d body=%s", i, r.status, string(r.body))
		}
		if err := json.Unmarshal(r.body, &parties[i]); err != nil {
			return fmt.Errorf("create[%d] decode: %w (body=%s)", i, err, string(r.body))
		}
		return nil
	})
	createP95 := assertStageOK(t, createReport, maxP95)

	// 2. 申請
	appIDs := make([]uuid.UUID, partyCount)
	applyReport := runStage("apply_party", partyCount, workers, func(i int) error {
		body := fmt.Sprintf(`{"character_id":%q}`, applicants[i].characterID)
		r, _, err := s.sendRequest(ctx, http.MethodPost, "/parties/"+parties[i].ID.String()+"/applications", randomIP(), applicants[i].token, body)
		if err != nil {
			return fmt.Errorf("apply[%d] request: %w", i, err)
		}
		if r.status != http.StatusCreated {
			return fmt.Errorf("apply[%d] status=%d body=%s", i, r.status, string(r.body))
		}
		var out struct {
			ID uuid.UUID `json:"id"`
		}
		if err := json.Unmarshal(r.body, &out); err != nil {
			return fmt.Errorf("apply[%d] decode: %w (body=%s)", i, err, string(r.body))
		}
		appIDs[i] = out.ID
		return nil
	})
	applyP95 := assertStageOK(t, applyReport, maxP95)

	// 3. 審核接受
	reviewReport := runStage("review_accept", partyCount, workers, func(i int) error {
		path := fmt.Sprintf("/parties/%s/applications/%s", parties[i].ID, appIDs[i])
		r, _, err := s.sendRequest(ctx, http.MethodPatch, path, randomIP(), leaders[i].token, `{"action":"accept"}`)
		if err != nil {
			return fmt.Errorf("review[%d] request: %w", i, err)
		}
		if r.status != http.StatusOK {
			return fmt.Errorf("review[%d] status=%d body=%s", i, r.status, string(r.body))
		}
		return nil
	})
	reviewP95 := assertStageOK(t, reviewReport, maxP95)

	// 4. 大廳聊天寫入（走真實 chat.send op 處理路徑）
	chatOp, ok := findClientOp(s.container.Messaging.ClientOps(), "chat.send")
	require.True(t, ok, "找不到 chat.send WebSocket op")
	chatPrincipals := make([]principal.Principal, partyCount)
	for i := range partyCount {
		p, err := s.container.Identity.Resolve(ctx, leaders[i].token)
		require.NoError(t, err)
		chatPrincipals[i] = p
	}
	chatReport := runStage("lobby_chat_send", chatCount, workers, func(i int) error {
		p := chatPrincipals[i%partyCount]
		payload, err := json.Marshal(map[string]any{
			"room":          "lobby",
			"client_msg_id": uuid.NewString(),
			"body":          fmt.Sprintf("壓測訊息 #%d", i),
		})
		if err != nil {
			return err
		}
		_, err = chatOp.Handle(chatCtx, p, payload)
		return err
	})
	chatP95 := assertStageOK(t, chatReport, maxP95)

	// 檢視 outbox 寫入筆數（此基準未啟動派送者，派送延遲需於含 worker 的環境量測）
	var pending int64
	var oldestAt *time.Time
	err := s.pool.QueryRow(ctx, `
		SELECT count(*), min(created_at)
		FROM platform.outbox_events
		WHERE published_at IS NULL`).Scan(&pending, &oldestAt)
	require.NoError(t, err)
	oldest := 0.0
	if oldestAt != nil {
		oldest = s.clk.Now().Sub(*oldestAt).Seconds()
	}
	t.Logf("[壓測] outbox pending=%d oldest_age_seconds=%.3f (no dispatcher running)", pending, oldest)
	t.Logf("[壓測] p95 summary: create=%s apply=%s review=%s chat=%s", createP95, applyP95, reviewP95, chatP95)
}
