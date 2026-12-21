//go:build integration

// 用途：驗證大廳訊息、重送去重及清理訪客前的交易條件。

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
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestLobbyChatCountsOnlyTrimmedText(t *testing.T) {
	env := newMessagingEnv(t)
	sender := env.createGuestPrincipal(t, "大廳訪客", 100, 50)
	module := messaging.New(messaging.Deps{
		Pool: env.pool, Tx: env.tx, Clock: env.clk, ChatSender: env.id, Publisher: &chatPublisher{},
	})
	op := module.ClientOps()[0]
	for _, n := range []int{2001, 2000} {
		data, err := json.Marshal(map[string]string{
			"room": "lobby", "client_msg_id": uuid.NewString(), "body": "　" + strings.Repeat("字", n) + " ",
		})
		require.NoError(t, err)
		reply, err := op.Handle(t.Context(), sender, data)
		if n == 2001 {
			testkit.RequireCode(t, err, "MESSAGING_CHAT_MESSAGE_TOO_LONG")
		} else {
			require.NoError(t, err)
			require.NotEmpty(t, reply)
		}
	}
}

func TestLobbyChatConcurrentRetries(t *testing.T) {
	env := newMessagingEnv(t)
	sender := env.createGuestPrincipal(t, "大廳訪客", 100, 50)
	var published chatPublisher
	module := messaging.New(messaging.Deps{
		Pool: env.pool, Tx: env.tx, Clock: env.clk, ChatSender: env.id, Publisher: &published,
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

func TestLobbyChatGlobalClientID(t *testing.T) {
	env := newMessagingEnv(t)
	sender := env.createGuestPrincipal(t, "訪客", 100, 50)
	other := env.createMemberPrincipal(t, "CHATMEM", "會員", 100, 50)
	var published chatPublisher
	module := messaging.New(messaging.Deps{
		Pool: env.pool, Tx: env.tx, Clock: env.clk, ChatSender: env.id, Publisher: &published,
	})
	op := module.ClientOps()[0]
	key := uuid.Must(uuid.NewV7())
	request := func(id uuid.UUID, body string) json.RawMessage {
		raw, err := json.Marshal(map[string]string{"room": "lobby", "client_msg_id": id.String(), "body": body})
		require.NoError(t, err)
		return raw
	}
	input := request(key, "原文")
	ack, err := op.Handle(t.Context(), sender, input)
	require.NoError(t, err)

	for _, body := range []string{"其他內容", " 原文 "} {
		reply, err := op.Handle(t.Context(), sender, request(key, body))
		testkit.RequireCode(t, err, "MESSAGING_CHAT_CLIENT_ID_CONFLICT")
		require.Empty(t, reply)
	}
	reply, err := op.Handle(t.Context(), other, input)
	testkit.RequireCode(t, err, "MESSAGING_CHAT_CLIENT_ID_CONFLICT")
	require.Empty(t, reply)

	// 改寫發送者歸屬；訊息與去重鍵維持原值。
	_, err = env.pool.Exec(t.Context(), `UPDATE messaging.chat_messages SET sender_character_id = $1 WHERE client_msg_id = $2`, other.CharacterID, key)
	require.NoError(t, err)
	reply, err = op.Handle(t.Context(), other, input)
	require.NoError(t, err)
	require.JSONEq(t, string(ack), string(reply))
	reply, err = op.Handle(t.Context(), sender, input)
	testkit.RequireCode(t, err, "MESSAGING_CHAT_CLIENT_ID_CONFLICT")
	require.Empty(t, reply)

	crossRoom := uuid.Must(uuid.NewV7())
	_, err = env.pool.Exec(t.Context(), `INSERT INTO messaging.chat_messages
		(channel_type, channel_id, sender_character_id, client_msg_id, body, created_at)
		VALUES ('PARTY', $1, $2, $3, '原文', $4)`, uuid.Must(uuid.NewV7()), other.CharacterID, crossRoom, env.clk.Now())
	require.NoError(t, err)
	reply, err = op.Handle(t.Context(), other, request(crossRoom, "原文"))
	testkit.RequireCode(t, err, "MESSAGING_CHAT_CLIENT_ID_CONFLICT")
	require.Empty(t, reply)
	require.EqualValues(t, 1, published.count.Load())
}

func TestLobbyChatConcurrentDifferentSenders(t *testing.T) {
	env := newMessagingEnv(t)
	a := env.createGuestPrincipal(t, "訪客A", 100, 50)
	b := env.createGuestPrincipal(t, "訪客B", 100, 50)
	var published chatPublisher
	module := messaging.New(messaging.Deps{
		Pool: env.pool, Tx: env.tx, Clock: env.clk, ChatSender: env.id, Publisher: &published,
	})
	op := module.ClientOps()[0]
	input, err := json.Marshal(map[string]string{"room": "lobby", "client_msg_id": uuid.Must(uuid.NewV7()).String(), "body": "相同內容"})
	require.NoError(t, err)
	const callers = 4
	replies := make([]json.RawMessage, callers)
	errs := testkit.RunConcurrently(callers, func(i int) error {
		sender := a
		if i%2 != 0 {
			sender = b
		}
		reply, err := op.Handle(t.Context(), sender, input)
		replies[i] = reply
		return err
	})
	var succeeded, conflicts int
	for i, err := range errs {
		if err == nil {
			succeeded++
		} else {
			require.Empty(t, replies[i])
			testkit.RequireCode(t, err, "MESSAGING_CHAT_CLIENT_ID_CONFLICT")
			conflicts++
		}
	}
	require.Equal(t, 2, succeeded)
	require.Equal(t, 2, conflicts)
	require.EqualValues(t, 1, published.count.Load())
}

type chatPublisher struct{ count atomic.Int32 }

func (p *chatPublisher) PublishDirect(_ context.Context, _ ...realtime.DirectEvent) {
	p.count.Add(1)
}

func TestGuestPurge_RequiresTransactionAndAccount(t *testing.T) {
	env := newMessagingEnv(t)
	guest := env.createGuestPrincipal(t, "測試訪客", 100, 50)
	ctx := t.Context()
	require.NoError(t, env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		allowed, err := env.msg.OnGuestPurging(ctx, tx, uuid.Nil)
		require.Error(t, err)
		require.False(t, allowed)
		return nil
	}))
	allowed, err := env.msg.OnGuestPurging(ctx, nil, guest.AccountID)
	require.Error(t, err)
	require.False(t, allowed)
}
