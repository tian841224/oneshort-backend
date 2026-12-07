//go:build integration

// 用途：從登入入口驗證訪客通知、觸發角色與聊天在合併後完整保留。

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	catalogdata "github.com/tian841224/oneshort-backend/db/catalog"
	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type guestMergeFixture struct {
	source        principal.Principal
	key           uuid.UUID
	ack           json.RawMessage
	notifications string
	chat          string
	outbox        int
}

func seedGuestMergeMessaging(t *testing.T, c *app.Container, guestToken string, observer principal.Principal) guestMergeFixture {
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
	fixture := guestMergeFixture{source: source, key: key, ack: ack}
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_array(id,type,data,read_at,created_at) ORDER BY id)::text FROM messaging.notifications`).Scan(&fixture.notifications))
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT jsonb_build_array(id,client_msg_id,body,created_at)::text FROM messaging.chat_messages WHERE client_msg_id=$1`, key).Scan(&fixture.chat))
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&fixture.outbox))
	return fixture
}

func assertGuestMergeMessaging(t *testing.T, c *app.Container, fixture guestMergeFixture, target principal.Principal) {
	t.Helper()
	ctx := t.Context()
	var notifications, chat string
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_array(id,type,data,read_at,created_at) ORDER BY id)::text FROM messaging.notifications`).Scan(&notifications))
	require.JSONEq(t, fixture.notifications, notifications)
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT jsonb_build_array(id,client_msg_id,body,created_at)::text FROM messaging.chat_messages WHERE client_msg_id=$1`, fixture.key).Scan(&chat))
	require.JSONEq(t, fixture.chat, chat)
	var actors, owned int
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT count(*) FROM messaging.notifications WHERE actor_character_id=$1`, target.CharacterID).Scan(&actors))
	require.Equal(t, 2, actors)
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT count(*) FROM messaging.notifications WHERE account_id=$1 AND read_at IS NOT NULL`, target.AccountID).Scan(&owned))
	require.Equal(t, 1, owned)
	var sender uuid.UUID
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT sender_character_id FROM messaging.chat_messages WHERE client_msg_id=$1`, fixture.key).Scan(&sender))
	require.Equal(t, target.CharacterID, sender)
	input, err := json.Marshal(map[string]string{"room": "lobby", "client_msg_id": fixture.key.String(), "body": "  訪客原文  "})
	require.NoError(t, err)
	ack, err := c.Messaging.ClientOps()[0].Handle(ctx, target, input)
	require.NoError(t, err)
	require.JSONEq(t, string(fixture.ack), string(ack))
	var outbox int
	require.NoError(t, c.Pool.QueryRow(ctx, `SELECT count(*) FROM platform.outbox_events`).Scan(&outbox))
	require.Equal(t, fixture.outbox, outbox)
}

func guestMergeDiscordLogin(t *testing.T, s identityServer, dc *discord.Fake, token, subject string) (result, string) {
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

func newGuestMergeDiscordServer(t *testing.T) (*app.Container, identityServer, *discord.Fake) {
	t.Helper()
	dc := discord.NewFake(frontend + "/auth/discord/callback")
	c := newContainerWithDiscord(t, dc)
	seed, err := catalogdata.Load()
	require.NoError(t, err)
	_, err = c.Catalog.SeedCatalog(t.Context(), seed)
	require.NoError(t, err)
	handler, _, err := c.HTTPHandler()
	require.NoError(t, err)
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return c, identityServer{srv: srv, pool: c.Pool}, dc
}

func TestGuestMergeDiscordPreservesMessaging(t *testing.T) {
	for _, mode := range []string{"active", "none", "deleted"} {
		t.Run(mode, func(t *testing.T) {
			c, s, dc := newGuestMergeDiscordServer(t)
			subject := uuid.Must(uuid.NewV7()).String()
			registered, token := guestMergeDiscordLogin(t, s, dc, "", subject)
			require.Equal(t, http.StatusOK, registered.status)
			if mode != "none" {
				created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token, `{"code":"DCMERGE","name":"Discord會員","job_class_id":100,"level":50}`)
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
			fixture := seedGuestMergeMessaging(t, c, guestToken, target)
			_, err = c.Messaging.UpdatePreferences(t.Context(), target, messaging.Preferences{})
			require.NoError(t, err)
			res, mergedToken := guestMergeDiscordLogin(t, s, dc, guestToken, subject)
			require.Equal(t, http.StatusOK, res.status, string(res.body))
			merged, err := c.Identity.Resolve(t.Context(), mergedToken)
			require.NoError(t, err)
			require.Equal(t, target.AccountID, merged.AccountID)
			if mode == "active" {
				require.NotEqual(t, fixture.source.CharacterID, merged.CharacterID)
			} else {
				require.Equal(t, fixture.source.CharacterID, merged.CharacterID)
			}
			assertGuestMergeMessaging(t, c, fixture, merged)
			prefs, err := c.Messaging.GetPreferences(t.Context(), merged)
			require.NoError(t, err)
			require.Equal(t, messaging.Preferences{}, prefs)
			c.Identity.ForgetSession(fixture.source.SessionID)
			old, err := c.Identity.Resolve(t.Context(), guestToken)
			require.NoError(t, err)
			require.True(t, old.IsAnonymous())
		})
	}
}

func TestGuestMergeRollback(t *testing.T) {
	for _, duringCommit := range []bool{false, true} {
		t.Run(map[bool]string{false: "搬移中途失敗", true: "提交失敗"}[duringCommit], func(t *testing.T) {
			c, srv := newRealtimeAppServer(t)
			s := identityServer{srv: srv, pool: c.Pool}
			registration, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"code":"ROLL26","pin":"1234","name":"會員","job_class_id":100,"level":50}`)
			require.Equal(t, http.StatusOK, registration.status)
			target, err := c.Identity.Resolve(t.Context(), cookies[0].Value)
			require.NoError(t, err)
			guestToken := s.guest(t)
			fixture := seedGuestMergeMessaging(t, c, guestToken, target)
			const function = `CREATE FUNCTION identity.reject_guest_merge() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION '測試合併失敗'; END $$`
			_, err = c.Pool.Exec(t.Context(), function)
			require.NoError(t, err)
			trigger := `CREATE TRIGGER reject_guest_merge BEFORE UPDATE ON messaging.chat_messages FOR EACH ROW EXECUTE FUNCTION identity.reject_guest_merge()`
			if duringCommit {
				trigger = `CREATE CONSTRAINT TRIGGER reject_guest_merge AFTER INSERT ON identity.sessions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION identity.reject_guest_merge()`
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
			assertGuestMergeMessaging(t, c, fixture, stillGuest)
			drop := `DROP TRIGGER reject_guest_merge ON messaging.chat_messages`
			if duringCommit {
				drop = `DROP TRIGGER reject_guest_merge ON identity.sessions`
			}
			_, err = c.Pool.Exec(t.Context(), drop)
			require.NoError(t, err)
			_, err = c.Pool.Exec(t.Context(), `DROP FUNCTION identity.reject_guest_merge()`)
			require.NoError(t, err)
			retry, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"ROLL26","pin":"1234"}`)
			require.Equal(t, http.StatusOK, retry.status, string(retry.body))
			assertGuestMergeMessaging(t, c, fixture, target)
		})
	}
}

func TestGuestMergeDiscordAdoptionRollback(t *testing.T) {
	c, s, dc := newGuestMergeDiscordServer(t)
	subject := uuid.Must(uuid.NewV7()).String()
	registered, token := guestMergeDiscordLogin(t, s, dc, "", subject)
	require.Equal(t, http.StatusOK, registered.status)
	target, err := c.Identity.Resolve(t.Context(), token)
	require.NoError(t, err)
	guestToken := s.guest(t)
	fixture := seedGuestMergeMessaging(t, c, guestToken, target)
	_, err = c.Pool.Exec(t.Context(), `CREATE FUNCTION identity.reject_guest_commit() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION '測試提交失敗'; END $$;
		CREATE CONSTRAINT TRIGGER reject_guest_commit AFTER INSERT ON identity.sessions DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION identity.reject_guest_commit()`)
	require.NoError(t, err)
	res, failedToken := guestMergeDiscordLogin(t, s, dc, guestToken, subject)
	require.Equal(t, http.StatusInternalServerError, res.status)
	require.Empty(t, failedToken)
	c.Identity.ForgetSession(fixture.source.SessionID)
	stillGuest, err := c.Identity.Resolve(t.Context(), guestToken)
	require.NoError(t, err)
	require.True(t, stillGuest.IsGuest())
	assertGuestMergeMessaging(t, c, fixture, stillGuest)
	var owner uuid.UUID
	require.NoError(t, c.Pool.QueryRow(t.Context(), `SELECT account_id FROM identity.characters WHERE id=$1`, fixture.source.CharacterID).Scan(&owner))
	require.Equal(t, fixture.source.AccountID, owner)
	_, err = c.Pool.Exec(t.Context(), `DROP TRIGGER reject_guest_commit ON identity.sessions; DROP FUNCTION identity.reject_guest_commit()`)
	require.NoError(t, err)
	retry, mergedToken := guestMergeDiscordLogin(t, s, dc, guestToken, subject)
	require.Equal(t, http.StatusOK, retry.status, string(retry.body))
	merged, err := c.Identity.Resolve(t.Context(), mergedToken)
	require.NoError(t, err)
	require.Equal(t, target.AccountID, merged.AccountID)
	assertGuestMergeMessaging(t, c, fixture, merged)
}

func TestGuestMergeQuickLoginPreservesMessaging(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv, pool: c.Pool}
	registration, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"code":"MERGE26","pin":"1234","name":"會員","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, registration.status)
	target, err := c.Identity.Resolve(t.Context(), cookies[0].Value)
	require.NoError(t, err)
	guestToken := s.guest(t)
	fixture := seedGuestMergeMessaging(t, c, guestToken, target)
	result, mergedCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"MERGE26","pin":"1234"}`)
	require.Equal(t, http.StatusOK, result.status, string(result.body))
	merged, err := c.Identity.Resolve(t.Context(), mergedCookies[0].Value)
	require.NoError(t, err)
	assertGuestMergeMessaging(t, c, fixture, merged)
	c.Identity.ForgetSession(fixture.source.SessionID)
	old, err := c.Identity.Resolve(t.Context(), guestToken)
	require.NoError(t, err)
	require.True(t, old.IsAnonymous())
	list, _ := s.send(t, http.MethodGet, "/me/notifications", randomIP(), mergedCookies[0].Value, "")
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
	require.Len(t, view.Items, 2)
	for _, item := range view.Items {
		require.Equal(t, merged.CharacterID, item.Actor.ID)
		require.Equal(t, "會員", item.Actor.Name)
	}
}

