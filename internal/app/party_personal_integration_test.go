//go:build integration

// 用途：從 HTTP 驗證我的待審申請與大廳最近活動，包含排序、分頁和隊伍卡片的可見欄位。

package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestPartyPersonal_ApplicationAccess(t *testing.T) {
	s := newIdentityServer(t)
	const path = "/me/applications"
	r, _ := s.send(t, http.MethodGet, path, randomIP(), "", "")
	require.Equal(t, http.StatusUnauthorized, r.status)
	require.Equal(t, "ACCESS_SESSION_REQUIRED", problem(t, r).Code)

	guest := s.guestActor(t)
	for _, query := range []string{"?party_id=invalid", "?limit=0", "?limit=101", "?cursor=invalid"} {
		r, _ := s.send(t, http.MethodGet, path+query, randomIP(), guest.token, "")
		require.Equal(t, http.StatusBadRequest, r.status, query)
		require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	}

	leader := s.member(t, "MYLEAD", 80)
	p := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"slots":[{},{}]`)
	application, _ := s.apply(t, guest, p.ID, "", http.StatusCreated)
	filtered := path + "?party_id=" + p.ID.String()
	r, _ = s.send(t, http.MethodGet, filtered, randomIP(), guest.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var list struct {
		Items []applicationBody `json:"items"`
	}
	r.decode(t, &list)
	require.Equal(t, []applicationBody{application}, list.Items)

	// 即使有審核權限，自己的申請仍只包含本人名下的角色。
	r, _ = s.send(t, http.MethodGet, filtered, randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, r.status)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	s.review(t, leader, p.ID, application.ID, "reject", http.StatusOK)
	r, _ = s.send(t, http.MethodGet, path, randomIP(), guest.token, "")
	require.Equal(t, http.StatusOK, r.status)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
}

func TestPartyPersonal_ApplicationsByAccount(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	player := s.member(t, "MYMAIN", 60)
	alt := s.leaveAlt(t, player, "MYALT")
	leader := s.member(t, "MYHOST", 80)
	createdAt := s.clk.Now()
	hidden := s.approvalParty(t, leader, raid, `"channel":"9321"`, `"requires_password":true`, `"password":"測試密碼"`)
	quick := s.approvalParty(t, s.member(t, "MYQUICK", 80), raid, `"kind":"QUICK"`, `"channel":"42"`, `"show_channel_on_card":true`)
	guild := s.approvalParty(t, s.member(t, "MYGUILD", 80), raid)
	old, _ := s.apply(t, player, quick.ID, "", http.StatusCreated)
	s.clk.Advance(time.Minute)
	issuedAt := s.clk.Now()
	first, _ := s.apply(t, player, hidden.ID, `,"password":"測試密碼"`, http.StatusCreated)
	second, _ := s.apply(t, alt, hidden.ID, fmt.Sprintf(`,"password":"測試密碼","preferred_slot_id":%q`, hidden.Slots[1].ID), http.StatusCreated)
	s.apply(t, player, guild.ID, "", http.StatusCreated)
	s.apply(t, s.member(t, "MYOTHER", 60), hidden.ID, `,"password":"測試密碼"`, http.StatusCreated)
	s.patchParty(t, leader, hidden.ID, `{"title":"重新集合"}`, http.StatusOK)
	deleted, _ := s.send(t, http.MethodDelete, "/me/characters/"+alt.characterID.String(), randomIP(), player.token, "")
	require.Equal(t, http.StatusNoContent, deleted.status)
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1`, hidden.ID)
	require.NoError(t, err)
	guildID := uuid.New()
	_, err = s.pool.Exec(t.Context(), `
		INSERT INTO guild.guilds (id, name, join_mode, min_level, is_active, created_at, updated_at)
		VALUES ($1, '測試公會', 'OPEN', 0, true, $2, $2)`, guildID, s.clk.Now())
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `UPDATE party.parties SET scope='GUILD', guild_id=$2 WHERE id=$1`, guild.ID, guildID)
	require.NoError(t, err)

	type applicationPage struct {
		Items []struct {
			applicationBody
			CreatedAt time.Time       `json:"created_at"`
			DecidedAt json.RawMessage `json:"decided_at"`
			Party     map[string]any  `json:"party"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	get := func(query string) applicationPage {
		t.Helper()
		r, _ := s.send(t, http.MethodGet, "/me/applications"+query, randomIP(), player.token, "")
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		require.Equal(t, "no-store", r.header.Get("Cache-Control"))
		require.NotContains(t, string(r.body), "測試密碼")
		var list applicationPage
		r.decode(t, &list)
		return list
	}

	// 同時申請時，較大的申請 ID 在前，游標也要能區分同一支隊伍的兩個角色。
	if first.ID.String() < second.ID.String() {
		first, second = second, first
	}
	page := get("?limit=1")
	require.Len(t, page.Items, 1)
	require.Equal(t, first, page.Items[0].applicationBody)
	require.Equal(t, issuedAt, page.Items[0].CreatedAt)
	require.JSONEq(t, "null", string(page.Items[0].DecidedAt))
	card := page.Items[0].Party
	require.Equal(t, hidden.ID.String(), card["id"])
	require.Equal(t, createdAt.Format(time.RFC3339Nano), card["created_at"])
	require.Equal(t, "HIDDEN", card["status"])
	require.Equal(t, "重新集合", card["title"])
	require.Equal(t, hidden.Target.Name, card["target_name"])
	require.EqualValues(t, 1, card["member_count"])
	require.EqualValues(t, 2, card["slot_count"])
	require.Equal(t, map[string]any{
		"id": leader.characterID.String(), "name": "玩家MYHOST", "job_class_id": float64(100), "level": float64(80),
	}, card["leader"])
	require.Equal(t, true, card["requires_password"])
	require.Contains(t, card, "channel")
	require.Nil(t, card["channel"])
	for _, key := range []string{"password", "password_ciphertext", "slots", "viewer", "note"} {
		require.NotContains(t, card, key)
	}
	require.NotNil(t, page.NextCursor)
	next := get("?cursor=" + *page.NextCursor)
	require.Len(t, next.Items, 2)
	require.Equal(t, second, next.Items[0].applicationBody)
	require.Equal(t, old, next.Items[1].applicationBody)
	require.Nil(t, next.Items[1].Party["channel"])
	require.Nil(t, next.NextCursor)

	filtered := get("?party_id=" + quick.ID.String())
	require.Len(t, filtered.Items, 1)
	require.Equal(t, old, filtered.Items[0].applicationBody)
	r, _ := s.send(t, http.MethodGet, "/parties/"+hidden.ID.String(), randomIP(), player.token, "")
	require.Equal(t, http.StatusNotFound, r.status)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
}

func TestPartyPersonal_RecentPublicCreations(t *testing.T) {
	s := newIdentityServer(t)
	const path = "/activity/recent"
	empty, _ := s.send(t, http.MethodGet, path, randomIP(), "", "")
	require.Equal(t, http.StatusOK, empty.status)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(empty.body))

	raid := s.firstRaidTargetID(t)
	create := func(leader partyActor, settings ...string) uuid.UUID {
		t.Helper()
		p, _ := s.createParty(t, leader, createBody(leader.characterID, raid, settings...), http.StatusCreated)
		return p.ID
	}
	leader := s.member(t, "ACTOLD", 80)
	oldest := create(leader)
	s.clk.Advance(time.Minute)
	sameA := create(s.member(t, "ACTA", 80))
	sameB := create(s.member(t, "ACTB", 80))
	s.clk.Advance(time.Minute)
	full := create(s.member(t, "ACTFULL", 80), `"slots":[{}]`)
	s.clk.Advance(time.Minute)
	locked := create(s.member(t, "ACTLOCK", 80), `"kind":"QUICK"`, `"channel":"73"`, `"requires_password":true`, `"password":"不公開"`, `"show_channel_on_card":true`)
	s.clk.Advance(time.Minute)
	open := create(s.member(t, "ACTOPEN", 80), `"kind":"QUICK"`, `"channel":"84"`, `"show_channel_on_card":true`)
	s.clk.Advance(time.Minute)
	hidden := create(s.member(t, "ACTHIDE", 80))
	closed := create(s.member(t, "ACTCLOSE", 80))
	guild := create(s.member(t, "ACTGUILD", 80))
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1`, hidden)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `UPDATE party.parties SET status='CLOSED', close_reason='LEADER_CLOSED', closed_at=$2 WHERE id=$1`, closed, s.clk.Now())
	require.NoError(t, err)
	guildID := uuid.New()
	_, err = s.pool.Exec(t.Context(), `
		INSERT INTO guild.guilds (id, name, join_mode, min_level, is_active, created_at, updated_at)
		VALUES ($1, '測試公會', 'OPEN', 0, true, $2, $2)`, guildID, s.clk.Now())
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `UPDATE party.parties SET scope='GUILD', guild_id=$2 WHERE id=$1`, guild, guildID)
	require.NoError(t, err)
	s.patchParty(t, leader, oldest, `{"title":"最後編輯但最早建立"}`, http.StatusOK)

	r, _ := s.send(t, http.MethodGet, path, randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Contains(t, r.header.Get("Content-Type"), "application/json")
	require.NotContains(t, string(r.body), "不公開")
	var list struct {
		Items      []map[string]any `json:"items"`
		NextCursor json.RawMessage  `json:"next_cursor"`
	}
	r.decode(t, &list)
	require.Len(t, list.Items, 5)
	require.JSONEq(t, "null", string(list.NextCursor))
	if sameA.String() < sameB.String() {
		sameA, sameB = sameB, sameA
	}
	for i, want := range []uuid.UUID{open, locked, full, sameA, sameB} {
		require.Equal(t, want.String(), list.Items[i]["id"])
		require.NotContains(t, list.Items[i], "password")
		require.NotContains(t, list.Items[i], "password_ciphertext")
	}
	require.Equal(t, "84", list.Items[0]["channel"])
	require.Nil(t, list.Items[1]["channel"])
	require.Equal(t, "ACTIVE", list.Items[2]["status"])
	require.Equal(t, "STANDARD", list.Items[2]["kind"])
	require.Equal(t, "QUICK", list.Items[0]["kind"])
}
