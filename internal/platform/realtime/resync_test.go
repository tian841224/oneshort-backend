// 用途：驗證重新同步不阻塞訊息接收，並限制重疊驗證與關機工作。

package realtime

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type controlledResyncResolver struct {
	*fakeResolver
	started chan context.Context
	active  atomic.Int32
	max     atomic.Int32
	result  chan principal.Principal
}

func (r *controlledResyncResolver) Resolve(ctx context.Context, _ string) (principal.Principal, error) {
	active := r.active.Add(1)
	defer r.active.Add(-1)
	for previous := r.max.Load(); active > previous; previous = r.max.Load() {
		if r.max.CompareAndSwap(previous, active) {
			break
		}
	}
	r.started <- ctx
	select {
	case <-ctx.Done():
		return principal.Principal{}, ctx.Err()
	case p := <-r.result:
		return p, nil
	}
}

func TestGateway_ResyncReturnsBeforeSessionValidation(t *testing.T) {
	gw, server, client := pausedGatewayConnection(t)
	res := &controlledResyncResolver{fakeResolver: newFakeResolver(), started: make(chan context.Context, 8), result: make(chan principal.Principal)}
	gw.resolver = res
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	returned := make(chan struct{})
	go func() {
		gw.HandleResync(ctx)
		close(returned)
	}()
	select {
	case <-res.started:
	case <-time.After(time.Second):
		t.Fatal("未開始驗證 session")
	}
	select {
	case <-returned:
	case <-time.After(time.Second):
		t.Fatal("重新同步阻塞接收迴圈等待 session 驗證")
	}
	go gw.writeLoop(server)
	dispatchTestEvent(t, gw, "live", RoomBroadcast, "test.live", nil)
	var ev WireEvent
	readJSON(t, client, &ev)
	require.Equal(t, "live", ev.ID, "驗證尚未完成時仍須派送一般事件")

	gw.CloseSession(server.getPrincipal().SessionID)
	require.Eventually(t, func() bool { return server.closeCode.Load() != 0 }, time.Second, time.Millisecond)
}

type heartbeatResyncResolver struct {
	*fakeResolver
	first   atomic.Bool
	started chan struct{}
	release chan struct{}
	old     principal.Principal
}

type validationResult struct {
	p   principal.Principal
	err error
}

type overlappingValidationResolver struct {
	*fakeResolver
	calls   atomic.Int32
	started chan int32
	results [2]chan validationResult
}

func (r *overlappingValidationResolver) Resolve(ctx context.Context, _ string) (principal.Principal, error) {
	call := r.calls.Add(1)
	r.started <- call
	select {
	case <-ctx.Done():
		return principal.Principal{}, ctx.Err()
	case result := <-r.results[call-1]:
		return result.p, result.err
	}
}

