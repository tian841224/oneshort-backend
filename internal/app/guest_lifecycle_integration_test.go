//go:build integration

// 用途：驗證訪客登入、登出、過期及註冊時的申請、通知與聊天歸屬，以及登入失敗的回滾。
package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"net/url"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestGuestEnd_LobbyMessageRetention(t *testing.T) {
	for _, method := range []string{"logout", "login"} {
		t.Run(method, func(t *testing.T) {
			s := newIdentityServer(t)
			ctx := t.Context()
			member := s.quickLoginMember(t, "OLDUSER", 70)
			observer, err := s.container.Identity.Resolve(ctx, member.token)
			require.NoError(t, err)
			token := s.guest(t)
			fixture := seedGuestMessaging(t, s.container, token, observer)
			if method == "logout" {
				r, _ := s.send(t, http.MethodPost, "/auth/logout", randomIP(), token, "")
				require.Equal(t, http.StatusNoContent, r.status)
			} else {
				r, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), token, `{"code":"OLDUSER","pin":"1234"}`)
				require.Equal(t, http.StatusOK, r.status, string(r.body))
			}
			s.clk.Advance(24*time.Hour - time.Microsecond)
			purged, err := s.container.Identity.PurgeExpiredGuests(ctx)
			require.NoError(t, err)
			require.Zero(t, purged)
			read := func() []events.ChatMessageCreated {
				t.Helper()
				r, _ := s.send(t, http.MethodGet, "/lobby/messages", randomIP(), "", "")
				require.Equal(t, http.StatusOK, r.status)
				var page struct{ Items []events.ChatMessageCreated }
				r.decode(t, &page)
				return page.Items
			}
			messages := read()
			require.Len(t, messages, 1)
			require.Equal(t, fixture.source.CharacterID, messages[0].Sender.ID)
			require.Equal(t, "阿明", messages[0].Sender.Name)
			require.Equal(t, "  訪客原文  ", messages[0].Body)
			s.clk.Advance(time.Microsecond)
			require.Empty(t, read())
			purged, err = s.container.Identity.PurgeExpiredGuests(ctx)
			require.NoError(t, err)
			require.Equal(t, 1, purged)
		})
	}
}

