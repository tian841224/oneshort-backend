//go:build integration

// 用途：確認重送個人偏好時仍依公會目前會籍授權。

package app_test

import (
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestGuildPreferences_ReplayRequiresMembership(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "PREFLEAD", 100)
	member := s.member(t, "PREFPLAY", 80)
	guild := s.membershipGuild(t, leader, `{"name":"偏好重送","join_mode":"OPEN"}`)
	s.joinGuildAs(t, member, guild, "{}", "JOINED")
	path := guild + "/me/preferences"
	key := uuid.NewString()
	save := func() result {
		return sendIdem(t, s, http.MethodPut, path, member.token, key, `{"items":[]}`)
	}
	original := save()
	require.Equal(t, http.StatusOK, original.status, string(original.body))
	replay := save()
	require.Equal(t, "true", replay.header.Get("Idempotent-Replayed"))
	require.Equal(t, original.body, replay.body)

	s.membershipRequest(t, leader, http.MethodDelete, guild+"/members/"+s.membershipAccount(t, member).String(), "", http.StatusNoContent)
	denied := save()
	require.Equal(t, http.StatusNotFound, denied.status, string(denied.body))
	require.Equal(t, "GUILD_NOT_FOUND", problem(t, denied).Code)
	require.Empty(t, denied.header.Get("Idempotent-Replayed"))
	require.NotContains(t, string(denied.body), "items")
	s.joinGuildAs(t, member, guild, "{}", "JOINED")
	replay = save()
	require.Equal(t, "true", replay.header.Get("Idempotent-Replayed"))
	require.Equal(t, original.body, replay.body)
}
