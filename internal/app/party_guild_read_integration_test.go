//go:build integration

// 用途：驗證公會隊伍的列表、詳情、個人紀錄與即時房間只開放給相符的現任成員。

package app_test

import (
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func (s identityServer) partyReadGuild(t *testing.T, leader partyActor) uuid.UUID {
	t.Helper()
	r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, `{"name":"週末團","join_mode":"OPEN"}`)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var guild guildDetailResp
	r.decode(t, &guild)
	return guild.ID
}

func (s identityServer) addPartyReadMember(t *testing.T, guildID uuid.UUID, actor partyActor, role string) {
	t.Helper()
	tag, err := s.pool.Exec(t.Context(), `INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at)
		SELECT $1, account_id, $2, $3 FROM identity.characters WHERE id=$4`, guildID, role, s.clk.Now(), actor.characterID)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
}

func (s identityServer) readPartyAs(t *testing.T, actor partyActor, path string, status int) result {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, path, randomIP(), actor.token, "")
	require.Equal(t, status, r.status, "%s %s", path, r.body)
	switch status {
	case http.StatusBadRequest:
		require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	case http.StatusUnauthorized:
		require.Equal(t, "ACCESS_SESSION_REQUIRED", problem(t, r).Code)
	case http.StatusNotFound:
		require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	}
	return r
}

