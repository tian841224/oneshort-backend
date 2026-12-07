//go:build integration

// 用途：驗證大廳訊息的字數上限與並發重送去重。

package messaging_test

import (
	"context"
	"encoding/json"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestLobbyChatConcurrentRetries(t *testing.T) {
	env := newMessagingEnv(t)
	sender := env.createGuestPrincipal(t, "大廳訪客", 100, 50)
	var published chatPublisher
	module := messaging.New(messaging.Deps{
		Pool: env.pool, Tx: env.tx, Clock: env.clk, LobbySender: env.id, Publisher: &published,
	})
	op := module.ClientOps()[0]
	clientID := uuid.Must(uuid.NewV7()).String()
	req := func(body string) json.RawMessage {
		data, err := json.Marshal(map[string]string{"room": "lobby", "client_msg_id": clientID, "body": body})
		require.NoError(t, err)
		return data
	}
	_, err := op.Handle(t.Context(), sender, req(strings.Repeat("字", 2001)))
	testkit.RequireCode(t, err, "MESSAGING_CHAT_MESSAGE_TOO_LONG")

	const callers = 4
	replies := make([]json.RawMessage, callers)
	input := req(strings.Repeat("字", 2000))
	errs := testkit.RunConcurrently(callers, func(i int) error {
		reply, err := op.Handle(t.Context(), sender, input)
		replies[i] = reply
		return err
	})
	for i, err := range errs {
		require.NoError(t, err)
		require.NotEmpty(t, replies[i])
		require.JSONEq(t, string(replies[0]), string(replies[i]))
	}
	require.EqualValues(t, 1, published.count.Load())
}

type chatPublisher struct{ count atomic.Int32 }

func (p *chatPublisher) PublishDirect(_ context.Context, _ ...realtime.DirectEvent) {
	p.count.Add(1)
}
