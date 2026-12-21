//go:build integration

// 用途：透過 HTTP 驗證公會隊伍的入隊資格、管理權、操作人與事件收件範圍。

package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

type guildWriteFixture struct {
	identityServer
	guildID                        string
	party                          partyBody
	owner, leader, officer, member partyActor
}

func newGuildWriteFixture(t *testing.T, extra ...string) guildWriteFixture {
	t.Helper()
	s := newIdentityServer(t)
	f := guildWriteFixture{
		identityServer: s,
		owner:          s.member(t, "GWOWNER", 80),
		leader:         s.member(t, "GWLEAD", 80),
		officer:        s.member(t, "GWOFF", 80),
		member:         s.member(t, "GWMEM", 60),
	}
	path := s.membershipGuild(t, f.owner, `{"name":"隊伍測試","join_mode":"OPEN"}`)
	f.guildID = strings.TrimPrefix(path, "/guilds/")
	for _, actor := range []partyActor{f.leader, f.officer, f.member} {
		s.joinGuildAs(t, actor, path, "{}", "JOINED")
	}
	s.membershipRequest(t, f.owner, http.MethodPatch, path+"/members/"+s.membershipAccount(t, f.officer).String(),
		`{"role":"OFFICER"}`, http.StatusNoContent)
	fields := append([]string{`"requires_approval":true`, `"slots":[{},{}]`}, extra...)
	f.party = s.guildParty(t, path, f.leader, fields...)
	return f
}

func (f guildWriteFixture) requireListEvents(t *testing.T, want int) {
	t.Helper()
	var total, guild int
	require.NoError(t, f.pool.QueryRow(t.Context(), `
		SELECT count(*), count(*) FILTER (WHERE room=$2)
		FROM platform.outbox_events WHERE type='parties.changed' AND data->>'party_id'=$1`,
		f.party.ID.String(), "guild:"+f.guildID).Scan(&total, &guild))
	require.Equal(t, want, total)
	require.Equal(t, want, guild)
}

func (f guildWriteFixture) requireNotificationActor(t *testing.T, event string, actor *uuid.UUID) {
	t.Helper()
	var got *uuid.UUID
	require.NoError(t, f.pool.QueryRow(t.Context(), `
		SELECT n.actor_character_id FROM messaging.notifications n
		JOIN identity.characters c ON c.account_id = n.account_id
		WHERE n.type=$1 AND c.id=$2 AND n.data->>'party_id'=$3`,
		event, f.member.characterID, f.party.ID.String()).Scan(&got))
	require.Equal(t, actor, got)
}

func TestPartyGuildWrite_ReplayRequiresCurrentManagement(t *testing.T) {
	f := newGuildWriteFixture(t, `"channel":"8219"`)
	path := "/parties/" + f.party.ID.String()
	type request struct {
		name, method, path, key, body string
		status                        int
		original                      []byte
	}
	var requests []request
	write := func(name, method, suffix, body string, status int) {
		t.Helper()
		q := request{name: name, method: method, path: path + suffix, key: uuid.NewString(), body: body, status: status}
		r := sendIdem(t, f.identityServer, method, q.path, f.officer.token, q.key, body)
		require.Equal(t, status, r.status, "%s %s", name, r.body)
		require.Empty(t, r.header.Get("Idempotent-Replayed"))
		q.original = r.body
		requests = append(requests, q)
	}
	write("設定", http.MethodPatch, "", `{"hidden":true,"title":"封閉場次"}`, http.StatusOK)
	edit := editRoster(f.partyDetail(t, f.officer, f.party.ID))
	edit.Slots[1]["is_open"] = false
	write("整隊", http.MethodPut, "", edit.body(t), http.StatusOK)
	write("新增席位", http.MethodPost, "/slots", `{"note":"預留席位"}`, http.StatusCreated)
	write("編輯席位", http.MethodPatch, "/slots/"+f.party.Slots[1].ID.String(), `{"is_open":true}`, http.StatusOK)
	after := f.partyDetail(t, f.leader, f.party.ID)
	require.Equal(t, "HIDDEN", after.Status)
	require.Len(t, after.Slots, 3)
	check := func(role string, allowed bool) {
		t.Helper()
		for _, q := range requests {
			t.Run(role+"/"+q.name, func(t *testing.T) {
				r := sendIdem(t, f.identityServer, q.method, q.path, f.officer.token, q.key, q.body)
				if allowed {
					require.Equal(t, q.status, r.status)
					require.Equal(t, "true", r.header.Get("Idempotent-Replayed"))
					require.Equal(t, q.original, r.body)
					return
				}
				require.Equal(t, http.StatusNotFound, r.status)
				require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
				require.Empty(t, r.header.Get("Idempotent-Replayed"))
				for _, private := range []string{f.leader.characterID.String(), `"channel":"8219"`, "預留席位", f.party.Slots[1].ID.String()} {
					require.NotContains(t, string(r.body), private)
				}
			})
		}
		require.Equal(t, after, f.partyDetail(t, f.leader, f.party.ID))
	}
	check("幹部", true)
	members := "/guilds/" + f.guildID + "/members/"
	f.membershipRequest(t, f.owner, http.MethodPatch, members+f.membershipAccount(t, f.officer).String(), `{"role":"MEMBER"}`, http.StatusNoContent)
	check("降職", false)
	f.membershipRequest(t, f.officer, http.MethodDelete, members+"me", "", http.StatusNoContent)
	check("離會", false)
}