func TestGateway_ResyncWaitsForPendingNewerHeartbeat(t *testing.T) {
	for _, valid := range []bool{true, false} {
		t.Run(map[bool]string{true: "valid", false: "revoked"}[valid], func(t *testing.T) {
			gw, server, client := pausedGatewayConnection(t)
			fresh := server.getPrincipal()
			fresh.CharacterID = uuid.New()
			res := &overlappingValidationResolver{
				fakeResolver: newFakeResolver(), started: make(chan int32, 2),
				results: [2]chan validationResult{make(chan validationResult), make(chan validationResult)},
			}
			gw.resolver = res
			gw.HandleResync(t.Context())
			select {
			case call := <-res.started:
				require.Equal(t, int32(1), call)
			case <-time.After(time.Second):
				t.Fatal("未開始重新同步驗證")
			}
			heartbeatDone := make(chan struct{})
			go func() {
				gw.onPong(server)
				close(heartbeatDone)
			}()
			select {
			case call := <-res.started:
				require.Equal(t, int32(2), call)
			case <-time.After(time.Second):
				t.Fatal("未開始較新的心跳驗證")
			}
			go gw.writeLoop(server)
			type receivedFrame struct {
				ev  WireEvent
				err error
			}
			received := make(chan receivedFrame, 1)
			go func() {
				_, data, err := client.Read(t.Context())
				var ev WireEvent
				if err == nil {
					err = json.Unmarshal(data, &ev)
				}
				received <- receivedFrame{ev: ev, err: err}
			}()
			res.results[0] <- validationResult{}
			select {
			case result := <-received:
				t.Fatalf("較新心跳尚未完成就回應重新同步：%s，錯誤 %v", result.ev.Type, result.err)
			case <-time.After(50 * time.Millisecond):
			}
			latest := principal.Principal{}
			if valid {
				latest = fresh
			}
			res.results[1] <- validationResult{p: latest}
			select {
			case <-heartbeatDone:
			case <-time.After(time.Second):
				t.Fatal("心跳驗證未結束")
			}
			select {
			case result := <-received:
				if valid {
					require.NoError(t, result.err)
					require.Equal(t, EventSystemResync, result.ev.Type)
					require.Equal(t, fresh, server.getPrincipal())
				} else {
					require.Equal(t, CloseSessionRevoked, websocket.CloseStatus(result.err))
				}
			case <-time.After(time.Second):
				t.Fatal("驗證完成後沒有重新同步或關閉連線")
			}
		})
	}
}