func TestGuestEnd_AlreadyExpiredWithPendingApplication(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "OLDEXP", 60)
	guest := s.guestActor(t)
	room := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"slots":[{},{}]`)
	app, _ := s.apply(t, guest, room.ID, "", 201)
	ctx := t.Context()
	p, err := s.container.Identity.Resolve(ctx, guest.token)
	require.NoError(t, err)
	stamp := s.clk.Now()
	_, err = s.pool.Exec(ctx, `UPDATE identity.sessions SET revoked_at=$2 WHERE account_id=$1`, p.AccountID, stamp)
	require.NoError(t, err)
	_, err = s.pool.Exec(ctx, `UPDATE identity.accounts SET guest_expired_at=$2 WHERE id=$1`, p.AccountID, stamp)
	require.NoError(t, err)
	s.clk.Advance(time.Minute)
	n, err := s.container.Identity.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Equal(t, 1, n)
	status, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "CANCELLED", status)
	require.NotNil(t, reason)
	require.Equal(t, "GUEST_EXPIRED", *reason)
	var original time.Time
	require.NoError(t, s.pool.QueryRow(ctx, `SELECT guest_expired_at FROM identity.accounts WHERE id=$1`, p.AccountID).Scan(&original))
	require.True(t, original.Equal(stamp))
	n, err = s.container.Identity.ExpireInactiveGuests(ctx)
	require.NoError(t, err)
	require.Zero(t, n)
}

func TestGuestEnd_RegistrationKeepsPendingApplication(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "STAYS", 60)
	guest := s.guestActor(t)
	room := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"slots":[{},{}]`)
	app, _ := s.apply(t, guest, room.ID, "", 201)
	r, cks := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"player_code":"TEST0027","code":"NEWREG","pin":"1234","name":"新會員","job_class_id":100,"level":60}`)
	require.Equal(t, 200, r.status, string(r.body))
	var body map[string]any
	r.decode(t, &body)
	require.Contains(t, body, "guest_ended")
	require.Nil(t, body["guest_ended"])
	require.NotContains(t, body, "guest_merge")
	current, err := s.container.Identity.Resolve(t.Context(), cks[0].Value)
	require.NoError(t, err)
	require.Equal(t, guest.characterID, current.CharacterID)
	status, reason := s.applicationStatus(t, app.ID)
	require.Equal(t, "PENDING", status)
	require.Nil(t, reason)
}

func TestGuestEnd_DevSwitchClearsPending(t *testing.T) {
	for _, target := range []string{"DEVNEW", "DEVOLD"} {
		t.Run(target, func(t *testing.T) {
			s := newIdentityServerForEnv(t, config.EnvLocal)
			leader := s.member(t, "DEVOLD", 60)
			guest := s.guestActor(t)
			room := s.approvalParty(t, leader, s.firstRaidTargetID(t), `"slots":[{},{}]`)
			app, _ := s.apply(t, guest, room.ID, "", http.StatusCreated)
			r, _ := s.send(t, http.MethodPost, "/dev/sessions", randomIP(), guest.token, `{"code":"`+target+`"}`)
			require.Equal(t, http.StatusOK, r.status, string(r.body))
			status, reason := s.applicationStatus(t, app.ID)
			require.Equal(t, "CANCELLED", status)
			require.NotNil(t, reason)
			require.Equal(t, "GUEST_EXPIRED", *reason)
		})
	}
}

type guestMessagingFixture struct {
	source        principal.Principal
	key           uuid.UUID
	ack           json.RawMessage
	notifications string
	chat          string
	outbox        int
}

func seedGuestMessaging(t *testing.T, c *app.Container, guestToken string, observer principal.Principal) guestMessagingFixture {
	t.Helper()
	ctx := t.Context()
	source, err := c.Identity.Resolve(ctx, guestToken)
	require.NoError(t, err)
	require.True(t, source.IsGuest())
	err = c.Tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		return c.Messaging.Notify(ctx, tx, []messaging.Notification{
			{AccountID: source.AccountID, Type: messaging.NotifyPartyClosed, Data: map[string]string{"reason": "EMPTY"}, ActorCharacterID: &source.CharacterID},
			{AccountID: observer.AccountID, Type: messaging.NotifyPartyMemberJoined, Data: map[string]string{"name": "原文"}, ActorCharacterID: &source.CharacterID},
		})
	})
	require.NoError(t, err)
	_, err = c.Messaging.MarkAllNotificationsRead(ctx, source)
	require.NoError(t, err)
	key := uuid.Must(uuid.NewV7())
	input, err := json.Marshal(map[string]string{"room": "lobby", "client_msg_id": key.String(), "body": "  訪客原文  "})
	require.NoError(t, err)
	ack, err := c.Messaging.ClientOps()[0].Handle(ctx, source, input)
	require.NoError(t, err)
	fixture := guestMessagingFixture{source: source, key: key, ack: ack}
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_array(id,type,account_id,actor_character_id,data,read_at,created_at) ORDER BY id)::text FROM messaging.notifications`).Scan(&fixture.notifications))
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT jsonb_build_array(id,client_msg_id,sender_character_id,body,created_at)::text FROM messaging.chat_messages WHERE client_msg_id=$1`, key).Scan(&fixture.chat))
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&fixture.outbox))
	return fixture
}

func assertGuestMessaging(t *testing.T, c *app.Container, fixture guestMessagingFixture, target principal.Principal) {
	t.Helper()
	ctx := t.Context()
	var notifications, chat string
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_array(id,type,account_id,actor_character_id,data,read_at,created_at) ORDER BY id)::text FROM messaging.notifications`).Scan(&notifications))
	require.JSONEq(t, fixture.notifications, notifications)
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT jsonb_build_array(id,client_msg_id,sender_character_id,body,created_at)::text FROM messaging.chat_messages WHERE client_msg_id=$1`, fixture.key).Scan(&chat))
	require.JSONEq(t, fixture.chat, chat)
	var actors, owned int
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT count(*) FROM messaging.notifications WHERE actor_character_id=$1`, fixture.source.CharacterID).Scan(&actors))
	require.Equal(t, 2, actors)
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT count(*) FROM messaging.notifications WHERE account_id=$1 AND read_at IS NOT NULL`, fixture.source.AccountID).Scan(&owned))
	require.Equal(t, 1, owned)
	var sender uuid.UUID
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT sender_character_id FROM messaging.chat_messages WHERE client_msg_id=$1`, fixture.key).Scan(&sender))
	require.Equal(t, fixture.source.CharacterID, sender)
	if target.AccountID == fixture.source.AccountID {
		input, err := json.Marshal(map[string]string{"room": "lobby", "client_msg_id": fixture.key.String(), "body": "  訪客原文  "})
		require.NoError(t, err)
		ack, err := c.Messaging.ClientOps()[0].Handle(ctx, target, input)
		require.NoError(t, err)
		require.JSONEq(t, string(fixture.ack), string(ack))
	}
	var outbox int
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&outbox))
	require.Equal(t, fixture.outbox, outbox)
}

