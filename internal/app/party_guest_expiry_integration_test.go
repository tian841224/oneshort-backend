//go:build integration

// 用途：從過期排程、登出與登入驗證訪客交接、申請與快速房資格的處理。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
)

func TestPartyGuestExpiry_ApprovedMemberSucceedsLeader(t *testing.T) {
	for _, method := range []string{"過期排程", "登出"} {
		t.Run(method, func(t *testing.T) {
			s := newIdentityServer(t)
			guest := s.guestActor(t)
			player := s.member(t, "NEXTLEAD", 70)
			room := s.approvalParty(t, guest, s.firstRaidTargetID(t))
			application, _ := s.apply(t, player, room.ID, "", 201)
			require.Equal(t, "PENDING", application.Status)
			accepted, _ := s.review(t, guest, room.ID, application.ID, "accept", 200)
			require.Equal(t, "ACCEPTED", accepted.Status)
			before := s.partyDetail(t, player, room.ID)
			require.False(t, before.Viewer.IsManager)
			require.Equal(t, "ACTIVE", before.Status)
			notes := s.notificationTypes(t, player)
			ctx := t.Context()
			if method == "過期排程" {
				s.clk.Advance(30*time.Minute - time.Microsecond)
				n, err := s.container.Identity.ExpireInactiveGuests(ctx)
				require.NoError(t, err)
				require.Zero(t, n)
				s.clk.Advance(time.Microsecond)
				n, err = s.container.Identity.ExpireInactiveGuests(ctx)
				require.NoError(t, err)
				require.Equal(t, 1, n)
			} else {
				s.logoutBeforeGuest(t, guest)
				s.logoutBeforeGuest(t, guest)
			}
			n, err := s.container.Identity.ExpireInactiveGuests(ctx)
			require.NoError(t, err)
			require.Zero(t, n)
			after := s.partyDetail(t, player, room.ID)
			require.True(t, after.Viewer.IsManager)
			require.Equal(t, "RECRUITING", after.Status)
			require.Equal(t, before.Revision+1, after.Revision)
			require.Nil(t, after.Slots[0].Member)
			require.NotNil(t, after.Slots[1].Member)
			require.Equal(t, before.Slots[1].Member.MemberID, after.Slots[1].Member.MemberID)
			require.Equal(t, "LEADER", after.Slots[1].Member.Role)
			require.Equal(t, notes, s.notificationTypes(t, player))
			require.Equal(t, 1, s.outboxCount(t, "party.member_left", room.ID))
			require.Zero(t, s.outboxCount(t, "party.closed", room.ID))
			require.Equal(t, 1, s.partyRevocations(t, room.ID, guest))
			require.Zero(t, s.partyRevocations(t, room.ID, player))
			s.disbandParty(t, player, room.ID, 204)
			s.clk.Advance(72 * time.Hour)
			n, err = s.container.Identity.PurgeExpiredGuests(ctx)
			require.NoError(t, err)
			require.Zero(t, n)
			s.clk.Advance(2 * time.Hour)
			n, err = s.container.Identity.PurgeExpiredGuests(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, n)
		})
	}
}