func TestPartyGuildWrite_ReviewAndKick(t *testing.T) {
	f := newGuildWriteFixture(t)
	id := f.party.ID
	app, _ := f.apply(t, f.member, id, "", http.StatusCreated)
	require.Equal(t, "PENDING", app.Status)
	_, denied := f.review(t, f.member, id, app.ID, "accept", http.StatusForbidden)
	require.Equal(t, "ACCESS_FORBIDDEN", problem(t, denied).Code)
	accepted, _ := f.review(t, f.officer, id, app.ID, "accept", http.StatusOK)
	require.Equal(t, "ACCEPTED", accepted.Status)
	var decidedBy, memberID uuid.UUID
	require.NoError(t, f.pool.QueryRow(t.Context(), `
		SELECT a.decided_by, m.id FROM party.party_applications a
		JOIN party.party_members m USING (party_id, character_id)
		WHERE a.id=$1 AND m.left_at IS NULL`, app.ID).Scan(&decidedBy, &memberID))
	require.Equal(t, f.officer.characterID, decidedBy)
	f.requireNotificationActor(t, "party.application_accepted", &f.officer.characterID)
	f.confirmParty(t, f.officer, id, http.StatusNotFound)
	f.confirmParty(t, f.member, id, http.StatusNoContent)
	f.removePartyMember(t, id, f.officer, f.party.Slots[0].Member.MemberID.String(), http.StatusConflict)
	f.removePartyMember(t, id, f.officer, memberID.String(), http.StatusNoContent)
	f.requireNotificationActor(t, "party.member_kicked", &f.officer.characterID)
	f.requireListEvents(t, 4)
	require.Equal(t, 1, f.partyRevocations(t, id, f.member))
}

func TestPartyGuildWrite_HiddenManagement(t *testing.T) {
	f := newGuildWriteFixture(t)
	id := f.party.ID
	path := "/parties/" + id.String() + "/slots"
	f.patchParty(t, f.member, id, `{"hidden":true}`, http.StatusForbidden)
	f.patchParty(t, f.owner, id, `{"hidden":true}`, http.StatusOK)
	f.editSlot(t, f.officer, http.MethodPost, path, `{"note":"預留"}`, http.StatusCreated)
	updated := f.partyDetail(t, f.leader, id)
	require.Equal(t, "HIDDEN", updated.Status)
	require.Len(t, updated.Slots, 3)
	open := path + "/" + updated.Slots[2].ID.String()
	f.editSlot(t, f.owner, http.MethodPatch, open, `{"note":"候補"}`, http.StatusOK)
	f.editSlot(t, f.officer, http.MethodDelete, open, "", http.StatusNoContent)
	edit := editRoster(f.partyDetail(t, f.leader, id))
	edit.Slots[1]["note"] = "保留空位"
	f.putRoster(t, f.officer, id, edit, http.StatusOK)
	f.patchParty(t, f.officer, id, `{"hidden":false}`, http.StatusOK)
	require.Equal(t, "保留空位", f.partyDetail(t, f.leader, id).Slots[1].Note)
	f.requireListEvents(t, 3)
}

