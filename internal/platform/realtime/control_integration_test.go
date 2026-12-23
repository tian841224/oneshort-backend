//go:build integration

// 用途：rt:control 的整合測試（需要真的 Redis）：訂閱建立後先呼叫 Reset、收到別的實例發布的
// session.revoked，以及 Redis 連不上時持續重試、ctx 取消後正常結束。
// 測試共用同一個 Redis 頻道，只比對自己產生的 session ID。

package realtime_test

import (
	"context"
	"io"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/redisx"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

func TestControl_DeliversSessionRevokedToSubscriber(t *testing.T) {
	sub := realtime.NewControl(testkit.NewRedis(t), quiet)
	pub := realtime.NewControl(testkit.NewRedis(t), quiet)
	want := uuid.New()
	reset := make(chan struct{}, 10)
	got := make(chan uuid.UUID, 100)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- sub.Run(ctx, realtime.ControlHandlers{
			SessionRevoked: func(id uuid.UUID) { got <- id },
			Reset:          func() { reset <- struct{}{} },
		})
	}()
	select {
	case <-reset:
	case <-time.After(5 * time.Second):
		t.Fatal("訂閱建立後沒有呼叫 Reset")
	}

	require.NoError(t, pub.PublishSessionRevoked(context.Background(), want))

	deadline := time.After(5 * time.Second)
	for received := false; !received; {
		select {
		case id := <-got:
			received = id == want
		case <-deadline:
			t.Fatal("沒有收到 session.revoked")
		}
	}
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消後 Run 沒有結束")
	}
}

func TestControl_StopsWhileRedisIsUnreachable(t *testing.T) {
	rdb, err := redisx.Open("redis://127.0.0.1:1/0", "oneshort-test")
	require.NoError(t, err)
	t.Cleanup(func() { _ = rdb.Close() })
	ctl := realtime.NewControl(rdb, quiet)
	require.Error(t, ctl.PublishSessionRevoked(context.Background(), uuid.New()), "連不上時發布回傳錯誤")

	ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- ctl.Run(ctx, realtime.ControlHandlers{Reset: func() { t.Error("沒有連上不應該呼叫 Reset") }})
	}()

	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消後 Run 沒有結束")
	}
}

func TestControl_DeliversAccountSessionsRevokedToSubscriber(t *testing.T) {
	rdb := testkit.NewRedis(t)
	sub := realtime.NewControl(rdb, quiet)
	want := uuid.New()
	reset := make(chan struct{}, 10)
	got := make(chan uuid.UUID, 100)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- sub.Run(ctx, realtime.ControlHandlers{
			AccountSessionsRevoked: func(id uuid.UUID) { got <- id },
			Reset:                  func() { reset <- struct{}{} },
		})
	}()
	select {
	case <-reset:
	case <-time.After(5 * time.Second):
		t.Fatal("訂閱建立後沒有呼叫 Reset")
	}

	// 由獨立後台直接發布，頻道與 JSON 寫成固定文字以驗證對外約定。
	require.NoError(t, rdb.Publish(t.Context(), "rt:control", `{"type":"account.sessions_revoked","account_id":"`+want.String()+`"}`).Err())

	deadline := time.After(5 * time.Second)
	for received := false; !received; {
		select {
		case id := <-got:
			received = id == want
		case <-deadline:
			t.Fatal("沒有收到 account.sessions_revoked")
		}
	}
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消後 Run 沒有結束")
	}
}

func TestControl_DeliversSystemResyncToSubscriber(t *testing.T) {
	sub := realtime.NewControl(testkit.NewRedis(t), quiet)
	pub := realtime.NewControl(testkit.NewRedis(t), quiet)
	reset := make(chan struct{}, 10)
	got := make(chan struct{}, 10)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- sub.Run(ctx, realtime.ControlHandlers{
			SystemResync: func() { got <- struct{}{} },
			Reset:        func() { reset <- struct{}{} },
		})
	}()
	select {
	case <-reset:
	case <-time.After(5 * time.Second):
		t.Fatal("訂閱建立後沒有呼叫 Reset")
	}

	require.NoError(t, pub.PublishSystemResync(context.Background()))

	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("沒有收到 system.resync")
	}
	cancel()
	select {
	case err := <-done:
		require.NoError(t, err)
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 取消後 Run 沒有結束")
	}
}