func TestPartyGuestExpiry_HiddenPartyMissingLeader(t *testing.T) {
	for _, tc := range []struct {
		method  string
		handoff bool
		reason  string
	}{
		{"登出", true, "GUEST_EXPIRED"},
		{"登入會員", false, "PARTY_CLOSED"},
		{"過期排程", true, "GUEST_EXPIRED"},
	} {
		t.Run(tc.method, func(t *testing.T) {
			s := newIdentityServer(t)
			ctx := t.Context()
			lead, guest := s.guestActor(t), s.guestActor(t)
			player := s.quickLoginMember(t, "NEXTREAL", 70)
			room, _ := s.createParty(t, lead, createBody(lead.characterID, s.firstRaidTargetID(t),
				`"kind":"QUICK"`, `"slots":[{},{},{},{},{}]`), 201)
			s.editSlot(t, lead, http.MethodPatch, "/parties/"+room.ID.String()+"/slots/"+room.Slots[1].ID.String(),
				`{"placeholder_label":"保留"}`, 200)
			s.visitorCaseJoin(t, guest, room.ID, "", 204)
			if tc.handoff {
				s.visitorCaseJoin(t, player, room.ID, "", 204)
				s.visitorCaseJoin(t, s.member(t, "NEXTLAST", 80), room.ID, "", 204)
			}
			s.patchParty(t, lead, room.ID, `{"hidden":true}`, 200)
			// 模擬刪除訪客帳號時，外鍵連帶刪掉隊長席位。
			deleted, err := s.pool.Exec(ctx, `DELETE FROM identity.accounts
				WHERE kind='GUEST' AND id=(SELECT account_id FROM identity.characters WHERE id=$1)`, lead.characterID)
			require.NoError(t, err)
			require.EqualValues(t, 1, deleted.RowsAffected())
			s.checkLifecycle(t, room.ID, "HIDDEN", "MANUAL", "", time.Time{})
			notes := s.notificationTypes(t, guest)
			changes := s.outboxCount(t, "parties.changed", room.ID)
			switch tc.method {
			case "登出":
				s.logoutBeforeGuest(t, guest)
			case "登入會員":
				r, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"login","account_name":"NEXTREAL","pin":"1234"}`)
				requireGuestExit(t, r, true, 0)
			case "過期排程":
				s.clk.Advance(30 * time.Minute)
				n, err := s.container.Identity.ExpireInactiveGuests(ctx)
				require.NoError(t, err)
				require.Equal(t, 1, n)
			}
			var reason, role string
			require.NoError(t, s.pool.QueryRow(ctx, `SELECT leave_reason,role FROM party.party_members
				WHERE party_id=$1 AND character_id=$2 AND left_at IS NOT NULL`, room.ID, guest.characterID).Scan(&reason, &role))
			require.Equal(t, tc.reason, reason)
			require.Equal(t, "MEMBER", role)
			require.Equal(t, notes, s.notificationTypes(t, guest))
			require.Empty(t, s.notificationTypes(t, player))
			require.Equal(t, changes, s.outboxCount(t, "parties.changed", room.ID))
			require.Equal(t, 1, s.partyRevocations(t, room.ID, guest))
			require.Zero(t, s.partyRevocations(t, room.ID, player))
			if tc.handoff {
				s.checkLifecycle(t, room.ID, "HIDDEN", "MANUAL", "", time.Time{})
				after := s.partyDetail(t, player, room.ID)
				require.True(t, after.Viewer.IsManager)
				require.Nil(t, after.Slots[2].Member)
				require.Equal(t, "LEADER", after.Slots[3].Member.Role)
				require.Equal(t, "MEMBER", after.Slots[4].Member.Role)
				require.Equal(t, 1, s.outboxCount(t, "party.member_left", room.ID))
				require.Zero(t, s.outboxCount(t, "party.closed", room.ID))
				return
			}
			s.checkLifecycle(t, room.ID, "CLOSED", "", "", time.Time{})
			var closeReason string
			require.NoError(t, s.pool.QueryRow(ctx, `SELECT close_reason FROM party.parties WHERE id=$1`, room.ID).Scan(&closeReason))
			require.Equal(t, "LEADER_EXPIRED", closeReason)
			require.Equal(t, 1, s.outboxCount(t, "party.closed", room.ID))
			require.Zero(t, s.outboxCount(t, "party.member_left", room.ID))
		})
	}
}

func TestPartyGuestExpiry_EndsOnlyGuestApplicationsAndVisits(t *testing.T) {
	for _, method := range []string{"既有會員登入", "登出"} {
		t.Run(method, func(t *testing.T) {
			s := newIdentityServer(t)
			raid := s.firstRaidTargetID(t)
			member := s.quickLoginMember(t, "KEEPPEND", 60)
			first := s.approvalParty(t, s.member(t, "APPFIRST", 80), raid, `"slots":[{},{}]`)
			second := s.approvalParty(t, s.member(t, "APPNEXT", 80), raid, `"slots":[{},{}]`)
			original, _ := s.apply(t, member, first.ID, "", 201)
			require.Equal(t, "PENDING", original.Status)
			s.logoutBeforeGuest(t, member)
			guest := s.guestActor(t)
			one, _ := s.apply(t, guest, first.ID, "", 201)
			two, _ := s.apply(t, guest, second.ID, "", 201)
			require.Equal(t, "PENDING", one.Status)
			require.Equal(t, "PENDING", two.Status)
			host := s.member(t, "PWLEAD", 80)
			other := s.member(t, "PWOTHER", 60)
			quick, _ := s.createParty(t, host, createBody(host.characterID, raid,
				`"kind":"QUICK"`, `"slots":[{},{}]`, `"requires_password":true`, `"password":"pass"`), 201)
			path := "/parties/" + quick.ID.String()
			for _, viewer := range []partyActor{guest, other} {
				r, _ := s.send(t, http.MethodPost, path+"/password-checks", randomIP(), viewer.token, `{"password":"pass"}`)
				require.Equal(t, 204, r.status, string(r.body))
				s.enterQuick(t, viewer, quick.ID, "pass", 204)
			}
			if method == "既有會員登入" {
				r, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"login","account_name":"KEEPPEND","pin":"1234"}`)
				requireGuestExit(t, r, false, 2)
				detail, _ := s.send(t, http.MethodGet, path, randomIP(), cookies[0].Value, "")
				require.Equal(t, http.StatusForbidden, detail.status)
				require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, detail).Code)
			} else {
				s.logoutBeforeGuest(t, guest)
			}
			status, reason := s.applicationStatus(t, original.ID)
			require.Equal(t, "PENDING", status)
			require.Nil(t, reason)
			for _, app := range []applicationBody{one, two} {
				status, reason = s.applicationStatus(t, app.ID)
				require.Equal(t, "CANCELLED", status)
				require.NotNil(t, reason)
				require.Equal(t, "GUEST_EXPIRED", *reason)
			}
			require.Empty(t, s.notificationTypes(t, member))
			for _, actor := range []partyActor{guest, other} {
				var visit, grant, revoked bool
				require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT
					EXISTS(SELECT 1 FROM party.party_visitors v WHERE v.party_id=$1 AND v.character_id=c.id),
					EXISTS(SELECT 1 FROM party.party_password_grants g WHERE g.party_id=$1 AND g.account_id=c.account_id),
					EXISTS(SELECT 1 FROM platform.outbox_events e WHERE e.room='account:'||c.account_id::text
						AND e.type='subscription.revoked' AND (e.data->>'room'=$3 OR e.data->'rooms' @> to_jsonb($3::text)))
					FROM identity.characters c WHERE c.id=$2`, quick.ID, actor.characterID, "party:"+quick.ID.String()).Scan(&visit, &grant, &revoked))
				require.Equal(t, actor == other, visit)
				require.Equal(t, actor == other, grant)
				require.Equal(t, actor == guest, revoked)
			}
			require.True(t, s.partyDetail(t, other, quick.ID).Viewer.IsVisitor)
			s.visitorCaseJoin(t, other, quick.ID, "", 204)
		})
	}
}

func TestPartyGuestExpiry_DiscordRegistrationKeepsSeatAndVisit(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guestActor(t)
	raid := s.firstRaidTargetID(t)
	own, _ := s.createParty(t, guest, createBody(guest.characterID, raid), 201)
	host := s.member(t, "UPGHOST", 70)
	other, _ := s.createParty(t, host, createBody(host.characterID, raid,
		`"kind":"QUICK"`, `"slots":[{},{}]`, `"requires_password":true`, `"password":"room"`), 201)
	s.enterQuick(t, guest, other.ID, "room", 204)
	grant := s.pendingUpgrade(t, dc, guest.token, uuid.NewString())
	require.Equal(t, own, s.partyDetail(t, guest, own.ID))
	require.True(t, s.partyDetail(t, guest, other.ID).Viewer.IsVisitor)
	registered, cookies := s.confirmUpgrade(t, guest.token, grant, `{"name":"阿明","job_class_id":0,"level":1,"player_code":"SEAT01"}`)
	require.Equal(t, 200, registered.status, string(registered.body))
	session := findCookie(cookies, "oneshort_session")
	require.NotNil(t, session)
	token := session.Value
	var response map[string]any
	registered.decode(t, &response)
	require.NotContains(t, response, "guest_merge")
	require.Contains(t, response, "guest_ended")
	require.Nil(t, response["guest_ended"])
	after := partyActor{token: token, characterID: guest.characterID}
	require.Equal(t, own, s.partyDetail(t, after, own.ID))
	require.True(t, s.partyDetail(t, after, other.ID).Viewer.IsVisitor)
	s.enterQuick(t, after, other.ID, "", 204)
	require.Zero(t, s.partyRevocations(t, own.ID, guest))
	require.Zero(t, s.outboxCount(t, "party.closed", own.ID))
}

func TestPartyGuestExpiry_BannedDiscordEndsGuestDuringRegistration(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	guest := s.guestActor(t)
	player := s.member(t, "BANNEXT", 70)
	room := s.approvalParty(t, guest, s.firstRaidTargetID(t))
	application, _ := s.apply(t, player, room.ID, "", http.StatusCreated)
	s.review(t, guest, room.ID, application.ID, "accept", http.StatusOK)
	const subject = "196412345678900123"
	_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.bans (id, provider, subject, created_at)
		VALUES ($1, 'DISCORD', $2, $3)`, uuid.New(), subject, s.clk.Now())
	require.NoError(t, err)

	res, token := guestDiscordLogin(t, s, dc, guest.token, subject)
	require.Equal(t, http.StatusForbidden, res.status, string(res.body))
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, res).Code)
	require.Empty(t, token)
	require.Equal(t, "changed", res.header.Get("X-Oneshort-Session"))
	cookies := (&http.Response{Header: res.header}).Cookies()
	for _, name := range []string{httpx.SessionCookieName, upgradeCookie} {
		cookie := findCookie(cookies, name)
		require.NotNil(t, cookie)
		require.Empty(t, cookie.Value)
		require.Negative(t, cookie.MaxAge)
	}
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest.token, "")
	require.Equal(t, http.StatusUnauthorized, me.status)
	after := s.partyDetail(t, player, room.ID)
	require.True(t, after.Viewer.IsManager)
	require.Nil(t, after.Slots[0].Member)
	require.Equal(t, "RECRUITING", after.Status)
	n, err := s.container.Identity.ExpireInactiveGuests(t.Context())
	require.NoError(t, err)
	require.Zero(t, n)
	require.Equal(t, after.Revision, s.partyDetail(t, player, room.ID).Revision)
}