func TestPartyGuildWrite_HiddenApplicationAccess(t *testing.T) {
	f := newGuildWriteFixture(t, `"slots":[{},{},{}]`)
	id := f.party.ID
	path := "/parties/" + id.String() + "/applications"
	applicant := f.identityServer.member(t, "GWHIDE", 60)
	f.joinGuildAs(t, applicant, "/guilds/"+f.guildID, "{}", "JOINED")
	seat, _ := f.apply(t, f.member, id, "", http.StatusCreated)
	f.review(t, f.officer, id, seat.ID, "accept", http.StatusOK)
	pending, _ := f.apply(t, applicant, id, "", http.StatusCreated)
	f.patchParty(t, f.owner, id, `{"hidden":true}`, http.StatusOK)
	f.patchParty(t, f.member, id, `{"hidden":false}`, http.StatusNotFound)
	f.disbandParty(t, f.member, id, http.StatusNotFound)
	for _, tc := range []struct {
		name   string
		actor  partyActor
		status int
		code   string
	}{
		{"只有待審資格", applicant, http.StatusNotFound, "PARTY_NOT_FOUND"},
		{"已在隊無管理權", f.member, http.StatusForbidden, "ACCESS_FORBIDDEN"},
	} {
		t.Run(tc.name+"/列表", func(t *testing.T) {
			r := f.readPartyAs(t, tc.actor, path, tc.status)
			require.Equal(t, tc.code, problem(t, r).Code)
		})
		t.Run(tc.name+"/審核", func(t *testing.T) {
			_, r := f.review(t, tc.actor, id, pending.ID, "reject", tc.status)
			require.Equal(t, tc.code, problem(t, r).Code)
		})
	}
	list := f.readPartyAs(t, f.officer, path, http.StatusOK)
	require.Contains(t, string(list.body), pending.ID.String())
	decision, _ := f.review(t, f.owner, id, pending.ID, "reject", http.StatusOK)
	require.Equal(t, "REJECTED", decision.Status)
}

func TestPartyGuildWrite_AdmissionRequiresMembershipAndPassword(t *testing.T) {
	f := newGuildWriteFixture(t, `"requires_approval":false`, `"requires_password":true`, `"password":"2468"`)
	id := f.party.ID
	path := "/parties/" + id.String()
	outsider := f.identityServer.member(t, "GWOTHER", 60)
	for _, actor := range []partyActor{outsider, f.guestActor(t)} {
		_, denied := f.apply(t, actor, id, "", http.StatusNotFound)
		require.Equal(t, "PARTY_NOT_FOUND", problem(t, denied).Code)
		f.enterQuick(t, actor, id, "", http.StatusNotFound)
		r, _ := f.send(t, http.MethodPost, path+"/password-checks", randomIP(), actor.token, `{"password":"2468"}`)
		require.Equal(t, http.StatusNotFound, r.status)
		require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	}
	r, _ := f.send(t, http.MethodPost, path+"/password-checks", randomIP(), f.member.token, `{"password":"2468"}`)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	for _, actor := range []partyActor{f.member, f.officer, f.owner} {
		_, denied := f.apply(t, actor, id, "", http.StatusForbidden)
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, denied).Code)
	}
	open := path + "/slots/" + f.party.Slots[1].ID.String()
	for _, manager := range []partyActor{f.officer, f.owner} {
		body := fmt.Sprintf(`{"character_id":%q}`, manager.characterID)
		denied := f.editSlot(t, manager, http.MethodPatch, open, body, http.StatusForbidden)
		require.Equal(t, "ACCESS_FORBIDDEN", problem(t, denied).Code)
	}
	app, _ := f.apply(t, f.member, id, `,"password":"2468"`, http.StatusCreated)
	require.Equal(t, "ACCEPTED", app.Status)
	f.removePartyMember(t, id, f.member, "me?character_id="+f.member.characterID.String(), http.StatusNoContent)
	alt := f.leaveAlt(t, f.leader, "GWALT")
	f.editSlot(t, f.leader, http.MethodPatch, open, fmt.Sprintf(`{"character_id":%q}`, alt.characterID), http.StatusOK)
	f.removePartyMember(t, id, f.leader, "me?character_id="+alt.characterID.String(), http.StatusNoContent)
	f.apply(t, alt, id, "", http.StatusCreated)
}

func TestPartyGuildWrite_OfficerKeepsOnlyStatusAfterLeaving(t *testing.T) {
	f := newGuildWriteFixture(t, `"requires_approval":false`)
	id := f.party.ID
	accepted, _ := f.apply(t, f.officer, id, "", http.StatusCreated)
	require.Equal(t, "ACCEPTED", accepted.Status)
	f.removePartyMember(t, id, f.officer, "me?all=true", http.StatusNoContent)
	var rooms []byte
	require.NoError(t, f.pool.QueryRow(t.Context(), `
		SELECT e.data->'rooms' FROM platform.outbox_events e
		JOIN identity.characters c ON e.room='account:' || c.account_id::text
		WHERE c.id=$1 AND e.type='subscription.revoked'`, f.officer.characterID).Scan(&rooms))
	require.JSONEq(t, `["party:`+id.String()+`:chat"]`, string(rooms))
	f.confirmParty(t, f.officer, id, http.StatusNotFound)
	f.patchParty(t, f.officer, id, `{"title":"繼續招募"}`, http.StatusOK)
}

