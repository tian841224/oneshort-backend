//go:build integration

// 用途：以實際 HTTP 路由、資料庫與即時事件驗證公會入會、成員管理及職務異動。

package app_test

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
)

func (s identityServer) membershipRequest(t *testing.T, actor partyActor, method, path, body string, status int) result {
	t.Helper()
	r, _ := s.send(t, method, path, randomIP(), actor.token, body)
	require.Equal(t, status, r.status, "%s %s %s", method, path, r.body)
	require.NotEmpty(t, r.header.Get("X-Request-ID"))
	if status == http.StatusNoContent {
		require.Empty(t, r.body)
	}
	return r
}

func (s identityServer) membershipGuild(t *testing.T, leader partyActor, body string) string {
	t.Helper()
	r := s.membershipRequest(t, leader, http.MethodPost, "/guilds", body, http.StatusCreated)
	var g guildDetailResp
	r.decode(t, &g)
	require.NotEqual(t, uuid.Nil, g.ID)
	return "/guilds/" + g.ID.String()
}

func (s identityServer) membershipAccount(t *testing.T, actor partyActor) uuid.UUID {
	t.Helper()
	var id uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), "SELECT account_id FROM identity.characters WHERE id = $1", actor.characterID).Scan(&id))
	return id
}

func (s identityServer) joinGuildAs(t *testing.T, actor partyActor, path, body, status string) {
	t.Helper()
	r := s.membershipRequest(t, actor, http.MethodPost, path+"/join-requests", body, http.StatusCreated)
	require.JSONEq(t, `{"status":"`+status+`"}`, string(r.body))
}

func TestGuildMembership_MemberAccess(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	path := "/guilds/" + uuid.NewString()
	id := uuid.NewString()
	for _, tc := range []struct{ method, path, body string }{
		{http.MethodGet, "/me/guilds", ""},
		{http.MethodPost, path + "/join-requests", "{}"},
		{http.MethodGet, path + "/join-requests", ""},
		{http.MethodPatch, path + "/join-requests/" + id, `{"action":"accept"}`},
		{http.MethodGet, path + "/members", ""},
		{http.MethodPatch, path + "/members/" + id, `{"role":"OFFICER"}`},
		{http.MethodDelete, path + "/members/" + id, ""},
		{http.MethodDelete, path + "/members/me", ""},
		{http.MethodPost, path + "/leadership-transfers", `{"account_id":"` + id + `"}`},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			r := s.membershipRequest(t, partyActor{}, tc.method, tc.path, tc.body, http.StatusUnauthorized)
			require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)
			r = s.membershipRequest(t, guest, tc.method, tc.path, tc.body, http.StatusForbidden)
			require.Equal(t, apperr.CodeAccessMemberRequired, problem(t, r).Code)
		})
	}
}