func TestGateway_CanceledResyncWithoutSuccessorReleasesOlderHeartbeat(t *testing.T) {
	gw, server, client := pausedGatewayConnection(t)
	res := &overlappingValidationResolver{
		fakeResolver: newFakeResolver(), started: make(chan int32, 2),
		results: [2]chan validationResult{make(chan validationResult, 1), make(chan validationResult, 1)},
	}
	gw.resolver = res
	heartbeatDone := make(chan struct{})
	go func() {
		gw.onPong(server)
		close(heartbeatDone)
	}()
	select {
	case call := <-res.started:
		require.Equal(t, int32(1), call)
	case <-time.After(time.Second):
		t.Fatal("未開始心跳驗證")
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	gw.HandleResync(ctx)
	select {
	case call := <-res.started:
		require.Equal(t, int32(2), call)
	case <-time.After(time.Second):
		t.Fatal("未開始重新同步驗證")
	}
	cancel()
	res.results[0] <- validationResult{p: server.getPrincipal()}
	select {
	case <-heartbeatDone:
	case <-time.After(time.Second):
		t.Fatal("重新同步取消且沒有下一批時，過時心跳仍永久等待驗證")
	}
	readCtx, readCancel := context.WithTimeout(t.Context(), time.Second)
	defer readCancel()
	_, _, err := client.Read(readCtx)
	require.Equal(t, websocket.StatusTryAgainLater, websocket.CloseStatus(err))
}

func TestGateway_CanceledResyncDuringResetReleasesOlderHeartbeat(t *testing.T) {
	gw, server, client := pausedGatewayConnection(t)
	res := &overlappingValidationResolver{
		fakeResolver: newFakeResolver(), started: make(chan int32, 2),
		results: [2]chan validationResult{make(chan validationResult, 1), make(chan validationResult, 1)},
	}
	gw.resolver = res
	heartbeatDone := make(chan struct{})
	go func() {
		gw.onPong(server)
		close(heartbeatDone)
	}()
	select {
	case call := <-res.started:
		require.Equal(t, int32(1), call)
	case <-time.After(time.Second):
		t.Fatal("未開始心跳驗證")
	}
	ctx, cancel := context.WithCancel(t.Context())
	gw.onResetSessions = cancel
	gw.HandleResync(ctx)
	res.results[0] <- validationResult{p: server.getPrincipal()}
	select {
	case <-heartbeatDone:
	case <-time.After(time.Second):
		t.Fatal("重新同步於重設 session 期間取消時，較早的心跳驗證仍阻塞")
	}
	readCtx, readCancel := context.WithTimeout(t.Context(), time.Second)
	defer readCancel()
	_, _, err := client.Read(readCtx)
	require.Equal(t, websocket.StatusTryAgainLater, websocket.CloseStatus(err))
}

func (r *heartbeatResyncResolver) Resolve(ctx context.Context, token string) (principal.Principal, error) {
	if r.first.CompareAndSwap(false, true) {
		close(r.started)
		<-r.release
		return r.old, nil
	}
	return r.fakeResolver.Resolve(ctx, token)
}

func TestGateway_ResyncDoesNotOverwriteNewerHeartbeat(t *testing.T) {
	gw, server, client := pausedGatewayConnection(t)
	old := server.getPrincipal()
	old.IsAdmin = true
	fresh := old
	fresh.IsAdmin = false
	fresh.CharacterID = uuid.New()
	res := &heartbeatResyncResolver{fakeResolver: newFakeResolver(), started: make(chan struct{}), release: make(chan struct{}), old: old}
	res.Set("token", fresh)
	gw.resolver = res
	gw.opHandlers["actor"] = fakeOpHandler{op: "actor", fn: func(_ context.Context, p principal.Principal, _ json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(p)
	}}
	gw.HandleResync(t.Context())
	select {
	case <-res.started:
	case <-time.After(time.Second):
		t.Fatal("未開始重新同步")
	}
	gw.onPong(server)
	go gw.writeLoop(server)
	gw.handleClientOp(server, clientFrame{Op: "actor"}, nil)
	var before ackFrame
	readJSON(t, client, &before)
	var actor principal.Principal
	require.NoError(t, json.Unmarshal(before.Data, &actor))
	require.Equal(t, fresh, actor)
	close(res.release)
	var resync WireEvent
	readJSON(t, client, &resync)
	require.Equal(t, EventSystemResync, resync.Type)
	gw.handleClientOp(server, clientFrame{Op: "actor"}, nil)
	var after ackFrame
	readJSON(t, client, &after)
	require.NoError(t, json.Unmarshal(after.Data, &actor))
	require.Equal(t, fresh, actor, "較早開始的重新同步不能恢復舊角色或權限")
}

func TestGateway_HeartbeatDoesNotOverwriteNewerResync(t *testing.T) {
	gw, server, client := pausedGatewayConnection(t)
	old := server.getPrincipal()
	old.IsAdmin = true
	fresh := old
	fresh.IsAdmin = false
	fresh.CharacterID = uuid.New()
	res := &heartbeatResyncResolver{fakeResolver: newFakeResolver(), started: make(chan struct{}), release: make(chan struct{}), old: old}
	res.Set("token", fresh)
	gw.resolver = res
	gw.opHandlers["actor"] = fakeOpHandler{op: "actor", fn: func(_ context.Context, p principal.Principal, _ json.RawMessage) (json.RawMessage, error) {
		return json.Marshal(p)
	}}
	heartbeatDone := make(chan struct{})
	go func() {
		gw.onPong(server)
		close(heartbeatDone)
	}()
	select {
	case <-res.started:
	case <-time.After(time.Second):
		t.Fatal("未開始心跳驗證")
	}
	go gw.writeLoop(server)
	gw.HandleResync(t.Context())
	var resync WireEvent
	readJSON(t, client, &resync)
	require.Equal(t, EventSystemResync, resync.Type)
	close(res.release)
	select {
	case <-heartbeatDone:
	case <-time.After(time.Second):
		t.Fatal("心跳驗證未結束")
	}
	gw.handleClientOp(server, clientFrame{Op: "actor"}, nil)
	var ack ackFrame
	readJSON(t, client, &ack)
	var actor principal.Principal
	require.NoError(t, json.Unmarshal(ack.Data, &actor))
	require.Equal(t, fresh, actor, "較早開始的心跳不能恢復舊角色或權限")
}

func TestGateway_OverlappingResyncCancelsOldValidationAndCloseStopsWork(t *testing.T) {
	gw, _, _ := pausedGatewayConnection(t)
	res := &controlledResyncResolver{fakeResolver: newFakeResolver(), started: make(chan context.Context, 8), result: make(chan principal.Principal)}
	gw.resolver = res
	gw.HandleResync(t.Context())
	var first context.Context
	select {
	case first = <-res.started:
	case <-time.After(time.Second):
		t.Fatal("未開始第一批驗證")
	}
	gw.HandleResync(t.Context())
	select {
	case <-first.Done():
	case <-time.After(time.Second):
		t.Fatal("重疊的重新同步未取消舊批次")
	}
	var second context.Context
	select {
	case second = <-res.started:
	case <-time.After(time.Second):
		t.Fatal("未開始最新批次驗證")
	}
	require.Equal(t, int32(1), res.max.Load(), "前一批停止前不得啟動下一批")
	closed := make(chan struct{})
	go func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		gw.Close(closeCtx)
		close(closed)
	}()
	select {
	case <-second.Done():
	case <-time.After(time.Second):
		t.Fatal("關機未取消驗證工作")
	}
	require.Eventually(t, func() bool { return res.active.Load() == 0 }, time.Second, time.Millisecond)
	select {
	case <-closed:
	case <-time.After(2 * time.Second):
		t.Fatal("關機未結束")
	}
	gw.HandleResync(t.Context())
	require.Equal(t, int32(0), res.active.Load(), "關機後不得建立恢復工作")
}