func guestDiscordLogin(t *testing.T, s identityServer, dc *discord.Fake, token, subject string) (result, string) {
	t.Helper()
	cookies := []*http.Cookie{}
	if token != "" {
		cookies = append(cookies, &http.Cookie{Name: "oneshort_session", Value: token})
	}
	auth, oauthCookies := s.sendWithCookies(t, http.MethodGet, "/auth/discord/authorize?intent=login", randomIP(), cookies, "")
	require.Equal(t, http.StatusOK, auth.status, string(auth.body))
	var authBody struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	auth.decode(t, &authBody)
	u, err := url.Parse(authBody.AuthorizeURL)
	require.NoError(t, err)
	code := uuid.Must(uuid.NewV7()).String()
	dc.SetUser(code, discord.User{ID: subject})
	cookies = append(cookies, oauthCookies...)
	res, loginCookies := s.sendWithCookies(t, http.MethodGet, "/auth/discord/callback?"+url.Values{"code": {code}, "state": {u.Query().Get("state")}}.Encode(), randomIP(), cookies, "")
	if res.status != http.StatusOK {
		return res, ""
	}
	ck := findCookie(loginCookies, "oneshort_session")
	require.NotNil(t, ck)
	return res, ck.Value
}

func TestGuestEnd_DiscordPreservesMessaging(t *testing.T) {
	for _, mode := range []string{"active", "none", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			s, dc := newIdentityServerWithDiscord(t)
			c := s.container
			subject := uuid.Must(uuid.NewV7()).String()
			registered, token := guestDiscordLogin(t, s, dc, "", subject)
			require.Equal(t, http.StatusOK, registered.status)
			if mode != "none" {
				created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token, `{"player_code":"TEST0028","code":"DCMERGE","name":"Discord會員","job_class_id":100,"level":50}`)
				require.Equal(t, http.StatusCreated, created.status, string(created.body))
				var character struct{ ID uuid.UUID }
				created.decode(t, &character)
				if mode == "deleted" {
					deleted, _ := s.send(t, http.MethodDelete, "/me/characters/"+character.ID.String(), randomIP(), token, "")
					require.Equal(t, http.StatusNoContent, deleted.status)
				}
			}
			target, err := c.Identity.Resolve(t.Context(), token)
			require.NoError(t, err)
			guestToken := s.guest(t)
			fixture := seedGuestMessaging(t, c, guestToken, target)
			disableLegacyNotifications(t, c.Pool, target.AccountID, c.Clock.Now())
			res, memberToken := guestDiscordLogin(t, s, dc, guestToken, subject)
			require.Equal(t, http.StatusOK, res.status, string(res.body))
			requireGuestExit(t, res, false, 0)
			current, err := c.Identity.Resolve(t.Context(), memberToken)
			require.NoError(t, err)
			require.Equal(t, target.AccountID, current.AccountID)
			if mode == "active" {
				require.NotEqual(t, fixture.source.CharacterID, current.CharacterID)
			} else {
				require.Equal(t, uuid.Nil, current.CharacterID)
			}
			assertGuestMessaging(t, c, fixture, current)
			s.requireGuildCount(t, 1, `SELECT count(*) FROM messaging.notification_preferences
				WHERE account_id=$1 AND NOT party_invites AND NOT application_status AND NOT discord_dm AND NOT marketing`, current.AccountID)
			require.NoError(t, c.Tx.Run(t.Context(), func(ctx context.Context, tx db.Tx) error {
				return c.Messaging.Notify(ctx, tx, []messaging.Notification{
					{AccountID: current.AccountID, Type: messaging.NotifyPartyApplicationRejected},
				})
			}))
			unread, err := c.Messaging.CountUnreadNotifications(t.Context(), current)
			require.NoError(t, err)
			require.Equal(t, int64(2), unread)
			c.Identity.ForgetSession(fixture.source.SessionID)
			old, err := c.Identity.Resolve(t.Context(), guestToken)
			require.NoError(t, err)
			require.True(t, old.IsAnonymous())
		})
	}
}

