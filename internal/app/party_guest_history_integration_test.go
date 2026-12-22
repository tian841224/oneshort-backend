//go:build integration

// 用途：驗證會員登入後僅保留自己的隊聊起點、通知和參與紀錄。

package app_test

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestPartyChat_LoginKeepsOnlyMemberAccess(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	subject := uuid.NewString()
	registered, token := guestDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, http.StatusOK, registered.status)
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token,
		`{"player_code":"TEST0068","name":"舊角色","job_class_id":100,"level":60}`)
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var ch struct{ ID uuid.UUID }
	created.decode(t, &ch)
	member := partyActor{token: token, characterID: ch.ID}

	leader := s.member(t, "CHATHEAD", 80)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
	room := realtime.PartyChatRoom(party.ID)
	sender := dialTestWS(t, s.srv, leader.token)
	require.Equal(t, "ack", sendChat(t, sender, room, uuid.NewString(), "最早入隊前").Op)
	s.apply(t, member, party.ID, "", 201)
	require.Equal(t, "ack", sendChat(t, sender, room, uuid.NewString(), "會員入隊後").Op)
	deleted, _ := s.send(t, http.MethodDelete, "/me/characters/"+ch.ID.String(), randomIP(), token, "")
	require.Equal(t, http.StatusNoContent, deleted.status)
	s.logoutBeforeGuest(t, member)

	guest := s.guestActor(t)
	s.apply(t, guest, party.ID, "", 201)
	require.Empty(t, s.partyMessages(t, guest, party.ID))
	guestWS := dialTestWS(t, s.srv, guest.token)
	require.Equal(t, "ack", sendChat(t, guestWS, room, uuid.NewString(), "訪客入隊後").Op)
	res, after := guestDiscordLogin(t, s, dc, guest.token, subject)
	requireGuestExit(t, res, true, 0)
	member.token = after
	p, err := s.container.Identity.Resolve(t.Context(), after)
	require.NoError(t, err)
	require.Equal(t, uuid.Nil, p.CharacterID)
	original := s.partyMessages(t, leader, party.ID)
	require.Len(t, original, 3)
	require.Equal(t, guest.characterID, original[2].Sender.ID)
	require.Equal(t, "阿明", original[2].Sender.Name)
	require.Equal(t, original[1:], s.partyMessages(t, member, party.ID))
	access, err := s.container.Party.Authorize(t.Context(), p, party.ID.String()+":chat")
	require.NoError(t, err)
	require.True(t, access.Allowed)
	require.Equal(t, original[0].MessageID, strconv.FormatInt(access.AfterID, 10))
	require.Equal(t, "ack", subscribeRoom(t, dialTestWS(t, s.srv, after), room).Op)
	s.removePartyMember(t, party.ID, member, "me?character_id="+member.characterID.String(), 204)
	// 主動離隊後仍在房內，沿用會員的可見起點。沒有目前角色仍不可發言。
	require.Equal(t, original[1:], s.partyMessages(t, member, party.ID))
	viewer := dialTestWS(t, s.srv, after)
	require.Equal(t, "ack", subscribeRoom(t, viewer, room).Op)
	require.Equal(t, "IDENTITY_CURRENT_CHARACTER_REQUIRED", sendChat(t, viewer, room, uuid.NewString(), "未選角色").Code)
	s.leaveVisit(t, member, party.ID, http.StatusNoContent)
	access, err = s.container.Party.Authorize(t.Context(), p, party.ID.String()+":chat")
	require.NoError(t, err)
	require.False(t, access.Allowed)
	require.Equal(t, "ACCESS_FORBIDDEN", subscribeRoom(t, dialTestWS(t, s.srv, after), room).Code)
	history, _ := s.send(t, http.MethodGet, "/parties/"+party.ID.String()+"/messages", randomIP(), after, "")
	require.Equal(t, http.StatusNotFound, history.status)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, history).Code)
}

