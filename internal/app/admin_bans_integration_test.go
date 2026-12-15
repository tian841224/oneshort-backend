//go:build integration

// 用途：管理員依 Discord ID 封禁、查詢與解除，保留每一輪的歷史和原有參與資格。

package app_test

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const adminBans = "/admin/bans"

func (s identityServer) createAdminBan(t *testing.T, admin partyActor, body string) map[string]any {
	t.Helper()
	r := s.membershipRequest(t, admin, http.MethodPost, adminBans, body, http.StatusCreated)
	var ban map[string]any
	r.decode(t, &ban)
	require.IsType(t, "", ban["id"])
	id, err := uuid.Parse(ban["id"].(string))
	require.NoError(t, err)
	require.NotEqual(t, uuid.Nil, id)
	return ban
}

type adminBanPage struct {
	Items []map[string]any `json:"items"`
	Next  *string          `json:"next_cursor"`
}

func (s identityServer) banPage(t *testing.T, admin partyActor, query string) adminBanPage {
	t.Helper()
	var page adminBanPage
	s.membershipRequest(t, admin, http.MethodGet, adminBans+query, "", http.StatusOK).decode(t, &page)
	require.NotNil(t, page.Items)
	return page
}

func TestAdminBans_PreventLoginAndKeepHistory(t *testing.T) {
	s, dc := newAdminServerWithDiscord(t)
	admin, other := s.contentAdmin(t, "BANISSUE"), s.contentAdmin(t, "BANLIFT")
	issuer, revoker := s.membershipAccount(t, admin), s.membershipAccount(t, other)
	const subject = "1234567890123456789"
	empty := adminBanPage{Items: []map[string]any{}}
	require.Equal(t, empty, s.banPage(t, admin, ""))
	reason := "  <b>測試</b>\n原文  "
	until := s.clk.Now().Add(time.Minute)
	input := fmt.Sprintf(`{"discord_id":%q,"reason":%q,"banned_until":%q}`, subject, reason, until.Format(time.RFC3339))
	first := s.createAdminBan(t, admin, input)
	require.Equal(t, map[string]any{
		"id": first["id"], "discord_id": subject, "reason": reason, "banned_by": issuer.String(),
		"created_at": s.clk.Now().Format(time.RFC3339), "banned_until": until.Format(time.RFC3339),
		"lifted_at": nil, "lifted_by": nil, "status": "ACTIVE",
	}, first)
	const again = `{"discord_id":"1234567890123456789","reason":" \t　","banned_until":null}`
	conflict := s.membershipRequest(t, other, http.MethodPost, adminBans, again, http.StatusConflict)
	require.Equal(t, "IDENTITY_BAN_CONFLICT", problem(t, conflict).Code)
	require.Equal(t, adminBanPage{Items: []map[string]any{first}}, s.banPage(t, admin, "?status=ACTIVE&discord_id="+subject))
	rejected, token := guestDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, http.StatusForbidden, rejected.status, string(rejected.body))
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, rejected).Code)
	require.Empty(t, token)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.auth_identities WHERE subject=$1", subject)
	s.clk.Set(until)
	first["status"] = "EXPIRED"
	require.Equal(t, empty, s.banPage(t, admin, "?status=ACTIVE"))
	second := s.createAdminBan(t, admin, again)
	require.NotEqual(t, first["id"], second["id"])
	require.Equal(t, map[string]any{
		"id": second["id"], "discord_id": subject, "reason": nil, "banned_by": issuer.String(),
		"created_at": until.Format(time.RFC3339), "banned_until": nil,
		"lifted_at": nil, "lifted_by": nil, "status": "ACTIVE",
	}, second)
	s.membershipRequest(t, other, http.MethodDelete, adminBans+"/"+first["id"].(string), "", http.StatusNoContent)
	require.Equal(t, adminBanPage{Items: []map[string]any{first}}, s.banPage(t, other, "?status=EXPIRED"))
	s.membershipRequest(t, other, http.MethodPost, adminBans, again, http.StatusConflict)
	s.clk.Advance(time.Minute)
	lift := adminBans + "/" + second["id"].(string)
	s.membershipRequest(t, other, http.MethodDelete, lift, "", http.StatusNoContent)
	second["lifted_at"], second["lifted_by"], second["status"] = s.clk.Now().Format(time.RFC3339), revoker.String(), "LIFTED"
	s.clk.Advance(time.Minute)
	s.membershipRequest(t, admin, http.MethodDelete, lift, "", http.StatusNoContent)
	require.Equal(t, adminBanPage{Items: []map[string]any{second}}, s.banPage(t, admin, "?status=LIFTED"))
	require.Equal(t, adminBanPage{Items: []map[string]any{second, first}}, s.banPage(t, admin, "?discord_id="+subject))
	require.Equal(t, empty, s.banPage(t, admin, "?discord_id=1234"))
	missing := s.membershipRequest(t, admin, http.MethodDelete, adminBans+"/"+uuid.NewString(), "", http.StatusNotFound)
	require.Equal(t, "IDENTITY_BAN_NOT_FOUND", problem(t, missing).Code)
	allowed, token := guestDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, http.StatusOK, allowed.status, string(allowed.body))
	require.NotEmpty(t, token)
}

