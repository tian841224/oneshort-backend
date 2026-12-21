//go:build integration

// 用途：驗證隊伍密碼比對前預扣的限流額度，在驗證密碼或帶密碼入隊的交易尚未比對密碼就失敗時會退還。

package party_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"
	"testing/iotest"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

// beginFailingRunner 模擬交易在進入 callback 前就失敗，例如連線中斷或開始交易的前置工作出錯。
type beginFailingRunner struct {
	db.TxRunner
	err error
}

func (r beginFailingRunner) Run(context.Context, db.TxFunc) error { return r.err }

func TestVerifyPassword_RefundsWhenTransactionFailsBeforeCheck(t *testing.T) {
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	broken := errors.New("無法開始交易")
	deps := newPartyTestDeps(t, pool, beginFailingRunner{TxRunner: db.NewRunner(pool, db.Hooks{}), err: broken}, clk)
	m := party.New(deps)
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	in := party.VerifyPasswordInput{PartyID: uuid.New(), Password: "0000", ClientIP: "192.0.2.1"}
	requirePasswordQuotaUnchanged(t, deps.Limiter, p.AccountID, in.PartyID, in.ClientIP, func() {
		require.ErrorIs(t, m.VerifyPassword(t.Context(), p, in), broken)
	})
}

type cancellingRunner struct {
	db.TxRunner
	cancel context.CancelFunc
}

func (r *cancellingRunner) Run(ctx context.Context, _ db.TxFunc) error {
	r.cancel()
	return ctx.Err()
}

// 各留一次額度。操作後分別檢查兩層，避免帳號先被擋住而看不出 IP 少退或多退。
func requirePasswordQuotaUnchanged(t *testing.T, limiter *ratelimit.Limiter, accountID, partyID uuid.UUID, ip string, run func()) {
	t.Helper()
	quotas := []struct {
		class   ratelimit.Class
		subject string
		spend   int
	}{
		{ratelimit.PartyPassword, accountID.String() + ":" + partyID.String(), 4},
		{ratelimit.PartyPasswordIP, ip, 29},
	}
	for _, quota := range quotas {
		for range quota.spend {
			decision, err := limiter.Allow(t.Context(), quota.class, quota.subject)
			require.NoError(t, err)
			require.True(t, decision.Allowed, "預扣 %s", quota.class)
		}
	}
	run()
	for _, quota := range quotas {
		t.Run(string(quota.class), func(t *testing.T) {
			last, err := limiter.Allow(t.Context(), quota.class, quota.subject)
			require.NoError(t, err)
			require.True(t, last.Allowed, "應保留最後一次額度")
			extra, err := limiter.Allow(t.Context(), quota.class, quota.subject)
			require.NoError(t, err)
			require.False(t, extra.Allowed, "不能多退額度")
		})
	}
}

func TestVerifyPassword_CancelledRequestRefundsRedisReservation(t *testing.T) {
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	runner := &cancellingRunner{TxRunner: db.NewRunner(pool, db.Hooks{})}
	deps := newPartyTestDeps(t, pool, runner, clk)
	deps.Limiter = ratelimit.New(testkit.NewRedis(t), clk, slog.Default(), ratelimit.Hooks{})
	m := party.New(deps)
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	in := party.VerifyPasswordInput{PartyID: uuid.New(), Password: "0000", ClientIP: uuid.NewString()}
	requirePasswordQuotaUnchanged(t, deps.Limiter, p.AccountID, in.PartyID, in.ClientIP, func() {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		runner.cancel = cancel
		require.ErrorIs(t, m.VerifyPassword(ctx, p, in), context.Canceled)
	})
}

func TestJoinParty_RefundsPasswordAttemptWhenTransactionFailsBeforeCheck(t *testing.T) {
	deps, p, in, broken := passwordRoomWithBrokenTransaction(t)
	m := party.New(deps)
	requirePasswordQuotaUnchanged(t, deps.Limiter, p.AccountID, in.PartyID, in.ClientIP, func() {
		require.ErrorIs(t, m.JoinParty(t.Context(), p, in), broken)
	})
}

func TestAdmission_IDFailureDoesNotSpendPasswordAttempt(t *testing.T) {
	unavailable := errors.New("無法取得隨機值")
	for _, tc := range []struct {
		name   string
		direct bool
	}{
		{"申請入隊", false},
		{"直接入隊", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			deps, p, in, _ := passwordRoomWithBrokenTransaction(t)
			m := party.New(deps)
			requirePasswordQuotaUnchanged(t, deps.Limiter, p.AccountID, in.PartyID, in.ClientIP, func() {
				uuid.SetRand(iotest.ErrReader(unavailable))
				defer uuid.SetRand(nil)
				if tc.direct {
					require.ErrorIs(t, m.JoinParty(t.Context(), p, in), unavailable)
					return
				}
				_, err := m.Apply(t.Context(), p, party.ApplyInput{
					PartyID: in.PartyID, CharacterID: in.CharacterID, Password: in.Password, ClientIP: in.ClientIP,
				})
				require.ErrorIs(t, err, unavailable)
			})
		})
	}
}

func passwordRoomWithBrokenTransaction(t *testing.T) (party.Deps, principal.Principal, party.JoinInput, error) {
	t.Helper()
	ctx := t.Context()
	pool := testkit.NewDB(t)
	clk := testkit.NewClock()
	now := clk.Now()
	partyID := uuid.New()
	name := "測試"
	// 入隊前的預查走連線池，不經過交易；密文不會被解密，內容不影響這次驗證。
	require.NoError(t, sqlcgen.New(pool).InsertParty(ctx, sqlcgen.InsertPartyParams{
		ID: partyID, Kind: "STANDARD", Scope: "PUBLIC", Timing: "IMMEDIATE", Type: "BOSS", TargetCustomName: &name, Title: "密碼房",
		RequiresPassword: true, PasswordCiphertext: []byte("ciphertext"), AllowUnlinked: true,
		Status: "RECRUITING", LastActivityAt: now, ActiveUntil: now.Add(time.Hour), Revision: 1, CreatedAt: now,
	}))
	broken := errors.New("無法開始交易")
	deps := newPartyTestDeps(t, pool, beginFailingRunner{TxRunner: db.NewRunner(pool, db.Hooks{}), err: broken}, clk)
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	in := party.JoinInput{PartyID: partyID, CharacterID: uuid.New(), Password: "0000", ClientIP: "192.0.2.1"}
	return deps, p, in, broken
}