func TestGuildMembership_JoinAndList(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMLEAD", 100)
	member := s.member(t, "GMMEM", 1)
	memberID := s.membershipAccount(t, member)
	path := s.membershipGuild(t, leader, `{"name":"自由加入","join_mode":"OPEN","min_level":200}`)
	secret := s.membershipGuild(t, leader, `{"name":"密碼入會","join_mode":"PASSWORD","password":"風之谷"}`)
	r := s.membershipRequest(t, member, http.MethodGet, "/me/guilds", "", http.StatusOK)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	r = s.membershipRequest(t, member, http.MethodGet, path+"/members", "", http.StatusNotFound)
	require.Equal(t, "GUILD_NOT_FOUND", problem(t, r).Code)

	s.clk.Advance(time.Second)
	s.joinGuildAs(t, member, path, "{}", "JOINED")
	r = s.membershipRequest(t, member, http.MethodPost, path+"/join-requests", "{}", http.StatusConflict)
	require.Equal(t, "GUILD_ALREADY_MEMBER", problem(t, r).Code)
	r = s.membershipRequest(t, member, http.MethodPost, secret+"/join-requests", "{}", http.StatusBadRequest)
	require.Equal(t, "GUILD_PASSWORD_REQUIRED", problem(t, r).Code)
	r = s.membershipRequest(t, member, http.MethodPost, secret+"/join-requests", `{"password":"錯誤"}`, http.StatusForbidden)
	require.Equal(t, "GUILD_PASSWORD_INCORRECT", problem(t, r).Code)
	s.clk.Advance(time.Second)
	s.joinGuildAs(t, member, secret, `{"password":"風之谷"}`, "JOINED")
	type guildPage struct {
		Items []guildDetailResp `json:"items"`
		Next  *string           `json:"next_cursor"`
	}
	r = s.membershipRequest(t, member, http.MethodGet, "/me/guilds?limit=1", "", http.StatusOK)
	require.NotContains(t, string(r.body), "password_hash")
	require.NotContains(t, string(r.body), "風之谷")
	var first, second guildPage
	r.decode(t, &first)
	require.Len(t, first.Items, 1)
	require.Equal(t, secret, "/guilds/"+first.Items[0].ID.String())
	require.NotNil(t, first.Items[0].MyRole)
	require.Equal(t, "MEMBER", *first.Items[0].MyRole)
	require.Equal(t, int32(2), first.Items[0].MemberCount)
	require.NotNil(t, first.Next)
	r = s.membershipRequest(t, member, http.MethodGet, "/me/guilds?limit=1&cursor="+*first.Next, "", http.StatusOK)
	r.decode(t, &second)
	require.Len(t, second.Items, 1)
	require.Equal(t, path, "/guilds/"+second.Items[0].ID.String())
	require.Nil(t, second.Next)

	type memberPage struct {
		Items []guildOfficerResp `json:"items"`
		Next  *string            `json:"next_cursor"`
	}
	var members, officers memberPage
	r = s.membershipRequest(t, member, http.MethodGet, path+"/members?limit=1", "", http.StatusOK)
	r.decode(t, &members)
	require.Len(t, members.Items, 1)
	require.Equal(t, memberID, members.Items[0].AccountID)
	require.Equal(t, "MEMBER", members.Items[0].Role)
	require.NotNil(t, members.Items[0].DisplayName)
	require.Equal(t, "玩家GMMEM", *members.Items[0].DisplayName)
	require.NotNil(t, members.Next)
	r = s.membershipRequest(t, member, http.MethodGet, path+"/members?limit=1&cursor="+*members.Next, "", http.StatusOK)
	r.decode(t, &officers)
	require.Len(t, officers.Items, 1)
	require.Equal(t, "LEADER", officers.Items[0].Role)
	require.Nil(t, officers.Next)
	for _, p := range []string{"/me/guilds?limit=0", path + "/members?cursor=bad", path + "/join-requests?limit=101"} {
		r = s.membershipRequest(t, leader, http.MethodGet, p, "", http.StatusBadRequest)
		require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
	}
}

