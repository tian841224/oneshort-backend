//go:build integration

// 用途：從 HTTP 驗證關團名單、空位篩選、檢視資格與個人歷史的保留期限。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestPartyClosedRead_RosterAndRetention(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "CLSLEAD", 80)
	left := s.member(t, "CLSLEFT", 60)
	kicked := s.member(t, "CLSKICK", 60)
	player := s.member(t, "CLSPLAY", 60)
	alt := s.leaveAlt(t, player, "CLSALT")
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"requires_password":true`, `"password":"僅隊長可見"`, `"channel":"789"`,
		`"slots":[{},{"job_class_ids":[100],"max_level":100},{},{"job_class_ids":[100],"min_level":120},{"job_class_ids":[100],"max_level":100}]`), http.StatusCreated)
	path := "/parties/" + room.ID.String()

	// 同一格在同一時間先後有人離隊、被踢與補位，只有最後一位留到關團。
	const password = `,"password":"僅隊長可見"`
	s.apply(t, left, room.ID, password, http.StatusCreated)
	s.removePartyMember(t, room.ID, left, "me?all=true", http.StatusNoContent)
	s.apply(t, kicked, room.ID, password, http.StatusCreated)
	member := s.partyDetail(t, leader, room.ID).Slots[1].Member
	require.NotNil(t, member)
	s.removePartyMember(t, room.ID, leader, member.MemberID.String(), http.StatusNoContent)
	s.apply(t, player, room.ID, password, http.StatusCreated)
	s.apply(t, alt, room.ID, password, http.StatusCreated)
	s.editSlot(t, leader, http.MethodPatch, path+"/slots/"+room.Slots[2].ID.String(), `{"placeholder_label":"預留"}`, http.StatusOK)

	type card struct {
		ID          uuid.UUID `json:"id"`
		Status      string    `json:"status"`
		MemberCount int       `json:"member_count"`
		SlotCount   int       `json:"slot_count"`
		Channel     *string   `json:"channel"`
		Leader      struct {
			ID   uuid.UUID `json:"id"`
			Name string    `json:"name"`
		} `json:"leader"`
	}
	mine := func(t *testing.T, who partyActor, filter string) []card {
		t.Helper()
		r, _ := s.send(t, http.MethodGet, "/parties?mine=true"+filter, randomIP(), who.token, "")
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		require.Contains(t, r.header.Get("Content-Type"), "application/json")
		require.NotContains(t, string(r.body), "僅隊長可見")
		var page struct {
			Items []card `json:"items"`
		}
		r.decode(t, &page)
		require.NotNil(t, page.Items)
		return page.Items
	}
	before := s.partyDetail(t, leader, room.ID)
	require.Len(t, before.Slots, 5)
	require.NotNil(t, before.Slots[1].Member)
	require.Equal(t, player.characterID, before.Slots[1].Member.Character.ID)
	require.NotNil(t, before.Slots[2].Member)
	require.Equal(t, "預留", *before.Slots[2].Member.PlaceholderLabel)
	require.Nil(t, before.Slots[3].Member)
	require.NotNil(t, before.Slots[4].Member)
	require.Equal(t, alt.characterID, before.Slots[4].Member.Character.ID)
	require.True(t, before.Viewer.IsManager)
	require.Equal(t, "僅隊長可見", *before.Password)
	require.Equal(t, "789", *before.Channel)
	active := mine(t, player, "")
	require.Len(t, active, 1)
	require.Equal(t, 4, active[0].MemberCount)
	require.Empty(t, mine(t, player, "&level=60"))

	// 不同主機的時鐘有誤差，交接前的隊長可能帶有較晚的加入時間。
	s.clk.Advance(time.Microsecond)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO party.party_members
		(id,party_id,character_id,role,exclusive,joined_at,left_at,leave_reason)
		VALUES (gen_random_uuid(),$1,$2,'LEADER',false,$3,$3,'MERGE_CONFLICT')`, room.ID, left.characterID, s.clk.Now())
	require.NoError(t, err)
	s.disbandParty(t, leader, room.ID, http.StatusNoContent)
	renamed, _ := s.send(t, http.MethodPatch, "/me/characters/"+leader.characterID.String(), randomIP(), leader.token, `{"name":"更名後的隊長"}`)
	require.Equal(t, http.StatusOK, renamed.status, string(renamed.body))

	notFound := func(t *testing.T, who partyActor, target string) {
		t.Helper()
		r, _ := s.send(t, http.MethodGet, target, randomIP(), who.token, "")
		require.Equal(t, http.StatusNotFound, r.status, string(r.body))
		require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	}
	t.Run("only participants at close", func(t *testing.T) {
		notFound(t, partyActor{}, path)
		for _, who := range []partyActor{left, kicked, s.member(t, "CLSOTHER", 80)} {
			notFound(t, who, path)
			require.Empty(t, mine(t, who, ""))
		}
		public, _ := s.send(t, http.MethodGet, "/parties", randomIP(), "", "")
		require.Equal(t, http.StatusOK, public.status)
		require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(public.body))
		require.Empty(t, mine(t, leader, "&time_scope=now"))
	})

	s.clk.Advance(72*time.Hour - time.Microsecond)
	t.Run("read only detail", func(t *testing.T) {
		for _, who := range []partyActor{leader, player} {
			notFound(t, who, path+"/messages")
			r, _ := s.send(t, http.MethodGet, path, randomIP(), who.token, "")
			require.Equal(t, http.StatusOK, r.status, string(r.body))
			require.Contains(t, r.header.Get("Content-Type"), "application/json")
			var detail partyBody
			r.decode(t, &detail)
			require.Equal(t, "CLOSED", detail.Status)
			require.Zero(t, detail.Viewer)
			require.Nil(t, detail.Password)
			require.Nil(t, detail.Channel)
			require.Equal(t, before.Slots, detail.Slots)
			require.Contains(t, string(r.body), "更名後的隊長")
		}
	})
	t.Run("card includes placeholders", func(t *testing.T) {
		cards := mine(t, player, "&status=CLOSED")
		require.Len(t, cards, 1)
		require.Equal(t, room.ID, cards[0].ID)
		require.Equal(t, "CLOSED", cards[0].Status)
		require.Equal(t, leader.characterID, cards[0].Leader.ID)
		require.Equal(t, "更名後的隊長", cards[0].Leader.Name)
		require.Equal(t, 4, cards[0].MemberCount)
		require.Equal(t, 5, cards[0].SlotCount)
		require.Nil(t, cards[0].Channel)
	})
	t.Run("filters use the final vacant slot", func(t *testing.T) {
		require.Empty(t, mine(t, leader, "&level=60"))
		require.Empty(t, mine(t, leader, "&job_class_id=0"))
		require.Len(t, mine(t, leader, "&level=120&job_class_id=100"), 1)
	})

	s.clk.Advance(time.Microsecond)
	notFound(t, player, path)
	require.Empty(t, mine(t, player, ""))
	s.clk.Advance(27*24*time.Hour - time.Microsecond)
	history := s.partyHistory(t, player, "")
	require.Len(t, history.Items, 1)
	require.Equal(t, room.ID, history.Items[0].PartyID)
	require.Equal(t, 4, history.Items[0].MemberCount)
	s.clk.Advance(time.Microsecond)
	require.Empty(t, s.partyHistory(t, player, "").Items)
}
