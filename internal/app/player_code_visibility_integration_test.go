//go:build integration

// 用途：驗證看得到角色名稱的回應都附上同一角色的玩家代碼，以及舊版寫入結果不會被重放。

package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/idempotency"
)

// characterCodes 收集回應中每個角色名稱對應的玩家代碼，null 以空字串表示。
func characterCodes(t *testing.T, body []byte) map[string]string {
	t.Helper()
	var root any
	require.NoError(t, json.Unmarshal(body, &root))
	out := map[string]string{}
	var walk func(any)
	walk = func(v any) {
		switch v := v.(type) {
		case []any:
			for _, item := range v {
				walk(item)
			}
		case map[string]any:
			if code, ok := v["player_code"]; ok {
				for _, key := range []string{"name", "display_name", "character_name"} {
					if name, ok := v[key].(string); ok {
						out[name], _ = code.(string)
					}
				}
			}
			for _, item := range v {
				walk(item)
			}
		}
	}
	walk(root)
	return out
}

func (s identityServer) memberWithCode(t *testing.T, label, code string) partyActor {
	t.Helper()
	actor := s.member(t, label, 80)
	_, err := s.pool.Exec(t.Context(), `UPDATE identity.characters SET player_code=$2 WHERE id=$1`, actor.characterID, code)
	require.NoError(t, err)
	return actor
}

func TestPlayerCodeVisibility_CharacterResponses(t *testing.T) {
	s := newDMServer(t)
	leader := s.memberWithCode(t, "PVLEAD", "LEAD0001")
	member := s.memberWithCode(t, "PVMEMB", "MEMB0002")
	applicant := s.memberWithCode(t, "PVAPPL", "APPL0003")
	guest := s.guestActor(t)
	const leaderName, memberName, applicantName = "玩家PVLEAD", "玩家PVMEMB", "玩家PVAPPL"
	require.Contains(t, string(s.membershipRequest(t, guest, http.MethodGet, "/me", "", http.StatusOK).body), `"player_code":null`)

	guild := s.membershipGuild(t, leader, `{"name":"代碼公會","join_mode":"OPEN"}`)
	s.joinGuildAs(t, member, guild, "{}", "JOINED")
	s.membershipRequest(t, leader, http.MethodPatch, guild, `{"join_mode":"APPROVAL"}`, http.StatusOK)
	s.joinGuildAs(t, applicant, guild, "{}", "PENDING")
	boss := s.raidTargetIDsByKind(t, "BOSS")[0]
	s.membershipRequest(t, leader, http.MethodPut, guild+"/boss-configs",
		fmt.Sprintf(`{"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"job_slots":[],"enabled":true}]}`, boss), http.StatusOK)
	preferences := s.membershipRequest(t, leader, http.MethodPut, guild+"/me/preferences",
		fmt.Sprintf(`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[20],"auto_schedule":true,"confirmed_this_week":true}]}`, leader.characterID, boss), http.StatusOK)
	require.Equal(t, map[string]string{leaderName: "LEAD0001"}, characterCodes(t, preferences.body))

	party := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"slots":[{},{},{}]`)
	accepted, _ := s.apply(t, member, party.ID, "", http.StatusCreated)
	s.review(t, leader, party.ID, accepted.ID, "accept", http.StatusOK)
	s.apply(t, applicant, party.ID, "", http.StatusCreated)
	dmCall(t, s, leader, http.MethodPost, "", fmt.Sprintf(`{"character_id":%q}`, member.characterID), http.StatusOK)

	partyPath := "/parties/" + party.ID.String()
	for _, tc := range []struct {
		path string
		want map[string]string
	}{
		{guild, map[string]string{leaderName: "LEAD0001"}},
		{guild + "/members", map[string]string{leaderName: "LEAD0001", memberName: "MEMB0002"}},
		{guild + "/join-requests", map[string]string{applicantName: "APPL0003"}},
		{guild + "/me/preferences", map[string]string{leaderName: "LEAD0001"}},
		{guild + "/match-candidates", map[string]string{leaderName: "LEAD0001"}},
		{partyPath, map[string]string{leaderName: "LEAD0001", memberName: "MEMB0002"}},
		{partyPath + "/applications", map[string]string{applicantName: "APPL0003"}},
		{"/parties?mine=true", map[string]string{leaderName: "LEAD0001"}},
		{"/me/direct-rooms", map[string]string{memberName: "MEMB0002"}},
	} {
		t.Run(tc.path, func(t *testing.T) {
			r := s.membershipRequest(t, leader, http.MethodGet, tc.path, "", http.StatusOK)
			require.Equal(t, tc.want, characterCodes(t, r.body), string(r.body))
			require.NotContains(t, string(r.body), "account_name")
		})
	}
}

func TestIdempotencyAPI_RejectsResponseWithLoginCode(t *testing.T) {
	s := newDMServer(t)
	leader := s.member(t, "OLDRPL", 80)
	peer := s.member(t, "OLDPEER", 80)
	account := s.membershipAccount(t, leader)
	guild := s.membershipGuild(t, leader, `{"name":"重放公會","join_mode":"OPEN"}`)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	partyPath := "/parties/" + party.ID.String()
	character := leader.characterID.String()

	for _, tc := range []struct{ method, path, oldVersion string }{
		{http.MethodPost, "/me/characters", " player-code-v1"},
		{http.MethodPatch, "/me/characters/" + character, " player-code-v1"},
		{http.MethodPatch, "/me/session", " player-code-v1"},
		{http.MethodPost, "/guilds", " icon-v1"},
		{http.MethodPatch, guild, " icon-v1"},
		{http.MethodPut, guild + "/me/preferences", ""},
		{http.MethodPost, "/parties", ""},
		{http.MethodPatch, partyPath, ""},
		{http.MethodPut, partyPath, ""},
		{http.MethodPost, partyPath + "/slots", ""},
		{http.MethodPatch, partyPath + "/slots/" + party.Slots[1].ID.String(), ""},
		{http.MethodPost, "/me/direct-rooms", ""},
		{http.MethodPatch, "/me/notifications/" + uuid.NewString(), ""},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			key := uuid.New()
			body := fmt.Sprintf(`{"character_id":%q}`, peer.characterID)
			hash := idempotency.HashRequest(tc.method+tc.oldVersion, "/api/v3"+tc.path, []byte(body))
			_, err := s.pool.Exec(t.Context(), `INSERT INTO platform.idempotency_keys
				(account_id,idempotency_key,request_hash,created_at,response_status,response_content_type,response_body,completed_at)
				VALUES ($1,$2,$3,$4,200,'application/json','{"code":"HERO01"}',$4)`, account, key, hash, s.clk.Now())
			require.NoError(t, err)
			r := sendIdem(t, s, tc.method, tc.path, leader.token, key.String(), body)
			require.Equal(t, http.StatusConflict, r.status, string(r.body))
			require.Equal(t, apperr.CodeIdempotencyKeyMismatch, problem(t, r).Code)
			require.Empty(t, r.header.Get("Idempotent-Replayed"))
		})
	}
}