func (s identityServer) setReadPartyGuild(t *testing.T, partyID, guildID uuid.UUID) {
	t.Helper()
	tag, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET scope='GUILD', guild_id=$2 WHERE id=$1`, partyID, guildID)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
}

func TestPartyGuildRead_RolesAndApplications(t *testing.T) {
	s := newIdentityServer(t)
	owner, host := s.member(t, "GRO1", 80), s.member(t, "GRO2", 80)
	officer, applicant := s.member(t, "GRO3", 80), s.member(t, "GRO4", 80)
	member, outsider := s.member(t, "GRO5", 80), s.member(t, "GRO6", 80)
	guildID := s.partyReadGuild(t, owner)
	s.addPartyReadMember(t, guildID, host, "MEMBER")
	s.addPartyReadMember(t, guildID, applicant, "MEMBER")
	s.addPartyReadMember(t, guildID, member, "MEMBER")
	s.addPartyReadMember(t, guildID, officer, "OFFICER")
	s.partyReadGuild(t, outsider)
	party := s.approvalParty(t, host, s.firstRaidTargetID(t), `"channel":"3456"`)
	stale, _ := s.apply(t, outsider, party.ID, "", http.StatusCreated)
	s.clk.Advance(time.Second)
	pending, _ := s.apply(t, applicant, party.ID, "", http.StatusCreated)
	s.setReadPartyGuild(t, party.ID, guildID)
	path := "/parties/" + party.ID.String()
	room := "party:" + party.ID.String()
	for _, who := range []partyActor{{}, outsider, s.guestActor(t)} {
		s.readPartyAs(t, who, path, http.StatusNotFound)
	}
	s.readPartyAs(t, outsider, path+"/applications", http.StatusNotFound)
	s.readPartyAs(t, member, path+"/applications", http.StatusForbidden)
	detail := s.partyDetail(t, applicant, party.ID)
	require.True(t, detail.Viewer.HasPendingApplication)
	require.False(t, detail.Viewer.IsManager)
	require.Nil(t, detail.Channel)
	require.Nil(t, detail.Password)
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN', hidden_reason='MANUAL' WHERE id=$1`, party.ID)
	require.NoError(t, err)
	s.readPartyAs(t, applicant, path, http.StatusNotFound)
	for _, who := range []partyActor{owner, officer} {
		detail = s.partyDetail(t, who, party.ID)
		require.True(t, detail.Viewer.IsManager)
		require.False(t, detail.Viewer.IsMember)
		require.Equal(t, "3456", *detail.Channel)
		require.Nil(t, detail.Password)
		r := s.readPartyAs(t, who, path+"/applications?limit=1", http.StatusOK)
		require.Contains(t, string(r.body), pending.ID.String())
		require.NotContains(t, string(r.body), stale.ID.String())
		s.readPartyAs(t, who, path+"/messages", http.StatusNotFound)
		ws := dialTestWS(t, s.srv, who.token)
		require.Equal(t, "ack", subscribeRoom(t, ws, room).Op)
		require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, ws, room+":chat").Code)
		require.Equal(t, "ACCESS_FORBIDDEN", sendChat(t, ws, room+":chat", uuid.NewString(), "未在隊").Code)
		r = s.readPartyAs(t, who, "/parties?guild_id="+guildID.String(), http.StatusOK)
		require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	}
	r := s.readPartyAs(t, applicant, "/me/applications", http.StatusOK)
	require.Contains(t, string(r.body), pending.ID.String())
	require.Contains(t, string(r.body), guildID.String())
	r = s.readPartyAs(t, outsider, "/me/applications", http.StatusOK)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))

	// 公會密碼房：未驗密碼的一般成員回 403，會長與幹部可見明文密碼。
	pwdParty, _ := s.createParty(t, host, createBody(host.characterID, s.firstRaidTargetID(t),
		`"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID), `"scheduled_at":"2099-01-01T00:00:00Z"`,
		`"requires_password":true`, `"password":"私密隊伍"`, `"channel":"3456"`), http.StatusCreated)
	denied := s.readPartyAs(t, member, "/parties/"+pwdParty.ID.String(), http.StatusForbidden)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, denied).Code)
	for _, who := range []partyActor{owner, officer} {
		pwdDetail := s.partyDetail(t, who, pwdParty.ID)
		require.True(t, pwdDetail.Viewer.IsManager)
		require.Equal(t, "私密隊伍", *pwdDetail.Password)
	}
	// 申請者以正確密碼加入密碼房後，申請紀錄、成員詳情與公會列表都不得外洩明文密碼。
	joined, _ := s.apply(t, applicant, pwdParty.ID, `,"password":"私密隊伍"`, http.StatusCreated)
	require.Equal(t, "ACCEPTED", joined.Status)
	r = s.readPartyAs(t, applicant, "/me/applications", http.StatusOK)
	require.NotContains(t, string(r.body), "私密隊伍")
	r = s.readPartyAs(t, applicant, "/parties/"+pwdParty.ID.String(), http.StatusOK)
	require.NotContains(t, string(r.body), "私密隊伍")
	r = s.readPartyAs(t, member, "/parties?guild_id="+guildID.String(), http.StatusOK)
	require.Contains(t, string(r.body), pwdParty.ID.String())
	require.NotContains(t, string(r.body), "私密隊伍")
	_, err = s.pool.Exec(t.Context(), `UPDATE guild.guild_members SET role='MEMBER' WHERE guild_id=$1 AND role='OFFICER'`, guildID)
	require.NoError(t, err)
	s.readPartyAs(t, officer, path, http.StatusNotFound)
	ws := dialTestWS(t, s.srv, officer.token)
	require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, ws, room).Code)
}

func TestPartyGuildRead_MembershipBeforePagination(t *testing.T) {
	s := newIdentityServer(t)
	owner, actor := s.member(t, "GRM1", 80), s.member(t, "GRM2", 80)
	guildID := s.partyReadGuild(t, owner)
	s.addPartyReadMember(t, guildID, actor, "MEMBER")
	raid := s.firstRaidTargetID(t)
	public, _ := s.createParty(t, actor, createBody(actor.characterID, raid, fmt.Sprintf(`"scheduled_at":%q`, s.clk.Now().Add(time.Hour).Format(time.RFC3339))), http.StatusCreated)
	s.clk.Advance(time.Minute)
	party, _ := s.createParty(t, actor, createBody(actor.characterID, raid), http.StatusCreated)
	s.setReadPartyGuild(t, party.ID, guildID)
	room := "party:" + party.ID.String() + ":chat"
	ws := dialTestWS(t, s.srv, actor.token)
	require.Equal(t, "ack", subscribeRoom(t, ws, room).Op)
	require.Equal(t, "ack", sendChat(t, ws, room, uuid.NewString(), "在隊").Op)
	require.Len(t, s.partyMessages(t, actor, party.ID), 1)
	history := s.partyHistory(t, actor, "?limit=1")
	require.Equal(t, 2, history.Total)
	require.Len(t, history.Items, 1)
	require.Equal(t, party.ID, history.Items[0].PartyID)
	require.NotNil(t, history.NextCursor)
	r := s.readPartyAs(t, actor, "/parties?mine=true&limit=1", http.StatusOK)
	require.Contains(t, string(r.body), guildID.String())

	// 保留舊的在隊紀錄，驗證會員資格本身已足以限制所有讀取入口。
	_, err := s.pool.Exec(t.Context(), `DELETE FROM guild.guild_members WHERE guild_id=$1 AND role='MEMBER'`, guildID)
	require.NoError(t, err)
	s.readPartyAs(t, actor, "/parties/"+party.ID.String(), http.StatusNotFound)
	s.readPartyAs(t, actor, "/parties/"+party.ID.String()+"/applications", http.StatusNotFound)
	s.readPartyAs(t, actor, "/parties/"+party.ID.String()+"/messages", http.StatusNotFound)
	newWS := dialTestWS(t, s.srv, actor.token)
	require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, newWS, room).Code)
	require.Equal(t, "ACCESS_FORBIDDEN", sendChat(t, newWS, room, uuid.NewString(), "已離會").Code)
	for _, query := range []string{"?limit=1", "?cursor=" + *history.NextCursor} {
		got := s.partyHistory(t, actor, query)
		require.Equal(t, 1, got.Total)
		require.Len(t, got.Items, 1)
		require.Equal(t, public.ID, got.Items[0].PartyID)
		require.Nil(t, got.NextCursor)
	}
	r = s.readPartyAs(t, actor, "/parties?mine=true&limit=1", http.StatusOK)
	require.Contains(t, string(r.body), public.ID.String())
	require.NotContains(t, string(r.body), party.ID.String())
}

func TestPartyGuildRead_Closed(t *testing.T) {
	s := newIdentityServer(t)
	owner, host := s.member(t, "GRC1", 80), s.member(t, "GRC2", 80)
	guildID := s.partyReadGuild(t, owner)
	s.addPartyReadMember(t, guildID, host, "OFFICER")
	party, _ := s.createParty(t, host, createBody(host.characterID, s.firstRaidTargetID(t), `"requires_password":true`, `"password":"私密隊伍"`, `"channel":"3456"`), http.StatusCreated)
	s.disbandParty(t, host, party.ID, http.StatusNoContent)
	s.setReadPartyGuild(t, party.ID, guildID)
	path := "/parties/" + party.ID.String()
	s.readPartyAs(t, owner, path, http.StatusNotFound)
	s.clk.Advance(72*time.Hour - time.Microsecond)
	detail := s.partyDetail(t, host, party.ID)
	require.Zero(t, detail.Viewer)
	require.Nil(t, detail.Channel)
	require.Nil(t, detail.Password)
	require.NotNil(t, detail.Slots[0].Member)
	s.clk.Advance(time.Microsecond)
	s.readPartyAs(t, host, path, http.StatusNotFound)
	list := "/parties?guild_id=" + guildID.String()
	r := s.readPartyAs(t, owner, list, http.StatusOK)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	r = s.readPartyAs(t, owner, list+"&status=closed", http.StatusOK)
	require.Contains(t, string(r.body), party.ID.String())
	require.Contains(t, string(r.body), `"occupied":true`)
	require.NotContains(t, string(r.body), "member_id")
	require.NotContains(t, string(r.body), "私密隊伍")
	require.Contains(t, string(r.body), "玩家GRC2")
	_, err := s.pool.Exec(t.Context(), `UPDATE identity.characters SET deleted_at=$1 WHERE id=$2`, s.clk.Now(), host.characterID)
	require.NoError(t, err)
	r = s.readPartyAs(t, owner, list+"&status=CLOSED", http.StatusOK)
	require.Contains(t, string(r.body), `"leader":null`)
	require.NotContains(t, string(r.body), "玩家GRC2")
	_, err = s.pool.Exec(t.Context(), `UPDATE guild.guilds SET is_active=false WHERE id=$1`, guildID)
	require.NoError(t, err)
	s.readPartyAs(t, owner, list+"&status=CLOSED", http.StatusNotFound)
	require.Zero(t, s.partyHistory(t, host, "").Total)
}

func TestPartyGuildRead_ClosedRosterWithUnfinishedSeats(t *testing.T) {
	s := newIdentityServer(t)
	host, late := s.member(t, "GRHOST", 80), s.member(t, "GRLATE", 80)
	guildID := s.partyReadGuild(t, host)
	s.addPartyReadMember(t, guildID, late, "MEMBER")
	room, _ := s.createParty(t, host, createBody(host.characterID, s.firstRaidTargetID(t),
		`"scope":"GUILD"`, fmt.Sprintf(`"guild_id":%q`, guildID),
		`"slots":[{},{"min_level":50,"max_level":100}]`), http.StatusCreated)
	closed := s.clk.Now()
	s.clk.Advance(time.Microsecond)
	s.apply(t, late, room.ID, "", http.StatusCreated)
	// 舊資料未結束席位。只有第一格的隊長在關團當時已加入。
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties
		SET status='CLOSED', close_reason='LEADER_CLOSED', closed_at=$2 WHERE id=$1`, room.ID, closed)
	require.NoError(t, err)
	mine := "/parties?mine=true"
	guild := "/parties?guild_id=" + guildID.String() + "&status=CLOSED"
	empty := func(t *testing.T, who partyActor, path string) {
		t.Helper()
		r := s.readPartyAs(t, who, path, http.StatusOK)
		require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	}
	for _, tc := range []struct{ name, path string }{{"我的隊伍", mine}, {"公會歷史", guild}} {
		t.Run(tc.name, func(t *testing.T) {
			var page struct {
				Items []struct {
					ID          uuid.UUID `json:"id"`
					MemberCount int       `json:"member_count"`
					Leader      *struct {
						Name string `json:"name"`
					} `json:"leader"`
					Slots []struct {
						Occupied bool `json:"occupied"`
					} `json:"slots"`
				} `json:"items"`
			}
			s.readPartyAs(t, host, tc.path+"&level=80", http.StatusOK).decode(t, &page)
			require.Len(t, page.Items, 1)
			got := page.Items[0]
			require.Equal(t, room.ID, got.ID)
			require.Equal(t, 1, got.MemberCount)
			require.NotNil(t, got.Leader)
			require.Equal(t, "玩家GRHOST", got.Leader.Name)
			if tc.path == guild {
				require.Len(t, got.Slots, 2)
				require.True(t, got.Slots[0].Occupied)
				require.False(t, got.Slots[1].Occupied)
			}
			empty(t, host, tc.path+"&level=40")
		})
	}
	empty(t, late, mine)
	require.Zero(t, s.partyHistory(t, late, "").Total)
	history := s.partyHistory(t, host, "")
	require.Len(t, history.Items, 1)
	require.Equal(t, 1, history.Items[0].MemberCount)
	s.clk.Advance(72 * time.Hour)
	empty(t, host, mine)
	require.Contains(t, string(s.readPartyAs(t, late, guild, http.StatusOK).body), room.ID.String())
	s.clk.Advance(27 * 24 * time.Hour)
	require.Zero(t, s.partyHistory(t, host, "").Total)
}