func TestGateway_PrivateSubscribeWaitsForResyncVerification(t *testing.T) {
	for _, outcome := range []string{"revoked", "updated"} {
		t.Run(outcome, func(t *testing.T) {
			gw, server, _ := pausedGatewayConnection(t)
			room := PartyRoom(uuid.New())
			res := &controlledResyncResolver{
				fakeResolver: newFakeResolver(),
				started:      make(chan context.Context, 4),
				result:       make(chan principal.Principal),
			}
			gw.resolver = res

			var (
				authCalled    atomic.Bool
				authPrincipal atomic.Value
			)
			gw.authorizers["party"] = fakeAuthorizer{
				prefix: "party",
				fn: func(_ context.Context, p principal.Principal, _ string) (bool, error) {
					authCalled.Store(true)
					authPrincipal.Store(p)
					return true, nil
				},
			}

			gw.HandleResync(t.Context())
			select {
			case <-res.started:
			case <-time.After(time.Second):
				t.Fatal("未開始重新同步驗證")
			}

			subDone := make(chan struct{})
			go func() {
				gw.handleSubscribe(server, clientFrame{Ref: "sub-1", Room: room})
				close(subDone)
			}()

			select {
			case <-subDone:
				t.Fatal("驗證尚未完成前不應完成私密房間訂閱")
			case <-time.After(50 * time.Millisecond):
			}
			require.False(t, authCalled.Load(), "驗證尚未完成前不應呼叫房間授權")

			if outcome == "revoked" {
				res.result <- principal.Principal{}
				select {
				case <-subDone:
				case <-time.After(time.Second):
					t.Fatal("撤銷驗證完成後訂閱處理未結束")
				}
				require.False(t, authCalled.Load())
				require.Equal(t, int64(CloseSessionRevoked), server.closeCode.Load())
				gw.mu.RLock()
				_, ok := server.rooms[room]
				gw.mu.RUnlock()
				require.False(t, ok)
				return
			}

			fresh := server.getPrincipal()
			fresh.CharacterID = uuid.New()
			fresh.IsAdmin = true
			res.result <- fresh
			select {
			case <-subDone:
			case <-time.After(time.Second):
				t.Fatal("更新驗證完成後訂閱處理未結束")
			}
			require.True(t, authCalled.Load())
			require.Equal(t, fresh, authPrincipal.Load())
			gw.mu.RLock()
			_, ok := server.rooms[room]
			gw.mu.RUnlock()
			require.True(t, ok)
		})
	}
}