func TestPartyHistory_LoginWhileSettingsCancelApplications(t *testing.T) {
	for _, method := range []string{"quick", "discord", "banned-upgrade"} {
		t.Run(method, func(t *testing.T) {
			s, dc := newIdentityServerWithDiscord(t)
			leader := s.member(t, "MERGESET", 80)
			guest := s.guestActor(t)
			party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), 201)
			s.apply(t, guest, party.ID, "", 201)
			s.removePartyMember(t, party.ID, guest, "me?all=true", 204)
			s.patchParty(t, leader, party.ID, `{"requires_approval":true}`, 200)
			owner := s.quickLoginMember(t, "MERGEHIS", 60)
			subject := s.bindDiscordSubject(t, owner)
			application, _ := s.apply(t, owner, party.ID, "", 201)
			require.Equal(t, "PENDING", application.Status)
			s.logoutBeforeGuest(t, owner)
			pending, _ := s.apply(t, guest, party.ID, "", 201)
			require.Equal(t, "PENDING", pending.Status)

			var grant pendingDiscordUpgrade
			if method == "banned-upgrade" {
				grant = s.pendingUpgrade(t, dc, guest.token, "banned-during-settings")
				_, err := s.pool.Exec(t.Context(), `INSERT INTO identity.bans (id, provider, subject, created_at)
					VALUES ($1, 'DISCORD', 'banned-during-settings', $2)`, uuid.New(), s.clk.Now())
				require.NoError(t, err)
			}

			// 暫停在寫入通知之前。等登入交易開始等隊伍鎖，再確認兩份通知都能通過帳號外鍵檢查。
			ctx := t.Context()
			_, err := s.pool.Exec(ctx, `CREATE FUNCTION messaging.pause_cancellation() RETURNS trigger LANGUAGE plpgsql AS $$
				BEGIN
					PERFORM pg_advisory_xact_lock(63492);
					PERFORM set_config('lock_timeout','500ms',true);
					RETURN NEW;
				END $$;
				CREATE TRIGGER pause_cancellation BEFORE INSERT ON messaging.notifications
				FOR EACH ROW WHEN (NEW.type='party.application_auto_cancelled')
				EXECUTE FUNCTION messaging.pause_cancellation()`)
			require.NoError(t, err)
			tx, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(tx) }()
			var blocker int
			require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM pg_advisory_xact_lock(63492)`).Scan(&blocker))
			settings := make(chan result, 1)
			go func() {
				r, _ := s.send(t, http.MethodPatch, "/parties/"+party.ID.String(), randomIP(), leader.token, `{"requires_approval":false}`)
				settings <- r
			}()
			writer := s.waitForPartyQueryLock(t, blocker, "messaging.notifications")
			login := make(chan result, 1)
			go func() {
				var r result
				switch method {
				case "banned-upgrade":
					r, _ = s.confirmUpgrade(t, guest.token, grant, upgradeBody)
				case "discord":
					r, _ = guestDiscordLogin(t, s, dc, guest.token, subject)
				default:
					r, _ = s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"login","account_name":"MERGEHIS","pin":"1234"}`)
				}
				login <- r
			}()
			s.waitForPartyQueryLock(t, writer, "party.parties")
			require.NoError(t, tx.Commit(ctx))
			for operation, done := range map[string]chan result{"設定": settings, "登入": login} {
				select {
				case r := <-done:
					if operation == "登入" && method == "banned-upgrade" {
						require.Equal(t, http.StatusForbidden, r.status, string(r.body))
						require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, r).Code)
						continue
					}
					if operation == "登入" {
						requireGuestExit(t, r, false, 0)
					}
					if r.status != http.StatusOK {
						t.Errorf("%s失敗，HTTP %d，%s", operation, r.status, r.body)
					}
				case <-time.After(8 * time.Second):
					t.Fatal("等待編輯與登入完成逾時")
				}
			}
			require.Len(t, filter(s.notificationTypes(t, owner), "party.application_auto_cancelled"), 1)
			require.Len(t, filter(s.notificationTypes(t, guest), "party.application_auto_cancelled"), 1)
			for _, a := range []applicationBody{application, pending} {
				status, reason := s.applicationStatus(t, a.ID)
				require.Equal(t, "CANCELLED", status)
				require.NotNil(t, reason)
				require.Equal(t, "SETTINGS_CHANGED", *reason)
			}
			var n int
			require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM party.party_members
				WHERE party_id=$1 AND character_id=$2 AND left_at IS NOT NULL`, party.ID, guest.characterID).Scan(&n))
			require.Equal(t, 1, n)
		})
	}
}

func TestPartyHistory_BannedUpgradeWhileLeaderKicksGuest(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	ctx := t.Context()
	leader := s.member(t, "KICKBAN", 80)
	guest := s.guestActor(t)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), http.StatusCreated)
	s.apply(t, guest, party.ID, "", http.StatusCreated)
	var memberID uuid.UUID
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT id FROM party.party_members
		WHERE party_id=$1 AND character_id=$2 AND left_at IS NULL`, party.ID, guest.characterID).Scan(&memberID))
	grant := s.pendingUpgrade(t, dc, guest.token, "banned-before-kick")
	_, err := s.pool.Exec(ctx, `INSERT INTO identity.bans (id, provider, subject, created_at)
		VALUES ($1, 'DISCORD', 'banned-before-kick', $2)`, uuid.New(), s.clk.Now())
	require.NoError(t, err)
	// 隊長已鎖住隊伍。讓確認交易等候隊伍鎖後，才放行離隊通知對訪客角色的外鍵檢查。
	_, err = s.pool.Exec(ctx, `CREATE FUNCTION messaging.pause_departure() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN
			PERFORM pg_advisory_xact_lock(63493);
			PERFORM set_config('lock_timeout','500ms',true);
			RETURN NEW;
		END $$;
		CREATE TRIGGER pause_departure BEFORE INSERT ON messaging.notifications
		FOR EACH ROW WHEN (NEW.type='party.member_left')
		EXECUTE FUNCTION messaging.pause_departure()`)
	require.NoError(t, err)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM pg_advisory_xact_lock(63493)`).Scan(&blocker))
	kick := make(chan result, 1)
	go func() {
		path := "/parties/" + party.ID.String() + "/members/" + memberID.String()
		r, _ := s.send(t, http.MethodDelete, path, randomIP(), leader.token, "")
		kick <- r
	}()
	writer := s.waitForPartyQueryLock(t, blocker, "messaging.notifications")
	confirm := make(chan result, 1)
	go func() {
		r, _ := s.confirmUpgrade(t, guest.token, grant, upgradeBody)
		confirm <- r
	}()
	s.waitForPartyQueryLock(t, writer, "party.parties")
	require.NoError(t, tx.Commit(ctx))
	wait := func(done <-chan result) result {
		select {
		case r := <-done:
			return r
		case <-time.After(8 * time.Second):
			t.Fatal("等待移除隊員與拒絕升級完成逾時")
			return result{}
		}
	}
	kicked, denied := wait(kick), wait(confirm)
	require.Equal(t, http.StatusNoContent, kicked.status, string(kicked.body))
	require.Equal(t, http.StatusForbidden, denied.status, string(denied.body))
	require.Equal(t, "IDENTITY_ACCOUNT_BANNED", problem(t, denied).Code)
	require.Len(t, filter(s.notificationTypes(t, leader), "party.member_left"), 1)
	require.Len(t, filter(s.notificationTypes(t, guest), "party.member_kicked"), 1)
	require.Equal(t, 1, s.outboxCount(t, "party.member_left", party.ID))
}

func TestPartyHistory_LoginSessionExpiresWhileWaitingForAccount(t *testing.T) {
	for _, method := range []string{"quick", "discord", "register"} {
		t.Run(method, func(t *testing.T) {
			s, dc := newIdentityServerWithDiscord(t)
			owner := s.quickLoginMember(t, "HISTWAIT", 60)
			subject := s.bindDiscordSubject(t, owner)
			s.logoutBeforeGuest(t, owner)
			leader := s.member(t, "WAITHEAD", 80)
			party, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{}]`), 201)
			guest := s.guestActor(t)
			s.apply(t, guest, party.ID, "", 201)
			ws := dialTestWS(t, s.srv, guest.token)
			require.Equal(t, "ack", sendChat(t, ws, realtime.PartyChatRoom(party.ID), uuid.NewString(), "保留原作者").Op)
			s.removePartyMember(t, party.ID, guest, "me?all=true", 204)

			ctx := t.Context()
			p, err := s.container.Identity.Resolve(ctx, guest.token)
			require.NoError(t, err)
			_, err = s.pool.Exec(ctx, `UPDATE identity.sessions SET expires_at=$1 WHERE id=$2`, s.clk.Now().Add(time.Second), p.SessionID)
			require.NoError(t, err)
			tx, err := s.pool.Begin(ctx)
			require.NoError(t, err)
			defer func() { _ = testkit.Rollback(tx) }()
			var blocker int
			require.NoError(t, tx.QueryRow(ctx, `SELECT pg_backend_pid() FROM identity.accounts WHERE id=$1 FOR SHARE`, p.AccountID).Scan(&blocker))
			login := make(chan result, 1)
			go func() {
				var r result
				switch method {
				case "discord":
					r, _ = guestDiscordLogin(t, s, dc, guest.token, subject)
				case "register":
					r, _ = s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"register","player_code":"TEST0069","account_name":"WAITNEW","pin":"1234","name":"新會員","job_class_id":100,"level":60}`)
				default:
					r, _ = s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"login","account_name":"HISTWAIT","pin":"1234"}`)
				}
				login <- r
			}()
			s.waitForPartyQueryLock(t, blocker, "identity.accounts")
			s.clk.Advance(time.Second)
			require.NoError(t, tx.Commit(ctx))
			select {
			case r := <-login:
				require.Equal(t, http.StatusUnauthorized, r.status)
				require.Equal(t, "ACCESS_SESSION_REQUIRED", problem(t, r).Code)
			case <-time.After(8 * time.Second):
				t.Fatal("等待到期的登入回應逾時")
			}
			messages := s.partyMessages(t, leader, party.ID)
			require.Len(t, messages, 1)
			require.Equal(t, guest.characterID, messages[0].Sender.ID)
			var kept int
			require.NoError(t, s.pool.QueryRow(ctx, `SELECT count(*) FROM party.party_members AS m
				JOIN identity.characters AS c ON c.id=m.character_id
				JOIN identity.accounts AS a ON a.id=c.account_id
				WHERE m.party_id=$1 AND m.character_id=$2 AND m.left_at IS NOT NULL
				AND a.id=$3 AND a.kind='GUEST'`, party.ID, guest.characterID, p.AccountID).Scan(&kept))
			require.Equal(t, 1, kept)
		})
	}
}