func TestPartyGuildRead_ListAccess(t *testing.T) {
	s := newIdentityServer(t)
	owner, other := s.member(t, "GRH1", 80), s.member(t, "GRH2", 80)
	guildID := s.partyReadGuild(t, owner)
	s.partyReadGuild(t, other)
	path := "/parties?guild_id=" + guildID.String()
	for _, tc := range []struct {
		path  string
		actor partyActor
		want  int
	}{
		{path, partyActor{}, http.StatusUnauthorized},
		{path, s.guestActor(t), http.StatusNotFound},
		{path, other, http.StatusNotFound},
		{"/parties?guild_id=" + uuid.NewString(), owner, http.StatusNotFound},
		{"/parties?guild_id=invalid", owner, http.StatusBadRequest},
		{"/parties?guild_id=", owner, http.StatusBadRequest},
		{path + "&mine=true", owner, http.StatusBadRequest},
		{path + "&status=HIDDEN", owner, http.StatusBadRequest},
	} {
		s.readPartyAs(t, tc.actor, tc.path, tc.want)
	}
	for _, q := range []string{"", "&status=CLOSED", "&mine=false"} {
		r := s.readPartyAs(t, owner, path+q, http.StatusOK)
		require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	}
}

func TestPartyGuildRead_CreateAndList(t *testing.T) {
	s := newIdentityServer(t)
	owner, host := s.member(t, "GRLEAD", 80), s.member(t, "GRHOST", 80)
	guildID := s.partyReadGuild(t, owner)
	s.addPartyReadMember(t, guildID, host, "MEMBER")
	raid := s.firstRaidTargetID(t)
	path := "/parties?guild_id=" + guildID.String()
	guild := fmt.Sprintf(`"guild_id":%q`, guildID)
	room, reply := s.createParty(t, host, createBody(host.characterID, raid, `"scope":"GUILD"`, guild,
		`"channel":"6432"`, `"requires_password":true`, `"password":"隊伍密碼"`,
		`"note":"公會備註"`, `"slots":[{},{"job_class_ids":[100],"min_level":50,"max_level":100,"is_required":true,"note":"席位備註"}]`), http.StatusCreated)
	var detail struct {
		GuildID uuid.UUID `json:"guild_id"`
	}
	reply.decode(t, &detail)
	require.Equal(t, guildID, detail.GuildID)
	require.Nil(t, room.Password)
	require.True(t, room.Viewer.IsManager)
	require.True(t, room.Viewer.IsMember)
	require.NotContains(t, string(reply.body), "隊伍密碼")

	for _, target := range []string{"/parties", "/activity/recent", "/parties?mine=true", path + "&status=CLOSED", path + "&level=101", path + "&type=GROUP"} {
		r := s.readPartyAs(t, owner, target, http.StatusOK)
		require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	}
	r := s.readPartyAs(t, owner, path+"&job_class_id=100&level=60", http.StatusOK)
	var page struct {
		Items []struct {
			ID          uuid.UUID        `json:"id"`
			GuildID     uuid.UUID        `json:"guild_id"`
			Note        string           `json:"note"`
			Target      string           `json:"target_name"`
			Leader      map[string]any   `json:"leader"`
			Slots       []map[string]any `json:"slots"`
			MemberCount int              `json:"member_count"`
			Channel     *string          `json:"channel"`
		} `json:"items"`
	}
	r.decode(t, &page)
	require.Len(t, page.Items, 1)
	card := page.Items[0]
	require.Equal(t, room.ID, card.ID)
	require.Equal(t, guildID, card.GuildID)
	require.Equal(t, room.Target.Name, card.Target)
	require.Equal(t, "公會備註", card.Note)
	require.Equal(t, "玩家GRHOST", card.Leader["name"])
	require.EqualValues(t, 100, card.Leader["job_class_id"])
	require.Nil(t, card.Channel)
	require.Equal(t, 1, card.MemberCount)
	require.Len(t, card.Slots, 2)
	require.Equal(t, true, card.Slots[0]["occupied"])
	require.Equal(t, map[string]any{
		"id": room.Slots[1].ID.String(), "slot_order": float64(2), "occupied": false, "job_class_ids": []any{float64(100)},
		"min_level": float64(50), "max_level": float64(100), "is_required": false, "is_open": true, "note": "席位備註",
	}, card.Slots[1])
	require.NotContains(t, card.Slots[0], "member")
	require.NotContains(t, string(r.body), `"preview"`)
	require.NotContains(t, string(r.body), "隊伍密碼")
	require.NotContains(t, string(r.body), "member_id")

	s.clk.Advance(time.Minute)
	active, _ := s.createParty(t, owner, createBody(owner.characterID, raid, `"scope":"GUILD"`, guild, `"slots":[{}]`), http.StatusCreated)
	r = s.readPartyAs(t, host, path+"&limit=1", http.StatusOK)
	var first struct {
		Items []partyBody `json:"items"`
		Next  *string     `json:"next_cursor"`
	}
	r.decode(t, &first)
	require.Len(t, first.Items, 1)
	require.Equal(t, active.ID, first.Items[0].ID)
	require.Equal(t, "ACTIVE", first.Items[0].Status)
	require.NotNil(t, first.Next)
	r = s.readPartyAs(t, host, path+"&limit=1&cursor="+*first.Next, http.StatusOK)
	r.decode(t, &first)
	require.Len(t, first.Items, 1)
	require.Equal(t, room.ID, first.Items[0].ID)
	require.Nil(t, first.Next)
}
