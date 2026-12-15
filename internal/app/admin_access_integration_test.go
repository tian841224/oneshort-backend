//go:build integration

// 用途：檢查管理路由的掛載範圍、登入與權限重驗，以及防重送與來源限制。

package app_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
)

func newAdminServer(t *testing.T) identityServer {
	t.Helper()
	s, _ := newAdminServerWithDiscord(t)
	return s
}

func newAdminServerWithDiscord(t *testing.T) (identityServer, *discord.Fake) {
	t.Helper()
	dc := discord.NewFake(frontend + "/auth/discord/callback")
	c := newContainerWithDiscord(t, dc)
	h, err := c.HTTPHandlerWithTestRoutes(c.Moderation.AdminRoutes())
	require.NoError(t, err)
	return startIdentityServer(t, c, h), dc
}

type adminRequest struct {
	method, path, body string
}

func adminRequests() []adminRequest {
	return []adminRequest{
		{http.MethodGet, "/admin/stats", ""},
		{http.MethodGet, "/admin/bans", ""},
		{http.MethodPost, "/admin/bans", `{"discord_id":"1673319","reason":"管理端測試"}`},
		{http.MethodDelete, "/admin/bans/" + uuid.NewString(), ""},
		{http.MethodGet, "/admin/parties", ""},
		{http.MethodDelete, "/admin/parties/" + uuid.NewString(), ""},
		{http.MethodGet, "/admin/guilds", ""},
		{http.MethodDelete, "/admin/guilds/" + uuid.NewString(), ""},
	}
}

func TestAdminActions_NotMountedByDefault(t *testing.T) {
	c := newContainer(t)
	for _, env := range []config.Env{config.EnvLocal, config.EnvDemo, config.EnvProduction} {
		t.Run(string(env), func(t *testing.T) {
			c.Config.AppEnv = env
			h, _, err := c.HTTPHandler()
			require.NoError(t, err)
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			for _, q := range adminRequests() {
				r := do(t, srv, q.method, app.APIPrefix+q.path, origin(frontend))
				require.Equal(t, http.StatusNotFound, r.status, "%s %s %s", q.method, q.path, r.body)
				require.Equal(t, apperr.CodeRequestNotFound, problem(t, r).Code)
			}
		})
	}
}

func TestAdminActions_RequireCurrentPrivileges(t *testing.T) {
	s := newAdminServer(t)
	demoted, revoked := s.contentAdmin(t, "AAREMOVE"), s.contentAdmin(t, "AAEXPIRE")
	s.removeCachedAdminAccess(t, demoted, false)
	s.removeCachedAdminAccess(t, revoked, true)
	for _, tc := range []struct {
		name   string
		actor  partyActor
		status int
		code   string
	}{
		{"anonymous", partyActor{}, http.StatusUnauthorized, apperr.CodeAccessSessionRequired},
		{"guest", s.guestActor(t), http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"member", s.member(t, "AANORMAL", 100), http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"demoted", demoted, http.StatusForbidden, apperr.CodeAccessAdminRequired},
		{"revoked", revoked, http.StatusUnauthorized, apperr.CodeAccessSessionRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, q := range adminRequests() {
				r := s.membershipRequest(t, tc.actor, q.method, q.path, q.body, tc.status)
				require.Equal(t, tc.code, problem(t, r).Code, "%s %s", q.method, q.path)
			}
			s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.bans")
		})
	}
}

func TestAdminActions_WritesRequireAllowedOrigin(t *testing.T) {
	s := newAdminServer(t)
	for _, q := range adminRequests() {
		if q.method == http.MethodGet {
			continue
		}
		for _, header := range []http.Header{nil, origin("https://evil.example")} {
			r := do(t, s.srv, q.method, app.APIPrefix+q.path, header)
			require.Equal(t, http.StatusForbidden, r.status, string(r.body))
			require.Equal(t, apperr.CodeAccessOriginRejected, problem(t, r).Code)
		}
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM identity.bans")
}

func TestAdminActions_ReplayRequiresCurrentPrivileges(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "AAREPLAY")
	room := s.approvalParty(t, s.member(t, "AAPARTY", 90), s.firstRaidTargetID(t), `"slots":[{},{}]`)
	guildPath := s.membershipGuild(t, s.member(t, "AAGUILD", 80), `{"name":"管理測試","join_mode":"OPEN"}`)
	writes := []adminRequest{
		{http.MethodPost, "/admin/bans", `{"discord_id":"120002","reason":"受限內容"}`},
		{http.MethodDelete, "/admin/bans/", ""},
		{http.MethodDelete, "/admin/parties/" + room.ID.String(), ""},
		{http.MethodDelete, "/admin" + guildPath, ""},
	}
	keys := make([]string, len(writes))
	for i, q := range writes {
		keys[i] = uuid.NewString()
		r := sendIdem(t, s, q.method, q.path, admin.token, keys[i], q.body)
		if q.method == http.MethodPost {
			require.Equal(t, http.StatusCreated, r.status, string(r.body))
			var ban struct {
				ID uuid.UUID `json:"id"`
			}
			r.decode(t, &ban)
			require.NotEqual(t, uuid.Nil, ban.ID)
			writes[1].path += ban.ID.String()
		} else {
			require.Equal(t, http.StatusNoContent, r.status, string(r.body))
		}
		replay := sendIdem(t, s, q.method, q.path, admin.token, keys[i], q.body)
		require.Equal(t, "true", replay.header.Get("Idempotent-Replayed"), q.path)
		require.Equal(t, r.status, replay.status)
		require.Equal(t, r.body, replay.body)
	}
	s.removeCachedAdminAccess(t, admin, false)
	for i, q := range writes {
		r := sendIdem(t, s, q.method, q.path, admin.token, keys[i], q.body)
		require.Equal(t, http.StatusForbidden, r.status, string(r.body))
		require.Equal(t, apperr.CodeAccessAdminRequired, problem(t, r).Code)
		require.Empty(t, r.header.Get("Idempotent-Replayed"))
		require.NotContains(t, string(r.body), "受限內容")
	}
	s.requireGuildCount(t, 1, "SELECT count(*) FROM identity.bans WHERE lifted_at IS NOT NULL")
}

func TestAdminActions_InvalidQueriesAndPaths(t *testing.T) {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "AAQUERY")
	for _, base := range []string{"/admin/bans", "/admin/parties", "/admin/guilds"} {
		s.membershipRequest(t, admin, http.MethodDelete, base+"/bad-id", "", http.StatusBadRequest)
		for _, suffix := range []string{"?cursor=not_a_cursor", "?limit=101", "?limit=0"} {
			s.membershipRequest(t, admin, http.MethodGet, base+suffix, "", http.StatusBadRequest)
		}
	}
	for _, path := range []string{
		"/admin/bans?status=permanent", "/admin/bans?discord_id=abc",
		"/admin/parties?status=hidden", "/admin/parties?guild_id=invalid",
		"/admin/guilds?is_active=maybe", "/admin/guilds?q=" + strings.Repeat("x", 201),
	} {
		s.membershipRequest(t, admin, http.MethodGet, path, "", http.StatusBadRequest)
	}
}
