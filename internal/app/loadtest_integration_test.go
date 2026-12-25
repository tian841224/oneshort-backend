//go:build integration && loadtest

// 用途：本機一次性資料庫與 Redis 的高並發壓力測試，量測建隊、申請、審核與大廳聊天的延遲與 outbox 積壓。
// 一般整合測試不會執行本檔；需明確帶上 -tags "integration loadtest" 執行。

package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type latencyReport struct {
	name      string
	total     int
	errors    int64
	elapsed   time.Duration
	latencies []time.Duration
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

func runStage(name string, total, workers int, fn func(i int) error) latencyReport {
	var (
		wg        sync.WaitGroup
		mu        sync.Mutex
		errCount  atomic.Int64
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
				if err := fn(i); err != nil {
					errCount.Add(1)
				}
				dur := time.Since(t0)
				mu.Lock()
				latencies = append(latencies, dur)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	return latencyReport{
		name:      name,
		total:     total,
		errors:    errCount.Load(),
		elapsed:   time.Since(start),
		latencies: latencies,
	}
}

func TestLoadPeak2x_PartyAndChat(t *testing.T) {
	const (
		partyCount = 40
		workers    = 10
		chatCount  = 80
	)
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
		r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), leaders[i].token, body)
		if r.status != http.StatusCreated {
			return fmt.Errorf("create status=%d body=%s", r.status, string(r.body))
		}
		r.decode(t, &parties[i])
		return nil
	})
	createP95 := summarizeLatency(t, createReport)
	require.Zero(t, createReport.errors)

	// 2. 申請
	appIDs := make([]uuid.UUID, partyCount)
	applyReport := runStage("apply_party", partyCount, workers, func(i int) error {
		body := fmt.Sprintf(`{"character_id":%q}`, applicants[i].characterID)
		r, _ := s.send(t, http.MethodPost, "/parties/"+parties[i].ID.String()+"/applications", randomIP(), applicants[i].token, body)
		if r.status != http.StatusCreated {
			return fmt.Errorf("apply status=%d body=%s", r.status, string(r.body))
		}
		var out struct {
			ID uuid.UUID `json:"id"`
		}
		r.decode(t, &out)
		appIDs[i] = out.ID
		return nil
	})
	applyP95 := summarizeLatency(t, applyReport)
	require.Zero(t, applyReport.errors)

	// 3. 審核接受
	reviewReport := runStage("review_accept", partyCount, workers, func(i int) error {
		path := fmt.Sprintf("/parties/%s/applications/%s", parties[i].ID, appIDs[i])
		r, _ := s.send(t, http.MethodPatch, path, randomIP(), leaders[i].token, `{"action":"accept"}`)
		if r.status != http.StatusOK {
			return fmt.Errorf("review status=%d body=%s", r.status, string(r.body))
		}
		return nil
	})
	reviewP95 := summarizeLatency(t, reviewReport)
	require.Zero(t, reviewReport.errors)

	// 4. 大廳聊天寫入（走真實 chat.send op 處理路徑）
	chatOp := s.container.Messaging.ClientOps()[0]
	chatPrincipals := make([]principal.Principal, partyCount)
	for i := range partyCount {
		p, err := s.container.Identity.Resolve(t.Context(), leaders[i].token)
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
		_, err = chatOp.Handle(context.WithoutCancel(t.Context()), p, payload)
		return err
	})
	chatP95 := summarizeLatency(t, chatReport)
	require.Zero(t, chatReport.errors)

	// 檢視 outbox 寫入筆數（此基準未啟動派送者，派送延遲需於含 worker 的環境量測）
	var pending int64
	var oldestAt *time.Time
	err := s.pool.QueryRow(t.Context(), `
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
