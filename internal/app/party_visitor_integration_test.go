//go:build integration

// 用途：透過 HTTP 驗證快速隊伍進房資格、重送、活動時間和被踢上限。

package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func (s identityServer) enterQuick(t *testing.T, a partyActor, id uuid.UUID, password string, want int) result {
	t.Helper()
	body := fmt.Sprintf(`{"character_id":%q,"password":%q}`, a.characterID, password)
	r, _ := s.send(t, http.MethodPut, "/parties/"+id.String()+"/visitors/me", randomIP(), a.token, body)
	require.Equal(t, want, r.status, string(r.body))
	if want == http.StatusNoContent {
		require.Empty(t, r.body)
	}
	return r
}

func TestPartyVisitor_OpenRoomChannel(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VCHLDR", 80)
	player := s.member(t, "VCHPLR", 60)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"channel":"125"`, `"show_channel_on_card":false`), 201)
	s.enterQuick(t, player, room.ID, "", 204)
	check := func(viewer partyActor, visiting, show bool) {
		t.Helper()
		r, _ := s.send(t, http.MethodGet, "/parties", randomIP(), viewer.token, "")
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var page struct {
			Items []partyBody `json:"items"`
		}
		r.decode(t, &page)
		require.Len(t, page.Items, 1)
		card := page.Items[0]
		require.Equal(t, room.ID, card.ID)
		if show {
			require.NotNil(t, card.Channel)
			require.Equal(t, "125", *card.Channel)
		} else {
			require.Nil(t, card.Channel)
		}
		detail := s.partyDetail(t, viewer, room.ID)
		require.Equal(t, visiting, detail.Viewer.IsVisitor)
		require.False(t, detail.Viewer.IsMember)
		require.NotNil(t, detail.Channel)
		require.Equal(t, "125", *detail.Channel)
	}
	check(partyActor{}, false, false)
	check(player, true, false)
	s.patchParty(t, leader, room.ID, `{"show_channel_on_card":true}`, 200)
	check(partyActor{}, false, true)
	check(player, true, true)
}

func TestPartyVisitor_Entry(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "VRLDR", 80)
	player := s.member(t, "VRPLR", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"kind":"QUICK"`, `"channel":"125"`, `"slots":[{}]`), 201)
	require.Equal(t, "ACTIVE", party.Status)
	other, _ := s.createParty(t, player, createBody(player.characterID, raid), 201)
	require.Equal(t, "PARTY_JOIN_METHOD_INVALID", problem(t, s.enterQuick(t, player, other.ID, "", 409)).Code)
	require.Equal(t, "125", *s.partyDetail(t, partyActor{}, party.ID).Channel)
	path := "/parties/" + party.ID.String() + "/visitors/me"
	r, _ := s.send(t, http.MethodPut, path, randomIP(), "", `{}`)
	require.Equal(t, 401, r.status)
	for _, body := range []string{`{}`, `{"character_id":"bad"}`, fmt.Sprintf(`{"character_id":%q,"password":%q}`, player.characterID, strings.Repeat("字", 21))} {
		r, _ = s.send(t, http.MethodPut, path, randomIP(), player.token, body)
		require.Equal(t, 400, r.status, string(r.body))
	}
	s.enterQuick(t, partyActor{token: player.token, characterID: leader.characterID}, party.ID, "", 404)
	s.enterQuick(t, player, uuid.New(), "", 404)
	s.enterQuick(t, leader, party.ID, "", 204)

	// 額滿及已參加別團都不妨礙看房。併發進房不能延長隊伍生命週期或多佔一席。
	var before, after time.Time
	const activity = `SELECT last_activity_at FROM party.parties WHERE id=$1`
	require.NoError(t, s.pool.QueryRow(t.Context(), activity, party.ID).Scan(&before))
	s.clk.Advance(time.Minute)
	var wg sync.WaitGroup
	statuses := make([]int, 4)
	body := fmt.Sprintf(`{"character_id":%q}`, player.characterID)
	for i := range statuses {
		wg.Go(func() {
			resp, _ := s.send(t, http.MethodPut, path, randomIP(), player.token, body)
			statuses[i] = resp.status
		})
	}
	wg.Wait()
	require.Equal(t, []int{204, 204, 204, 204}, statuses)
	first := s.clk.Now()
	s.clk.Advance(time.Hour)
	s.enterQuick(t, player, party.ID, "", 204)
	var entered time.Time
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT entered_at FROM party.party_visitors
		WHERE party_id=$1 AND character_id=$2`, party.ID, player.characterID).Scan(&entered))
	require.True(t, first.Equal(entered), "重送保留第一次進房時間")
	var count int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_visitors WHERE party_id=$1`, party.ID).Scan(&count))
	require.Equal(t, 1, count)
	require.NoError(t, s.pool.QueryRow(t.Context(), activity, party.ID).Scan(&after))
	require.Equal(t, before, after)
	require.Equal(t, party, s.partyDetail(t, leader, party.ID))
	require.Zero(t, s.outboxCount(t, "party.updated", party.ID))
	require.Empty(t, s.notificationTypes(t, leader))
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status='HIDDEN',hidden_reason='MANUAL' WHERE id=$1`, party.ID)
	require.NoError(t, err)
	s.enterQuick(t, player, party.ID, "", 404)
	_, err = s.pool.Exec(t.Context(), `UPDATE party.parties SET status='CLOSED',hidden_reason=NULL,close_reason='LEADER_CLOSED',closed_at=$2 WHERE id=$1`, party.ID, s.clk.Now())
	require.NoError(t, err)
	s.enterQuick(t, player, party.ID, "", 404)
}

func TestPartyVisitor_PasswordChecksShareLimit(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "VRPASS", 80)
	player := s.member(t, "VRLIMIT", 60)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"kind":"QUICK"`, `"requires_password":true`, `"password":"room"`), 201)
	for range 6 {
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, s.enterQuick(t, player, party.ID, "", 403)).Code)
	}
	for range 5 {
		require.Equal(t, "PARTY_PASSWORD_INCORRECT", problem(t, s.enterQuick(t, player, party.ID, "other", 403)).Code)
	}
	r, _ := s.send(t, http.MethodPost, "/parties/"+party.ID.String()+"/password-checks", randomIP(), player.token, `{"password":"room"}`)
	require.Equal(t, 429, r.status, string(r.body))
	require.NotEmpty(t, s.enterQuick(t, player, party.ID, "room", 429).header.Get("Retry-After"))
	var count int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_visitors WHERE party_id=$1`, party.ID).Scan(&count))
	require.Zero(t, count)
}