func TestAdminBans_LiftBeforeExpiryKeepsHistory(t *testing.T) {
	s := newAdminServer(t)
	admin, other := s.contentAdmin(t, "BANEARLY"), s.contentAdmin(t, "BANREL")
	revoker := s.membershipAccount(t, other)
	until := s.clk.Now().Add(time.Minute)
	ban := s.createAdminBan(t, admin, fmt.Sprintf(`{"discord_id":"861","banned_until":%q}`, until.Format(time.RFC3339)))
	lift := adminBans + "/" + ban["id"].(string)
	s.clk.Advance(time.Second)
	s.membershipRequest(t, other, http.MethodDelete, lift, "", http.StatusNoContent)
	ban["lifted_at"], ban["lifted_by"], ban["status"] = s.clk.Now().Format(time.RFC3339), revoker.String(), "LIFTED"
	expect := adminBanPage{Items: []map[string]any{ban}}
	require.Equal(t, expect, s.banPage(t, admin, "?status=LIFTED"))

	s.clk.Set(until.Add(time.Second))
	s.membershipRequest(t, admin, http.MethodDelete, lift, "", http.StatusNoContent)
	require.Equal(t, expect, s.banPage(t, admin, "?status=LIFTED"))
	require.Empty(t, s.banPage(t, admin, "?status=EXPIRED").Items)
}

func TestAdminBans_ExpiryWhileWaitingForLock(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "BANWAIT")
	until := s.clk.Now().Add(time.Minute)
	ban := s.createAdminBan(t, admin, fmt.Sprintf(`{"discord_id":"862","banned_until":%q}`, until.Format(time.RFC3339)))
	id := ban["id"].(string)
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, "SELECT pg_backend_pid() FROM identity.bans WHERE id=$1 FOR UPDATE", id).Scan(&blocker))
	done := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodDelete, adminBans+"/"+id, randomIP(), admin.token, "")
		done <- r
	}()
	s.waitForPartyQueryLock(t, blocker, "identity.bans")
	s.clk.Set(until)
	require.NoError(t, tx.Commit(ctx))
	select {
	case r := <-done:
		require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	case <-time.After(6 * time.Second):
		t.Fatal("等待解除封禁回應逾時")
	}
	ban["status"] = "EXPIRED"
	require.Equal(t, adminBanPage{Items: []map[string]any{ban}}, s.banPage(t, admin, "?status=EXPIRED"))
	require.Empty(t, s.banPage(t, admin, "?status=LIFTED").Items)
}

