//go:build integration

// 用途：驗證隊伍密碼比對前預扣的限流額度，在驗證密碼或帶密碼入隊的交易尚未比對密碼就失敗時會退還。

package party_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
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
	m := newPartyTestModule(t, pool, beginFailingRunner{TxRunner: db.NewRunner(pool, db.Hooks{}), err: broken}, clk)
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	in := party.VerifyPasswordInput{PartyID: uuid.New(), Password: "0000", ClientIP: "192.0.2.1"}
	// 每個帳號對同一隊只有五次錯誤額度；沒有比對到密碼的嘗試不能消耗額度。
	for range 8 {
		require.ErrorIs(t, m.VerifyPassword(t.Context(), p, in), broken)
	}
}

func TestJoinParty_RefundsPasswordAttemptWhenTransactionFailsBeforeCheck(t *testing.T) {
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
	m := newPartyTestModule(t, pool, beginFailingRunner{TxRunner: db.NewRunner(pool, db.Hooks{}), err: broken}, clk)
	p := principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember, SessionID: uuid.New()}
	in := party.JoinInput{PartyID: partyID, CharacterID: uuid.New(), Password: "0000", ClientIP: "192.0.2.1"}
	for range 8 {
		require.ErrorIs(t, m.JoinParty(ctx, p, in), broken)
	}
}
