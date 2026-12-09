//go:build integration

// 用途：驗證通知異動在交易內拒絕撤銷、過期或帳號不符的 session，且不改變既有通知。

package messaging_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestNotificationMutations_RejectInactiveSession(t *testing.T) {
	mutations := map[string]func(context.Context, *messaging.Module, principal.Principal, uuid.UUID) error{
		"mark-one": func(ctx context.Context, m *messaging.Module, p principal.Principal, id uuid.UUID) error {
			_, err := m.MarkNotificationRead(ctx, p, id)
			return err
		},
		"mark-all": func(ctx context.Context, m *messaging.Module, p principal.Principal, _ uuid.UUID) error {
			_, err := m.MarkAllNotificationsRead(ctx, p)
			return err
		},
		"delete-one": func(ctx context.Context, m *messaging.Module, p principal.Principal, id uuid.UUID) error {
			return m.DeleteNotification(ctx, p, id)
		},
		"delete-read": func(ctx context.Context, m *messaging.Module, p principal.Principal, _ uuid.UUID) error {
			return m.DeleteReadNotifications(ctx, p, messaging.DeleteStatusRead)
		},
	}
	for name, mutate := range mutations {
		for _, state := range []string{"revoked", "expired", "wrong-account"} {
			t.Run(name+"/"+state, func(t *testing.T) {
				env := newMessagingEnv(t)
				ctx := t.Context()
				login, err := env.id.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{Code: "AUTH1"})
				require.NoError(t, err)
				stale, err := env.id.Resolve(ctx, login.Token)
				require.NoError(t, err)

				switch state {
				case "revoked":
					require.NoError(t, env.id.Logout(ctx, login.Token))
				case "expired":
					env.clk.Advance(31 * 24 * time.Hour)
				case "wrong-account":
					other := env.createMemberPrincipal(t, "AUTH2", "其他會員", 0, 50)
					stale.SessionID = other.SessionID
				}
				currentLogin, err := env.id.CreateDevSession(ctx, principal.Principal{}, identity.CreateDevSessionInput{Code: "AUTH1"})
				require.NoError(t, err)
				current, err := env.id.Resolve(ctx, currentLogin.Token)
				require.NoError(t, err)
				require.NoError(t, env.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
					return env.msg.Notify(ctx, tx, []messaging.Notification{
						{AccountID: current.AccountID, Type: messaging.NotifyPartyClosed, Data: map[string]string{"reason": "EMPTY"}},
						{AccountID: current.AccountID, Type: messaging.NotifyPartyClosed, Data: map[string]string{"reason": "LEADER_CLOSED"}},
					})
				}))
				listed, err := env.msg.ListNotifications(ctx, current, page.Request[messaging.NotificationCursor]{Limit: 20})
				require.NoError(t, err)
				require.Len(t, listed.Items, 2)
				_, err = env.msg.MarkNotificationRead(ctx, current, listed.Items[1].ID)
				require.NoError(t, err)
				before, err := env.msg.ListNotifications(ctx, current, page.Request[messaging.NotificationCursor]{Limit: 20})
				require.NoError(t, err)

				err = mutate(ctx, env.msg, stale, listed.Items[0].ID)
				testkit.RequireCode(t, err, apperr.CodeAccessSessionRequired)
				after, err := env.msg.ListNotifications(ctx, current, page.Request[messaging.NotificationCursor]{Limit: 20})
				require.NoError(t, err)
				require.Equal(t, before, after)
				require.NoError(t, mutate(ctx, env.msg, current, listed.Items[0].ID))
			})
		}
	}
}
