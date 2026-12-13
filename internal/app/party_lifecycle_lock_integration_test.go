//go:build integration

// 用途：核對閒置提醒和隊伍操作同時進行時的鎖定順序。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestPartyLifecycle_NotificationDuringAction(t *testing.T) {
	for _, tc := range []struct {
		name, method, path string
	}{
		{"確認仍在", http.MethodPost, "/liveness"},
		{"隊長解散", http.MethodDelete, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			lead := s.member(t, "IDLRACE", 80)
			party, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t)), 201)
			ctx := t.Context()
			p, err := s.container.Identity.Resolve(ctx, lead.token)
			require.NoError(t, err)
			tx, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(tx) }()

			// 掃描先鎖住隊伍。隊長的操作此時已取得帳號鎖，正在等待同一支隊伍。
			var blocker int
			require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM party.parties WHERE id=$1 FOR UPDATE`, party.ID).Scan(&blocker))
			done := make(chan result, 1)
			go func() {
				r, _ := s.send(t, tc.method, "/parties/"+party.ID.String()+tc.path, randomIP(), lead.token, "")
				done <- r
			}()
			s.waitForPartyQueryLock(t, blocker, "party.parties")
			// 提醒的帳號外鍵必須能先完成檢查，掃描才能提交並交出隊伍鎖。
			_, err = tx.Exec(ctx, `SET LOCAL lock_timeout='500ms'`)
			require.NoError(t, err)
			_, noteErr := tx.Exec(ctx, `INSERT INTO messaging.notifications (id,account_id,type,data,created_at)
                VALUES (gen_random_uuid(),$1,'party.idle_warning','{}',$2)`, p.AccountID, s.clk.Now())
			if noteErr == nil {
				require.NoError(t, tx.Commit(ctx))
			} else {
				require.NoError(t, tx.Rollback(ctx))
			}
			select {
			case r := <-done:
				require.Equal(t, http.StatusNoContent, r.status, string(r.body))
			case <-time.After(6 * time.Second):
				t.Fatal("等待隊長操作逾時")
			}
			require.NoError(t, noteErr)
		})
	}
}
