//go:build integration

// 用途：模擬撤銷通知尚未送出，確認同一實例已拒絕所有裝置的舊登入。

package identity_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type pausedRevocations struct {
	recordingBroadcaster
	started chan uuid.UUID
	resume  <-chan struct{}
}

func (b *pausedRevocations) PublishSessionRevoked(ctx context.Context, id uuid.UUID) error {
	select {
	case b.started <- id:
		<-b.resume
	case <-b.resume:
	}
	return b.recordingBroadcaster.PublishSessionRevoked(ctx, id)
}

func TestBan_ClearsEveryLocalSessionBeforeFirstBroadcast(t *testing.T) {
	ctx := t.Context()
	login, dc, pool, clk, _ := newDiscordModule(t)
	admin := banAdmin(t, login, dc, pool, "1001")
	in := identity.BanInput{DiscordID: "2001"}
	a, first := discordLoginAs(t, login, dc, principal.Principal{}, in.DiscordID)
	b, second := discordLoginAs(t, login, dc, principal.Principal{}, in.DiscordID)
	require.NotEqual(t, first.SessionID, second.SessionID)

	gate, resume := context.WithCancel(ctx)
	defer resume()
	broadcast := &pausedRevocations{started: make(chan uuid.UUID), resume: gate.Done()}
	m := newInstance(pool, clk, broadcast)
	require.Equal(t, first.SessionID, sessionIDOf(t, m, a.Token))
	require.Equal(t, second.SessionID, sessionIDOf(t, m, b.Token))

	done := make(chan error, 1)
	go func() { done <- applyBan(ctx, m, pool, admin, in) }()
	ids := []uuid.UUID{first.SessionID, second.SessionID}
	select {
	case id := <-broadcast.started:
		require.Contains(t, ids, id)
	case err := <-done:
		t.Fatalf("未開始廣播就結束封禁：%v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("等候撤銷廣播逾時")
	}
	// 透過另一條連線驗證兩筆撤銷都已提交，再驗證尚未收到廣播的本機快取。
	for _, id := range ids {
		require.NotNil(t, readSession(t, pool, id).revokedAt)
	}
	for _, token := range []string{a.Token, b.Token} {
		p, err := m.Resolve(ctx, token)
		require.NoError(t, err)
		require.False(t, p.HasSession())
	}
	resume()
	require.NoError(t, <-done)
	require.ElementsMatch(t, ids, broadcast.sessions())
}