func TestPartyGuildWrite_OfficerWithoutCurrentCharacter(t *testing.T) {
	f := newGuildWriteFixture(t)
	id := f.party.ID
	app, _ := f.apply(t, f.member, id, "", http.StatusCreated)
	_, err := f.pool.Exec(t.Context(), `
		UPDATE identity.sessions SET current_character_id=NULL
		WHERE account_id=(SELECT account_id FROM identity.characters WHERE id=$1)`, f.officer.characterID)
	require.NoError(t, err)
	f.review(t, f.officer, id, app.ID, "accept", http.StatusOK)
	f.requireNotificationActor(t, "party.application_accepted", nil)
	edit := editRoster(f.partyDetail(t, f.leader, id))
	edit.Slots[1]["member_id"] = nil
	f.putRoster(t, f.officer, id, edit, http.StatusOK)
	f.requireNotificationActor(t, "party.member_removed", nil)
}

func TestPartyGuildWrite_RechecksOfficerAndApplicant(t *testing.T) {
	f := newGuildWriteFixture(t)
	id := f.party.ID
	app, _ := f.apply(t, f.member, id, "", http.StatusCreated)
	path := fmt.Sprintf("/parties/%s/applications/%s", id, app.ID)
	send := func() result {
		r, _ := f.send(t, http.MethodPatch, path, randomIP(), f.officer.token, `{"action":"accept"}`)
		return r
	}
	demoted := f.raceOnAccountLock(t, f.officer, send, func() {
		_, err := f.pool.Exec(t.Context(), `
			UPDATE guild.guild_members SET role='MEMBER' WHERE guild_id=$1 AND role='OFFICER'`, f.guildID)
		require.NoError(t, err)
	})
	require.Equal(t, http.StatusForbidden, demoted.status, string(demoted.body))
	require.Equal(t, "ACCESS_FORBIDDEN", problem(t, demoted).Code)
	_, err := f.pool.Exec(t.Context(), `
		DELETE FROM guild.guild_members WHERE guild_id=$1 AND account_id=(
			SELECT account_id FROM identity.characters WHERE id=$2)`, f.guildID, f.member.characterID)
	require.NoError(t, err)
	_, denied := f.review(t, f.owner, id, app.ID, "accept", http.StatusNotFound)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, denied).Code)
	status, _ := f.applicationStatus(t, app.ID)
	require.Equal(t, "PENDING", status)
	require.Zero(t, f.outboxCount(t, "party.member_joined", id))
}

func TestPartyGuildWrite_OnlyActiveGuildCanManageOpenParty(t *testing.T) {
	f := newGuildWriteFixture(t, `"scheduled_at":"2099-01-01T00:00:00Z"`)
	id := f.party.ID
	path := "/parties/" + id.String()
	outsider := f.identityServer.member(t, "GWELSE", 80)
	f.membershipGuild(t, outsider, `{"name":"另一個公會","join_mode":"OPEN"}`)
	app, _ := f.apply(t, f.member, id, "", http.StatusCreated)
	edit := editRoster(f.party)
	edit.Slots[1]["note"] = "更新條件"
	checkReadOnly := func(t *testing.T, actor partyActor) {
		t.Helper()
		f.patchParty(t, actor, id, `{"title":"更改"}`, http.StatusNotFound)
		f.putRoster(t, actor, id, edit, http.StatusNotFound)
		f.editSlot(t, actor, http.MethodPost, path+"/slots", "{}", http.StatusNotFound)
		f.removePartyMember(t, id, actor, f.party.Slots[0].Member.MemberID.String(), http.StatusNotFound)
		f.review(t, actor, id, app.ID, "reject", http.StatusNotFound)
		f.confirmParty(t, actor, id, http.StatusNotFound)
		r, _ := f.send(t, http.MethodPost, path+"/members", randomIP(), actor.token,
			fmt.Sprintf(`{"character_id":%q}`, actor.characterID))
		require.Equal(t, http.StatusNotFound, r.status)
		require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)
	}
	checkReadOnly(t, outsider)
	require.Equal(t, f.party.Revision, f.partyDetail(t, f.leader, id).Revision)
	status, _ := f.applicationStatus(t, app.ID)
	require.Equal(t, "PENDING", status)
	f.patchParty(t, f.officer, id, `{"scheduled_at":null}`, http.StatusOK)
	f.patchParty(t, f.owner, id, `{"hidden":true}`, http.StatusOK)
	rejected, _ := f.review(t, f.officer, id, app.ID, "reject", http.StatusOK)
	require.Equal(t, "REJECTED", rejected.Status)
	f.requireNotificationActor(t, "party.application_rejected", &f.officer.characterID)
	f.disbandParty(t, f.leader, id, http.StatusNoContent)
	checkReadOnly(t, f.owner)
	status, _ = f.applicationStatus(t, app.ID)
	require.Equal(t, "REJECTED", status)
	f.requireListEvents(t, 4)
}