func TestGuestMergeConcurrentLogins(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv, pool: c.Pool}
	codes := []string{"CONCA26", "CONCB26"}
	var observer principal.Principal
	for _, code := range codes {
		body, err := json.Marshal(map[string]any{"code": code, "pin": "1234", "name": "會員", "job_class_id": 100, "level": 50})
		require.NoError(t, err)
		res, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", string(body))
		require.Equal(t, http.StatusOK, res.status)
		observer, err = c.Identity.Resolve(t.Context(), cookies[0].Value)
		require.NoError(t, err)
	}
	guestToken := s.guest(t)
	fixture := seedGuestMergeMessaging(t, c, guestToken, observer)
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
			assertGuestMergeMessaging(t, c, fixture, winner)
		} else {
			testkit.RequireCode(t, err, "ACCESS_SESSION_REQUIRED")
		}
	}
	require.Equal(t, 1, succeeded)
}

func TestGuestMergeFailedPINAndUpgradeKeepMessaging(t *testing.T) {
	c, srv := newRealtimeAppServer(t)
	s := identityServer{srv: srv, pool: c.Pool}
	registered, cookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), "", `{"code":"NOOP26","pin":"1234","name":"會員","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, registered.status)
	observer, err := c.Identity.Resolve(t.Context(), cookies[0].Value)
	require.NoError(t, err)
	guestToken := s.guest(t)
	fixture := seedGuestMergeMessaging(t, c, guestToken, observer)
	failed, _ := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"NOOP26","pin":"9999"}`)
	require.Equal(t, http.StatusUnauthorized, failed.status)
	assertGuestMergeMessaging(t, c, fixture, fixture.source)
	upgraded, upgradedCookies := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guestToken, `{"code":"UPGR26","pin":"1234","name":"升級會員","job_class_id":100,"level":50}`)
	require.Equal(t, http.StatusOK, upgraded.status, string(upgraded.body))
	member, err := c.Identity.Resolve(t.Context(), upgradedCookies[0].Value)
	require.NoError(t, err)
	require.Equal(t, fixture.source.AccountID, member.AccountID)
	require.Equal(t, fixture.source.CharacterID, member.CharacterID)
	assertGuestMergeMessaging(t, c, fixture, member)
}