func TestAdminBans_PaginationAndText(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "BANPAGE")
	maxReason := " " + strings.Repeat("雪", 498) + " "
	first := s.createAdminBan(t, admin, fmt.Sprintf(`{"discord_id":"888","reason":%q}`, maxReason))
	require.Equal(t, maxReason, first["reason"])
	second := s.createAdminBan(t, admin, `{"discord_id":"889","reason":null}`)
	require.Nil(t, second["reason"])
	if first["id"].(string) < second["id"].(string) {
		first, second = second, first
	}
	s.clk.Advance(time.Second)
	third := s.createAdminBan(t, admin, `{"discord_id":"890"}`)
	require.Nil(t, third["reason"])
	head := s.banPage(t, admin, "?status=ACTIVE&limit=2")
	require.Equal(t, []map[string]any{third, first}, head.Items)
	require.NotNil(t, head.Next)
	tail := s.banPage(t, admin, "?status=ACTIVE&limit=2&cursor="+url.QueryEscape(*head.Next))
	require.Equal(t, adminBanPage{Items: []map[string]any{second}}, tail)
}

func TestAdminBans_Validate(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "BANCHECK")
	for _, body := range []string{
		`{}`, `{"discord_id":null}`, `{"discord_id":12}`, `{"discord_id":"-9"}`,
		`{"discord_id":"0"}`, `{"discord_id":"0009"}`, `{"discord_id":"9 "}`, `{"discord_id":"９"}`,
		`{"discord_id":"9","account_id":"123"}`, `{"discord_id":"9","discord_id":"10"}`,
		`{"discord_id":"9","banned_by":null}`, `{"discord_id":"9","reason":"\u0000"}`,
		`{"discord_id":"9","banned_until":"2026-02-31"}`,
		fmt.Sprintf(`{"discord_id":%q}`, strings.Repeat("9", 65)),
		fmt.Sprintf(`{"discord_id":"9","reason":%q}`, strings.Repeat("長", 501)),
		fmt.Sprintf(`{"discord_id":"9","banned_until":%q}`, s.clk.Now().Add(-time.Hour).Format(time.RFC3339)),
		fmt.Sprintf(`{"discord_id":"9","banned_until":%q}`, s.clk.Now().Format(time.RFC3339)),
		fmt.Sprintf(`{"discord_id":"9","banned_until":%q}`, s.clk.Now().Add(time.Nanosecond).Format(time.RFC3339Nano)),
	} {
		r := s.membershipRequest(t, admin, http.MethodPost, adminBans, body, http.StatusBadRequest)
		require.Contains(t, []string{"REQUEST_VALIDATION_FAILED", "IDENTITY_BAN_INVALID"}, problem(t, r).Code, body)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.bans")
}

func (s identityServer) bindBanTarget(t *testing.T, actor partyActor, discordID string) uuid.UUID {
	t.Helper()
	id := s.membershipAccount(t, actor)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.auth_identities (id, account_id, provider, subject, created_at)
        VALUES ($1,$2,'DISCORD',$3,$4)`, uuid.New(), id, discordID, s.clk.Now())
	require.NoError(t, err)
	return id
}

func TestAdminBans_ProtectAdministrators(t *testing.T) {
	s := newAdminServer(t)
	admin, other := s.contentAdmin(t, "BANSELF"), s.contentAdmin(t, "BANOTHER")
	s.bindBanTarget(t, admin, "910")
	s.bindBanTarget(t, other, "911")
	for _, subject := range []string{"910", "911"} {
		r := s.membershipRequest(t, admin, http.MethodPost, adminBans, fmt.Sprintf(`{"discord_id":%q}`, subject), http.StatusForbidden)
		require.Equal(t, "IDENTITY_BAN_ADMIN_PROTECTED", problem(t, r).Code)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.bans")
	s.requireGuildCount(t, 2, "SELECT count(*) FROM identity.sessions WHERE revoked_at IS NULL")
	s.banPage(t, other, "")
}
