//go:build integration

// 用途：管理員可以封禁沒有綁定 Discord 的會員，兩種封禁的效期和解除操作彼此獨立。

package app_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestAdminAccountBans_RecheckRoleAfterWaiting(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "BANROLE")
	user := s.member(t, "ROLEUSER", 80)
	id := s.membershipAccount(t, user)
	tx, err := s.pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(t.Context(), `UPDATE identity.accounts SET is_admin=true WHERE id=$1 RETURNING pg_backend_pid()`, id).Scan(&blocker))
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, adminBans, randomIP(), admin.token, fmt.Sprintf(`{"account_id":%q}`, id))
		done <- r
	}()
	s.waitForPartyQueryLock(t, blocker, "identity.accounts")
	require.NoError(t, tx.Commit(t.Context()))
	select {
	case r := <-done:
		require.Equal(t, http.StatusForbidden, r.status)
		require.Equal(t, "IDENTITY_BAN_ADMIN_PROTECTED", problem(t, r).Code)
	case <-time.After(6 * time.Second):
		t.Fatal("等待帳號封禁回應逾時")
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.bans")
	s.membershipRequest(t, user, http.MethodGet, "/me", "", http.StatusOK)
}

func TestAdminAccountBans_QuickLoginAndDirectEligibility(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "BANISSUE")
	user := s.quickLoginMember(t, "ACCBAN", 80)
	other := s.loginExistingMember(t, "ACCBAN")
	accountID := s.membershipAccount(t, user)
	req := fmt.Sprintf(`{"account_id":%q,"reason":"違反規則"}`, accountID)
	checkDirect := func(want bool) {
		t.Helper()
		_, found, err := s.container.Identity.FindDirectPeer(t.Context(), s.pool, user.characterID)
		require.NoError(t, err)
		require.Equal(t, want, found)
		ok, err := s.container.Identity.HasDirectCharacter(t.Context(), s.pool, accountID)
		require.NoError(t, err)
		require.Equal(t, want, ok)
	}
	checkDirect(true)
	ban := s.createAdminBan(t, admin, req)
	require.Equal(t, accountID.String(), ban["account_id"])
	require.NotContains(t, ban, "discord_id")
	require.Equal(t, "違反規則", ban["reason"])
	require.Equal(t, "ACTIVE", ban["status"])
	checkDirect(false)
	for _, actor := range []partyActor{user, other} {
		s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusUnauthorized)
	}
	r := s.membershipRequest(t, partyActor{}, http.MethodPost, "/auth/quick-login", `{"intent":"login","account_name":"ACCBAN","pin":"1234"}`, http.StatusForbidden)
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, r).Code)
	r = s.membershipRequest(t, admin, http.MethodPost, adminBans, req, http.StatusConflict)
	require.Equal(t, "IDENTITY_BAN_CONFLICT", problem(t, r).Code)
	s.membershipRequest(t, admin, http.MethodDelete, adminBans+"/"+ban["id"].(string), "", http.StatusNoContent)
	checkDirect(true)
	s.membershipRequest(t, user, http.MethodGet, "/me", "", http.StatusUnauthorized)
	require.Equal(t, user.characterID, s.loginExistingMember(t, "ACCBAN").characterID)
	require.Len(t, s.banPage(t, admin, "?status=LIFTED&account_id="+accountID.String()).Items, 1)
	s.clk.Advance(7 * 24 * time.Hour)
	require.Empty(t, s.banPage(t, admin, "?account_id="+accountID.String()).Items)
}

func TestAdminAccountBans_DiscordAndAccountIndependent(t *testing.T) {
	s, dc := newAdminServerWithDiscord(t)
	admin := s.contentAdmin(t, "BANADMIN")
	user := s.member(t, "BANOWNER", 80)
	id := s.bindBanTarget(t, user, "910")
	account := fmt.Sprintf(`{"account_id":%q}`, id)
	const discord = `{"discord_id":"910"}`
	denied := func() {
		t.Helper()
		r, token := guestDiscordLogin(t, s, dc, "", "910")
		require.Equal(t, http.StatusForbidden, r.status, string(r.body))
		require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, r).Code)
		require.Empty(t, token)
	}
	lift := func(ban map[string]any) {
		t.Helper()
		s.membershipRequest(t, admin, http.MethodDelete, adminBans+"/"+ban["id"].(string), "", http.StatusNoContent)
	}
	first := s.createAdminBan(t, admin, account)
	denied()
	second := s.createAdminBan(t, admin, discord)
	require.Len(t, s.banPage(t, admin, "").Items, 2)
	require.Equal(t, []map[string]any{first}, s.banPage(t, admin, "?account_id="+id.String()).Items)
	require.Equal(t, []map[string]any{second}, s.banPage(t, admin, "?discord_id=910").Items)
	lift(first)
	denied()
	until := s.clk.Now().Add(time.Hour)
	third := s.createAdminBan(t, admin, fmt.Sprintf(`{"account_id":%q,"banned_until":%q}`, id, until.Format(time.RFC3339)))
	lift(second)
	denied()
	s.clk.Set(until)
	r, token := guestDiscordLogin(t, s, dc, "", "910")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.NotEmpty(t, token)
	third["status"] = "EXPIRED"
	require.Equal(t, []map[string]any{third}, s.banPage(t, admin, "?status=EXPIRED&account_id="+id.String()).Items)
}

func TestAdminAccountBans_ValidateAndProtectAdministrators(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "BANSELF")
	other := s.contentAdmin(t, "BANOTHER")
	user := s.member(t, "ACCTEST", 80)
	target := s.membershipAccount(t, user)
	guest := s.membershipAccount(t, s.guestActor(t))
	merged := uuid.New()
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.accounts (id,kind,created_at,merged_into) VALUES ($1,'MEMBER',$2,$3)`, merged, s.clk.Now(), target)
	require.NoError(t, err)
	for _, id := range []uuid.UUID{s.membershipAccount(t, admin), s.membershipAccount(t, other), uuid.MustParse(identity.TelegramAdminID)} {
		body := fmt.Sprintf(`{"account_id":%q}`, id)
		r := s.membershipRequest(t, admin, http.MethodPost, adminBans, body, http.StatusForbidden)
		require.Equal(t, "IDENTITY_BAN_ADMIN_PROTECTED", problem(t, r).Code)
	}
	for _, body := range []string{
		`{"account_id":null}`, `{"account_id":""}`, `{"account_id":"oops"}`,
		fmt.Sprintf(`{"account_id":%q}`, uuid.Nil),
		fmt.Sprintf(`{"account_id":%q}`, uuid.New()),
		fmt.Sprintf(`{"account_id":%q}`, guest),
		fmt.Sprintf(`{"account_id":%q}`, merged),
		fmt.Sprintf(`{"account_id":%q,"discord_id":"910"}`, target),
		fmt.Sprintf(`{"account_id":%q,"discord_id":""}`, target),
	} {
		s.membershipRequest(t, admin, http.MethodPost, adminBans, body, http.StatusBadRequest)
	}
	for _, query := range []string{"?account_id=oops", "?account_id=" + uuid.Nil.String(), "?account_id=" + target.String() + "&discord_id=910"} {
		s.membershipRequest(t, admin, http.MethodGet, adminBans+query, "", http.StatusBadRequest)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.bans")
	for _, actor := range []partyActor{admin, other, user} {
		s.membershipRequest(t, actor, http.MethodGet, "/me", "", http.StatusOK)
	}
}