func TestGateway_PrivateSubscribeVerificationTimeoutIsRetryable(t *testing.T) {
	gw, server, _ := pausedGatewayConnection(t)
	server.principalMu.Lock()
	server.beginPrincipalVerificationLocked()
	server.principalMu.Unlock()

	gw.handleSubscribe(server, clientFrame{Ref: "sub-1", Room: PartyRoom(uuid.New())})

	select {
	case frame := <-server.sendCh:
		require.JSONEq(t, `{"op":"error","ref":"sub-1","code":"SYSTEM_SESSION_VERIFYING","message":"身分驗證尚未完成，請稍後再試","retry_after":1}`, string(frame.payload))
	default:
		t.Fatal("逾時後未回覆錯誤")
	}
	require.Zero(t, server.closeCode.Load(), "逾時不代表 session 失效，連線應保留")
}

func TestGateway_SubscribeDuringHeartbeatVerificationIsRetryable(t *testing.T) {
	gw, server, _ := pausedGatewayConnection(t)
	room := PartyRoom(uuid.New())
	// 授權進行中開始心跳重驗：訂閱版本沒變，但身分尚未確認。
	gw.authorizers["party"] = fakeAuthorizer{prefix: "party", fn: func(context.Context, principal.Principal, string) (bool, error) {
		server.principalMu.Lock()
		defer server.principalMu.Unlock()
		server.beginPrincipalVerificationLocked()
		return true, nil
	}}

	gw.handleSubscribe(server, clientFrame{Ref: "sub-1", Room: room})

	select {
	case frame := <-server.sendCh:
		require.Contains(t, string(frame.payload), `"code":"SYSTEM_SESSION_VERIFYING"`)
	default:
		t.Fatal("未回覆錯誤")
	}
	gw.mu.RLock()
	defer gw.mu.RUnlock()
	require.NotContains(t, server.rooms, room)
}

func TestGateway_SubscribeDuringUnfinishedResyncIsRetryable(t *testing.T) {
	gw, server, _ := pausedGatewayConnection(t)
	room := PartyRoom(uuid.New())
	res := &controlledResyncResolver{
		fakeResolver: newFakeResolver(),
		started:      make(chan context.Context, 4),
		result:       make(chan principal.Principal),
	}
	gw.resolver = res
	// 授權進行中開始重新同步，且身分重驗尚未完成。
	gw.authorizers["party"] = fakeAuthorizer{prefix: "party", fn: func(context.Context, principal.Principal, string) (bool, error) {
		gw.HandleResync(t.Context())
		return true, nil
	}}

	gw.handleSubscribe(server, clientFrame{Ref: "sub-1", Room: room})

	select {
	case frame := <-server.sendCh:
		require.Contains(t, string(frame.payload), `"code":"SYSTEM_SESSION_VERIFYING"`)
	default:
		t.Fatal("未回覆錯誤")
	}
	gw.mu.RLock()
	_, subscribed := server.rooms[room]
	gw.mu.RUnlock()
	require.False(t, subscribed)
	res.result <- server.getPrincipal()
}

func TestGateway_HandleResyncCallerCancelClosesUnverifiedWith1013(t *testing.T) {
	gw, server, client := pausedGatewayConnection(t)
	res := &controlledResyncResolver{
		fakeResolver: newFakeResolver(),
		started:      make(chan context.Context, 4),
		result:       make(chan principal.Principal),
	}
	gw.resolver = res

	callerCtx, cancelCaller := context.WithCancel(t.Context())
	gw.HandleResync(callerCtx)
	select {
	case <-res.started:
	case <-time.After(time.Second):
		t.Fatal("未開始重新同步驗證")
	}

	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		gw.writeLoop(server)
	}()
	t.Cleanup(func() {
		server.cancel()
		select {
		case <-writerDone:
		case <-time.After(time.Second):
			t.Error("送出迴圈未結束")
		}
	})

	cancelCaller()

	readCtx, readCancel := context.WithTimeout(t.Context(), time.Second)
	defer readCancel()
	_, _, err := client.Read(readCtx)
	require.Equal(t, websocket.StatusTryAgainLater, websocket.CloseStatus(err))
	require.Equal(t, int64(websocket.StatusTryAgainLater), server.closeCode.Load())
}