func TestGuestEnd_Rollback(t *testing.T) {
	for _, duringCommit := range []bool{false, true} {
		t.Run(map[bool]string{false: "過期中途失敗", true: "提交失敗"}[duringCommit], func(t *testing.T) {
			c, srv := newRealtimeAppServer(t)
			s := identityServer{srv: srv, pool: c.Pool}
			registration, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"player_code":"TEST0029","code":"ROLL26","pin":"1234","name":"會員","job_class_id":100,"level":50}`)
			require.Equal(t, http.StatusOK, registration.status)
			target, err := c.Identity.Resolve(t.Context(), cookies[0].Value)
			require.NoError(t, err)
			guestToken := s.guest(t)
			fixture := seedGuestMessaging(t, c, guestToken, target)
			const function = `CREATE FUNCTION identity.reject_guest_end() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION '測試過期失敗'; END $$`
			_, err = c.Pool.Exec(t.Context(), function)
			require.NoError(t, err)
			trigger := `CREATE TRIGGER reject_guest_end BEFORE UPDATE OF guest_expired_at ON identity.accounts FOR EACH ROW EXECUTE FUNCTION identity.reject_guest_end()`
			if duringCommit {
				trigger = `CREATE CONSTRAINT TRIGGER reject_guest_end AFTER INSERT ON identity.sessions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION identity.reject_guest_end()`
			}
			_, err = c.Pool.Exec(t.Context(), trigger)
			require.NoError(t, err)
			res, loginCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"ROLL26","pin":"1234"}`)
			require.Equal(t, http.StatusInternalServerError, res.status, string(res.body))
			require.Empty(t, loginCookies)
			c.Identity.ForgetSession(fixture.source.SessionID)
			stillGuest, err := c.Identity.Resolve(t.Context(), guestToken)
			require.NoError(t, err)
			require.True(t, stillGuest.IsGuest())
			assertGuestMessaging(t, c, fixture, stillGuest)
			drop := `DROP TRIGGER reject_guest_end ON identity.accounts`
			if duringCommit {
				drop = `DROP TRIGGER reject_guest_end ON identity.sessions`
			}
			_, err = c.Pool.Exec(t.Context(), drop)
			require.NoError(t, err)
			_, err = c.Pool.Exec(t.Context(), `DROP FUNCTION identity.reject_guest_end()`)
			require.NoError(t, err)
			retry, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"ROLL26","pin":"1234"}`)
			require.Equal(t, http.StatusOK, retry.status, string(retry.body))
			assertGuestMessaging(t, c, fixture, target)
		})
	}
}

func TestGuestEnd_DiscordRollback(t *testing.T) {
	s, dc := newIdentityServerWithDiscord(t)
	c := s.container
	subject := uuid.Must(uuid.NewV7()).String()
	registered, token := guestDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, http.StatusOK, registered.status)
	target, err := c.Identity.Resolve(t.Context(), token)
	require.NoError(t, err)
	guestToken := s.guest(t)
	fixture := seedGuestMessaging(t, c, guestToken, target)
	_, err = c.Pool.Exec(t.Context(), `CREATE FUNCTION identity.reject_guest_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION '測試提交失敗'; END $$;
		CREATE CONSTRAINT TRIGGER reject_guest_commit AFTER INSERT ON identity.sessions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION identity.reject_guest_commit()`)
	require.NoError(t, err)
	res, failedToken := guestDiscordLogin(t, s, dc, guestToken, subject)
	require.Equal(t, http.StatusInternalServerError, res.status)
	require.Empty(t, failedToken)
	c.Identity.ForgetSession(fixture.source.SessionID)
	stillGuest, err := c.Identity.Resolve(t.Context(), guestToken)
	require.NoError(t, err)
	require.True(t, stillGuest.IsGuest())
	assertGuestMessaging(t, c, fixture, stillGuest)
	var owner uuid.UUID
	require.NoError(t, c.Pool.QueryRow(t.Context(), `SELECT account_id FROM identity.characters WHERE id=$1`, fixture.source.CharacterID).Scan(&owner))
	require.Equal(t, fixture.source.AccountID, owner)
	_, err = c.Pool.Exec(t.Context(), `DROP TRIGGER reject_guest_commit ON identity.sessions; DROP FUNCTION identity.reject_guest_commit()`)
	require.NoError(t, err)
	retry, memberToken := guestDiscordLogin(t, s, dc, guestToken, subject)
	require.Equal(t, http.StatusOK, retry.status, string(retry.body))
	current, err := c.Identity.Resolve(t.Context(), memberToken)
	require.NoError(t, err)
	require.Equal(t, target.AccountID, current.AccountID)
	assertGuestMessaging(t, c, fixture, current)
}

func TestGuestEnd_QuickLoginPreservesMessaging(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv, pool: c.Pool}
	registration, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"player_code":"TEST0030","code":"MERGE26","pin":"1234","name":"會員","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, registration.status)
	target, err := c.Identity.Resolve(t.Context(), cookies[0].Value)
	require.NoError(t, err)
	guestToken := s.guest(t)
	fixture := seedGuestMessaging(t, c, guestToken, target)
	result, memberCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"MERGE26","pin":"1234"}`)
	requireGuestExit(t, result, false, 0)
	current, err := c.Identity.Resolve(t.Context(), memberCookies[0].Value)
	require.NoError(t, err)
	assertGuestMessaging(t, c, fixture, current)
	c.Identity.ForgetSession(fixture.source.SessionID)
	old, err := c.Identity.Resolve(t.Context(), guestToken)
	require.NoError(t, err)
	require.True(t, old.IsAnonymous())
	list, _ := s.send(t, http.MethodGet, "/me/notifications", randomIP(), memberCookies[0].Value, "")
	require.Equal(t, http.StatusOK, list.status)
	var view struct {
		Items []struct {
			Actor struct {
				ID   uuid.UUID
				Name string
			}
		}
	}
	list.decode(t, &view)
	require.Len(t, view.Items, 1)
	for _, item := range view.Items {
		require.Equal(t, fixture.source.CharacterID, item.Actor.ID)
		require.Equal(t, "阿明", item.Actor.Name)
	}
}

