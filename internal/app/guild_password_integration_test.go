//go:build integration

// 用途：驗證公會入會設定變更時的交易結果，以及帳號與來源 IP 各自的密碼錯誤額度。

package app_test

import (
	"net/http"
	"net/netip"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/ratelimit"
)

func TestGuildJoinPassword_RechecksAfterLock(t *testing.T) {
	for _, tc := range []struct {
		name, patch string
	}{
		{"更換密碼", `{"password":"新設定"}`},
		{"改為公開", `{"join_mode":"OPEN"}`},
		{"改為審核", `{"join_mode":"APPROVAL"}`},
		{"等待時登入到期", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newIdentityServer(t)
			owner, member := s.member(t, "GWCHIEF", 90), s.member(t, "GWJOIN", 70)
			path := s.membershipGuild(t, owner, `{"name":"待入會","join_mode":"PASSWORD","password":"原設定"}`)
			status, code := http.StatusConflict, "GUILD_JOIN_SETTINGS_CHANGED"
			if tc.patch == "" {
				p, err := s.container.Identity.Resolve(t.Context(), member.token)
				require.NoError(t, err)
				tag, err := s.pool.Exec(t.Context(), `UPDATE identity.sessions SET expires_at=$1 WHERE id=$2`, s.clk.Now().Add(time.Second), p.SessionID)
				require.NoError(t, err)
				require.EqualValues(t, 1, tag.RowsAffected())
				status, code = http.StatusUnauthorized, "ACCESS_SESSION_REQUIRED"
			}
			ip := randomIP()
			r := s.raceOnAccountLock(t, member, func() result {
				res, _ := s.send(t, http.MethodPost, path+"/join-requests", ip, member.token, `{"password":"原設定"}`)
				return res
			}, func() {
				if tc.patch == "" {
					s.clk.Advance(time.Second)
					return
				}
				s.membershipRequest(t, owner, http.MethodPatch, path, tc.patch, http.StatusOK)
			})
			require.Equal(t, status, r.status, string(r.body))
			require.Equal(t, code, problem(t, r).Code)
			id := strings.TrimPrefix(path, "/guilds/")
			account := s.membershipAccount(t, member).String() + ":" + id
			s.useGuildQuota(t, ratelimit.GuildPassword, account, 5)
			s.useGuildQuota(t, ratelimit.GuildPasswordIP, ip, 30)
			s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE guild_id=$1", id)
			s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_join_requests WHERE guild_id=$1", id)
			s.requireGuildCount(t, 0, `SELECT count(*) FROM platform.outbox_events
				WHERE type IN ('guild.member_joined','guild.join_request.created') AND data->>'guild_id'=$1`, id)
		})
	}
}

func TestGuildJoinPassword_LimitsAndRefunds(t *testing.T) {
	s := newIdentityServer(t)
	owner, member := s.member(t, "GLCHIEF", 90), s.member(t, "GLJOIN", 70)
	path := s.membershipGuild(t, owner, `{"name":"月光","join_mode":"PASSWORD","password":"明月","capacity":1}`)
	id := strings.TrimPrefix(path, "/guilds/")
	account := s.membershipAccount(t, member).String() + ":" + id
	ip := randomIP()
	const valid = `{"password":"明月"}`
	join := func(body string, status int, code string) {
		t.Helper()
		r, _ := s.send(t, http.MethodPost, path+"/join-requests", ip, member.token, body)
		require.Equal(t, status, r.status, string(r.body))
		if code != "" {
			require.Equal(t, code, problem(t, r).Code)
		}
	}
	limited := func(guild, addr, wait string) {
		t.Helper()
		r, _ := s.send(t, http.MethodPost, guild+"/join-requests", addr, member.token, valid)
		require.Equal(t, http.StatusTooManyRequests, r.status, string(r.body))
		require.Equal(t, "REQUEST_RATE_LIMITED", problem(t, r).Code)
		require.Equal(t, wait, r.header.Get("Retry-After"))
	}

	// 限流器預留額度，讓兩層各只剩一次。隊伍共用相同來源，但不消耗公會的額度。
	s.useGuildQuota(t, ratelimit.PartyPasswordIP, ip, 30)
	s.useGuildQuota(t, ratelimit.GuildPassword, account, 4)
	s.useGuildQuota(t, ratelimit.GuildPasswordIP, ip, 29)
	join("{}", http.StatusBadRequest, "GUILD_PASSWORD_REQUIRED")
	join(valid, http.StatusConflict, "GUILD_FULL")
	join(`{"password":"不符"}`, http.StatusForbidden, "GUILD_PASSWORD_INCORRECT")
	limited(path, randomIP(), "120")
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_members WHERE guild_id=$1", id)

	// 同帳號另一公會的額度仍完整，同一 IP 被拒時須退回剛預留的帳號額度。
	another := s.membershipGuild(t, owner, `{"name":"日光","join_mode":"PASSWORD","password":"明月"}`)
	otherKey := s.membershipAccount(t, member).String() + ":" + strings.TrimPrefix(another, "/guilds/")
	s.useGuildQuota(t, ratelimit.GuildPassword, otherKey, 4)
	limited(another, ip, "120")
	s.clk.Advance(119 * time.Second)
	limited(path, randomIP(), "1")
	limited(another, ip, "1")
	s.joinGuildAs(t, member, another, valid, "JOINED")
	s.useGuildQuota(t, ratelimit.GuildPassword, otherKey, 1)

	s.clk.Advance(time.Second)
	s.membershipRequest(t, owner, http.MethodPatch, path, `{"capacity":2}`, http.StatusOK)
	join(valid, http.StatusCreated, "")
	s.useGuildQuota(t, ratelimit.GuildPassword, account, 1)
	s.useGuildQuota(t, ratelimit.GuildPasswordIP, ip, 1)
}

func (s identityServer) useGuildQuota(t *testing.T, class ratelimit.Class, subject string, count int) {
	t.Helper()
	if class == ratelimit.GuildPasswordIP || class == ratelimit.PartyPasswordIP {
		// randomIP 產生 IPv6 位址，整個 /64 共用一份額度。
		subject = netip.PrefixFrom(netip.MustParseAddr(subject), 64).Masked().String()
	}
	for range count {
		d, err := s.container.Limiter.Allow(t.Context(), class, subject)
		require.NoError(t, err)
		require.True(t, d.Allowed)
	}
}
