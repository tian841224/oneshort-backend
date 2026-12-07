// 用途：Discord OAuth state 編解碼、簽章驗證、過期、用途綁定、帳號綁定與防重放的單元測試。

package identity

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestOAuthStateCodec_IssueAndVerify(t *testing.T) {
	clk := testkit.NewClock()
	codec := newOAuthStateCodec("discord-secret-for-test")
	accID := uuid.MustParse("01938a4e-0000-7000-8000-000000000001")

	state, challenge, cookieVal, err := codec.issue(clk.Now(), DiscordIntentLogin, uuid.Nil)
	require.NoError(t, err)
	require.NotEmpty(t, state)
	require.NotEmpty(t, challenge)
	require.NotEmpty(t, cookieVal)

	verifier, exp, err := codec.verify(clk.Now(), cookieVal, state, DiscordIntentLogin, uuid.Nil)
	require.NoError(t, err)
	require.NotEmpty(t, verifier)
	require.True(t, exp.After(clk.Now()))

	// link 用途必須檢查發起帳號相同
	linkState, _, linkCookie, err := codec.issue(clk.Now(), DiscordIntentLink, accID)
	require.NoError(t, err)
	_, _, err = codec.verify(clk.Now(), linkCookie, linkState, DiscordIntentLink, accID)
	require.NoError(t, err)
}

func TestOAuthStateCodec_RejectsTamperMismatchAndExpiry(t *testing.T) {
	clk := testkit.NewClock()
	codec := newOAuthStateCodec("discord-secret-for-test")
	accA := uuid.MustParse("01938a4e-0000-7000-8000-000000000001")
	accB := uuid.MustParse("01938a4e-0000-7000-8000-000000000002")

	state, _, cookieVal, err := codec.issue(clk.Now(), DiscordIntentLink, accA)
	require.NoError(t, err)

	// 錯誤用途
	_, _, err = codec.verify(clk.Now(), cookieVal, state, DiscordIntentLogin, uuid.Nil)
	testkit.RequireCode(t, err, ErrOAuthStateInvalid.Code)

	// 錯誤帳號
	_, _, err = codec.verify(clk.Now(), cookieVal, state, DiscordIntentLink, accB)
	testkit.RequireCode(t, err, ErrOAuthStateInvalid.Code)

	// 匿名呼叫 link state
	_, _, err = codec.verify(clk.Now(), cookieVal, state, DiscordIntentLink, uuid.Nil)
	testkit.RequireCode(t, err, ErrOAuthStateInvalid.Code)

	// 錯誤 state
	_, _, err = codec.verify(clk.Now(), cookieVal, state+"x", DiscordIntentLink, accA)
	testkit.RequireCode(t, err, ErrOAuthStateInvalid.Code)

	// 竄改 cookie
	_, _, err = codec.verify(clk.Now(), cookieVal+"x", state, DiscordIntentLink, accA)
	testkit.RequireCode(t, err, ErrOAuthStateInvalid.Code)

	// 過期
	clk.Advance(oauthStateTTL + time.Second)
	_, _, err = codec.verify(clk.Now(), cookieVal, state, DiscordIntentLink, accA)
	testkit.RequireCode(t, err, ErrOAuthStateInvalid.Code)
}

func TestOAuthStateGuard_RejectsReplay(t *testing.T) {
	clk := testkit.NewClock()
	guard := newOAuthStateGuard(nil, clk, nil, "")
	exp := clk.Now().Add(oauthStateTTL)

	require.True(t, guard.consume(t.Context(), "state-1", exp))
	require.False(t, guard.consume(t.Context(), "state-1", exp))

	// 不同 state 仍可用
	require.True(t, guard.consume(t.Context(), "state-2", exp))

	// 過期後無法消費
	clk.Advance(oauthStateTTL)
	require.False(t, guard.consume(t.Context(), "state-3", exp))
}

func TestOAuthStateCodec_RejectsEmptySecret(t *testing.T) {
	clk := testkit.NewClock()
	codec := newOAuthStateCodec("")

	_, _, _, err := codec.issue(clk.Now(), DiscordIntentLogin, uuid.Nil)
	testkit.RequireCode(t, err, ErrDiscordUnavailable.Code)

	_, _, err = codec.verify(clk.Now(), "abc.def", "abc", DiscordIntentLogin, uuid.Nil)
	testkit.RequireCode(t, err, ErrOAuthStateInvalid.Code)
}