func TestGuildMembership_OnlyMemberAccountsCountTowardsCapacity(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMCLD", 90)
	member := s.member(t, "GMCMB", 80)
	leaderID := s.membershipAccount(t, leader)
	guestID := s.membershipAccount(t, s.guestActor(t))
	path := s.membershipGuild(t, leader, `{"name":"會員名額","join_mode":"OPEN","capacity":2}`)
	guildID := uuid.MustParse(strings.TrimPrefix(path, "/guilds/"))
	s.clk.Advance(time.Second)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at)
		VALUES ($1, $2, 'OFFICER', $3)`, guildID, guestID, s.clk.Now())
	require.NoError(t, err)

	requireMembership := func(t *testing.T, ids ...uuid.UUID) {
		t.Helper()
		t.Run("公開詳情與幹部", func(t *testing.T) {
			var detail guildDetailResp
			s.membershipRequest(t, partyActor{}, http.MethodGet, path, "", http.StatusOK).decode(t, &detail)
			require.Len(t, detail.Officers, 1)
			require.Equal(t, leaderID, detail.Officers[0].AccountID)
			require.Equal(t, len(ids), int(detail.MemberCount))
		})
		for _, tc := range []struct {
			path  string
			actor partyActor
		}{{"/guilds", partyActor{}}, {"/me/guilds", leader}} {
			t.Run(tc.path, func(t *testing.T) {
				var page struct {
					Items []guildDetailResp `json:"items"`
				}
				s.membershipRequest(t, tc.actor, http.MethodGet, tc.path, "", http.StatusOK).decode(t, &page)
				require.Len(t, page.Items, 1)
				require.Equal(t, guildID, page.Items[0].ID)
				require.Equal(t, len(ids), int(page.Items[0].MemberCount))
			})
		}
		t.Run("成員依入會時間排序", func(t *testing.T) {
			var page struct {
				Items []guildOfficerResp `json:"items"`
				Next  *string            `json:"next_cursor"`
			}
			s.membershipRequest(t, leader, http.MethodGet, path+"/members?limit=2", "", http.StatusOK).decode(t, &page)
			require.Len(t, page.Items, len(ids))
			for i, id := range ids {
				require.Equal(t, id, page.Items[i].AccountID)
			}
			require.Nil(t, page.Next)
		})
	}
	t.Run("訪客幹部不列入名單", func(t *testing.T) {
		requireMembership(t, leaderID)
	})
	s.clk.Advance(time.Second)
	s.joinGuildAs(t, member, path, "{}", "JOINED")
	t.Run("兩位正式會員才算滿員", func(t *testing.T) {
		requireMembership(t, s.membershipAccount(t, member), leaderID)
		r := s.membershipRequest(t, s.member(t, "GMCEX", 70), http.MethodPost, path+"/join-requests", "{}", http.StatusConflict)
		require.Equal(t, "GUILD_FULL", problem(t, r).Code)
	})
	s.membershipRequest(t, leader, http.MethodDelete, path, "", http.StatusNoContent)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_members WHERE guild_id = $1", guildID)
}

func TestGuildMembership_LockMemberRoleUsesActiveMemberAccounts(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMLCK", 90)
	guest := s.guestActor(t)
	path := s.membershipGuild(t, leader, `{"name":"帳號職務","join_mode":"OPEN"}`)
	guildID := uuid.MustParse(strings.TrimPrefix(path, "/guilds/"))
	leaderID := s.membershipAccount(t, leader)
	guestID := s.membershipAccount(t, guest)
	accountID := uuid.New()
	_, err := s.pool.Exec(t.Context(), "INSERT INTO identity.accounts (id, kind, created_at) VALUES ($1, 'MEMBER', $2)", accountID, s.clk.Now())
	require.NoError(t, err)
	// 會員沒有角色仍保有職務；資料不一致的訪客即使有成員列也不能取得管理權。
	_, err = s.pool.Exec(t.Context(), `INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at)
		VALUES ($1, $2, 'OFFICER', $4), ($1, $3, 'OFFICER', $4)`, guildID, accountID, guestID, s.clk.Now())
	require.NoError(t, err)
	readRoles := func() map[uuid.UUID]string {
		t.Helper()
		var roles map[uuid.UUID]string
		require.NoError(t, s.container.Tx.Run(t.Context(), func(ctx context.Context, tx db.Tx) error {
			current, err := s.container.Guild.LockMemberRole(ctx, tx, guildID, accountID, guestID, leaderID, accountID, uuid.New())
			roles = current
			return err
		}))
		return roles
	}
	require.Equal(t, map[uuid.UUID]string{leaderID: "LEADER", accountID: "OFFICER"}, readRoles())
	_, err = s.pool.Exec(t.Context(), "UPDATE guild.guilds SET is_active = false WHERE id = $1", guildID)
	require.NoError(t, err)
	require.Empty(t, readRoles())
}

func TestGuildMembership_DisplayNameUsesPrimaryLevelAndCreationTime(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GMNAME", 20)
	path := s.membershipGuild(t, leader, `{"name":"顯示名稱","join_mode":"OPEN"}`)
	accountID := s.membershipAccount(t, leader)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.characters
		(id, account_id, player_code, name, job_class_id, level, is_primary, created_at, updated_at)
		VALUES ('00000000-0000-4000-8000-000000000002',$1,'GMNAME2','較早建立',100,200,false,$2,$2),
		       ('00000000-0000-4000-8000-000000000001',$1,'GMNAME3','較晚建立',100,200,false,$3,$3)`,
		accountID, s.clk.Now().Add(time.Second), s.clk.Now().Add(2*time.Second))
	require.NoError(t, err)
	requireName := func(expected, code string) {
		t.Helper()
		var page struct {
			Items []guildOfficerResp `json:"items"`
		}
		s.membershipRequest(t, leader, http.MethodGet, path+"/members", "", http.StatusOK).decode(t, &page)
		require.Len(t, page.Items, 1)
		require.NotNil(t, page.Items[0].DisplayName)
		require.Equal(t, expected, *page.Items[0].DisplayName)
		require.Equal(t, map[string]string{expected: code}, characterCodes(t, s.membershipRequest(t, leader, http.MethodGet, path+"/members", "", http.StatusOK).body))
		var detail guildDetailResp
		s.membershipRequest(t, leader, http.MethodGet, path, "", http.StatusOK).decode(t, &detail)
		require.Len(t, detail.Officers, 1)
		require.NotNil(t, detail.Officers[0].DisplayName)
		require.Equal(t, expected, *detail.Officers[0].DisplayName)
		require.Equal(t, map[string]string{expected: code}, characterCodes(t, s.membershipRequest(t, leader, http.MethodGet, path, "", http.StatusOK).body))
	}
	requireName("玩家GMNAME", s.playerCode(t, leader.characterID))
	_, err = s.pool.Exec(t.Context(), "UPDATE identity.characters SET is_primary = false WHERE id = $1", leader.characterID)
	require.NoError(t, err)
	requireName("較早建立", "GMNAME2")
}