func TestPartyHistory_LoginLeavesGuestNotificationsUntouched(t *testing.T) {
	s := newIdentityServer(t)
	member := s.quickLoginMember(t, "MOVEROW", 60)
	ctx := t.Context()
	target, err := s.container.Identity.Resolve(ctx, member.token)
	require.NoError(t, err)
	guest := s.guestActor(t)
	fixture := seedGuestMessaging(t, s.container, guest.token, target)
	tx, err := s.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	// 訪客通知仍在其他交易中，會員登入不需等待或改綁通知。
	tag, err := tx.Exec(ctx, `SELECT id FROM messaging.notifications
		WHERE account_id=$1 FOR UPDATE`, fixture.source.AccountID)
	require.NoError(t, err)
	require.EqualValues(t, 1, tag.RowsAffected())
	login := make(chan result, 1)
	go func() {
		r, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"login","account_name":"MOVEROW","pin":"1234"}`)
		login <- r
	}()
	select {
	case r := <-login:
		requireGuestExit(t, r, false, 0)
	case <-time.After(8 * time.Second):
		t.Fatal("登入等待了訪客通知的鎖")
	}
	require.NoError(t, tx.Commit(ctx))
	assertGuestMessaging(t, s.container, fixture, target)
}

func TestPartyHistory_GuestMembershipsStaySeparateAfterLogin(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "HISTHEAD", 80)
	member := s.quickLoginMember(t, "HISTOLD", 60)
	raid := s.firstRaidTargetID(t)
	party, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"slots":[{},{},{}]`), 201)
	first := s.clk.Now()
	s.apply(t, member, party.ID, "", 201)
	s.removePartyMember(t, party.ID, member, "me?all=true", 204)
	// 會員先離房，登入後不能繼承訪客在同一間房或其他房間的資格。
	require.Empty(t, s.partyMessages(t, member, party.ID))
	s.leaveVisit(t, member, party.ID, http.StatusNoContent)
	s.logoutBeforeGuest(t, member)
	s.clk.Advance(time.Minute)

	guest := s.guestActor(t)
	s.apply(t, s.member(t, "HISTNEXT", 60), party.ID, "", 201)
	s.apply(t, guest, party.ID, "", 201)
	s.removePartyMember(t, party.ID, guest, "me?all=true", 204)
	s.clk.Advance(time.Minute)
	another := s.member(t, "HISTSEC", 80)
	second, _ := s.createParty(t, another, createBody(another.characterID, raid, `"slots":[{},{}]`), 201)
	s.apply(t, guest, second.ID, "", 201)
	s.removePartyMember(t, second.ID, guest, "me?all=true", 204)
	require.Equal(t, 2, s.partyHistory(t, guest, "").Total)

	login, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"intent":"login","account_name":"HISTOLD","pin":"1234"}`)
	requireGuestExit(t, login, false, 0)
	member.token = cookies[0].Value
	page := s.partyHistory(t, member, "")
	require.Equal(t, 1, page.Total)
	require.Len(t, page.Items, 1)
	require.Equal(t, party.ID, page.Items[0].PartyID)
	require.True(t, page.Items[0].JoinedAt.Equal(first))
	require.Equal(t, 2, page.Items[0].MemberCount)
	var guestCounts []int16
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT array_agg(member_count_at_leave ORDER BY joined_at)
		FROM party.party_members WHERE character_id=$1 AND left_at IS NOT NULL`, guest.characterID).Scan(&guestCounts))
	require.Equal(t, []int16{3, 2}, guestCounts)
	for _, id := range []uuid.UUID{party.ID, second.ID} {
		s.requireChatDenied(t, member, id)
	}
}