func TestGuestEnd_ConcurrentLogins(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv, pool: c.Pool}
	codes := []string{"CONCA26", "CONCB26"}
	var observer principal.Principal
	for _, code := range codes {
		body, err := json.Marshal(map[string]any{"code": code, "player_code": uuid.NewString()[:8], "pin": "1234", "name": "會員", "job_class_id": 100, "level": 50})
		require.NoError(t, err)
		res, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", string(body))
		require.Equal(t, http.StatusOK, res.status)
		observer, err = c.Identity.Resolve(t.Context(), cookies[0].Value)
		require.NoError(t, err)
	}
	guestToken := s.guest(t)
	fixture := seedGuestMessaging(t, c, guestToken, observer)
	results := make([]identity.QuickLoginResult, 2)
	ips := []netip.Addr{netip.MustParseAddr(randomIP()), netip.MustParseAddr(randomIP())}
	errs := testkit.RunConcurrently(2, func(i int) error {
		var err error
		results[i], err = c.Identity.QuickLogin(t.Context(), fixture.source, identity.QuickLoginInput{Code: codes[i], PIN: "1234", IP: ips[i]})
		return err
	})
	succeeded := 0
	for i, err := range errs {
		if err == nil {
			succeeded++
			winner, resolveErr := c.Identity.Resolve(t.Context(), results[i].Token)
			require.NoError(t, resolveErr)
			assertGuestMessaging(t, c, fixture, winner)
		} else {
			testkit.RequireCode(t, err, "ACCESS_SESSION_REQUIRED")
		}
	}
	require.Equal(t, 1, succeeded)
}

func TestGuestEnd_FailedPINAndUpgradeKeepMessaging(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv, pool: c.Pool}
	registered, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"player_code":"TEST0031","code":"NOOP26","pin":"1234","name":"會員","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, registered.status)
	observer, err := c.Identity.Resolve(t.Context(), cookies[0].Value)
	require.NoError(t, err)
	guestToken := s.guest(t)
	fixture := seedGuestMessaging(t, c, guestToken, observer)
	failed, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"NOOP26","pin":"9999"}`)
	require.Equal(t, http.StatusUnauthorized, failed.status)
	assertGuestMessaging(t, c, fixture, fixture.source)
	upgraded, upgradedCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"player_code":"TEST0032","code":"UPGR26","pin":"1234","name":"升級會員","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, upgraded.status, string(upgraded.body))
	member, err := c.Identity.Resolve(t.Context(), upgradedCookies[0].Value)
	require.NoError(t, err)
	require.Equal(t, fixture.source.AccountID, member.AccountID)
	require.Equal(t, fixture.source.CharacterID, member.CharacterID)
	assertGuestMessaging(t, c, fixture, member)
}
