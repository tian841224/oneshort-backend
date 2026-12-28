//go:build integration

// 用途：透過真實 WebSocket、登入工作階段及公開查詢比對角色名單與在線連線數。

package app_test

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

const onlineCharactersPath = "/stats/online-characters"

type onlineCharactersPage struct {
	Items []struct{ ID uuid.UUID }
	Next  *string `json:"next_cursor"`
}

func newPresenceServer(t *testing.T, c *app.Container) identityServer {
	t.Helper()
	h, _, err := c.HTTPHandler()
	require.NoError(t, err)
	return startIdentityServer(t, c, h)
}

func TestOnlineCharacters_MountedByDefault(t *testing.T) {
	c := newContainer(t)
	for _, env := range []config.Env{config.EnvLocal, config.EnvDemo, config.EnvProduction} {
		t.Run(string(env), func(t *testing.T) {
			c.Config.AppEnv = env
			h, _, err := c.HTTPHandler()
			require.NoError(t, err)
			srv := httptest.NewServer(h)
			t.Cleanup(srv.Close)
			hdr := origin(frontend)
			hdr.Set("X-Forwarded-For", randomIP())
			r := do(t, srv, http.MethodGet, app.APIPrefix+onlineCharactersPath, hdr)
			require.Equal(t, http.StatusOK, r.status, string(r.body))
			require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
		})
	}
}

func (s identityServer) onlineCharacters(t *testing.T, query string) result {
	t.Helper()
	res, _ := s.send(t, http.MethodGet, onlineCharactersPath+query, randomIP(), "", "")
	require.Equal(t, http.StatusOK, res.status, string(res.body))
	require.Equal(t, "no-store", res.header.Get("Cache-Control"))
	return res
}

func TestOnlineCharacters_AnonymousListAndIndependentLeases(t *testing.T) {
	s := newPresenceServer(t, newContainer(t))
	startGatewayAndOutbox(t, s.container, false)
	anonymous := dialTestWS(t, s.srv, "")
	const empty = `{"items":[],"next_cursor":null}`
	require.JSONEq(t, empty, string(s.onlineCharacters(t, "").body))

	member := s.member(t, "ONLINE1", 51)
	guest := s.guestActor(t)
	tab := dialTestWS(t, s.srv, member.token)
	otherTab := dialTestWS(t, s.srv, member.token)
	guestTab := dialTestWS(t, s.srv, guest.token)
	waitCount := func(want int64) {
		t.Helper()
		require.Eventually(t, func() bool {
			return getOnlineCountHTTP(t, s.srv, "") == want
		}, 3*time.Second, 20*time.Millisecond)
	}
	waitCount(4)
	wantMember := fmt.Sprintf(`{"items":[{"id":"%s","player_code":%q,"name":"玩家ONLINE1","job_class_id":100,"level":51}],"next_cursor":null}`, member.characterID, s.playerCode(t, member.characterID))
	wantGuest := fmt.Sprintf(`{"items":[{"id":"%s","player_code":null,"name":"阿明","job_class_id":0,"level":1}],"next_cursor":null}`, guest.characterID)
	require.JSONEq(t, wantMember, string(s.onlineCharacters(t, "?q=line&min_level=51&max_level=51&job_class_id=100").body))
	require.JSONEq(t, wantGuest, string(s.onlineCharacters(t, "?job_class_id=0").body))
	for _, q := range []string{"?q=%25", "?q=online1&max_level=50", "?min_level=52", "?q=online&job_class_id=0"} {
		require.JSONEq(t, empty, string(s.onlineCharacters(t, q).body), q)
	}
	var first, second onlineCharactersPage
	s.onlineCharacters(t, "?limit=1").decode(t, &first)
	require.Len(t, first.Items, 1)
	require.NotNil(t, first.Next)
	s.onlineCharacters(t, "?limit=1&cursor="+url.QueryEscape(*first.Next)).decode(t, &second)
	require.Len(t, second.Items, 1)
	require.Nil(t, second.Next)
	require.ElementsMatch(t, []uuid.UUID{member.characterID, guest.characterID}, []uuid.UUID{first.Items[0].ID, second.Items[0].ID})
	require.Less(t, first.Items[0].ID.String(), second.Items[0].ID.String())

	require.NoError(t, tab.Close(websocket.StatusNormalClosure, ""))
	waitCount(3)
	require.JSONEq(t, wantMember, string(s.onlineCharacters(t, "?job_class_id=100").body))
	require.NoError(t, otherTab.Close(websocket.StatusNormalClosure, ""))
	waitCount(2)
	require.JSONEq(t, wantGuest, string(s.onlineCharacters(t, "").body))
	require.NoError(t, guestTab.Close(websocket.StatusNormalClosure, ""))
	waitCount(1)
	require.JSONEq(t, empty, string(s.onlineCharacters(t, "").body))
	dialTestWS(t, s.srv, member.token)
	waitCount(2)
	require.JSONEq(t, wantMember, string(s.onlineCharacters(t, "").body))
	require.NoError(t, anonymous.Close(websocket.StatusNormalClosure, ""))
	waitCount(1)
	s.clk.Advance(2 * time.Minute)
	require.JSONEq(t, empty, string(s.onlineCharacters(t, "").body))
}

func TestOnlineCharacters_SearchByNameOrPlayerCode(t *testing.T) {
	s := newPresenceServer(t, newContainer(t))
	startGatewayAndOutbox(t, s.container, false)
	star := s.registerWithCharacter(t, testAccountName("SEARCH1"), `{"player_code":"AB123456","name":"星野凜","job_class_id":100,"level":50}`)
	ab := s.registerWithCharacter(t, testAccountName("SEARCH2"), `{"player_code":"CD777777","name":"阿Ab","job_class_id":100,"level":50}`)
	noCode := s.guestActor(t)
	_, err := s.pool.Exec(t.Context(), `UPDATE identity.characters SET name = '小莓果' WHERE id = $1`, noCode.characterID)
	require.NoError(t, err)
	for _, actor := range []partyActor{star, ab, noCode} {
		dialTestWS(t, s.srv, actor.token)
	}
	require.Eventually(t, func() bool {
		return getOnlineCountHTTP(t, s.srv, "") == 3
	}, 3*time.Second, 20*time.Millisecond)

	for _, tc := range []struct {
		q    string
		want []uuid.UUID
	}{
		{"AB123456", []uuid.UUID{star.characterID}},
		{"#ab123456", []uuid.UUID{star.characterID}},
		{"1234", []uuid.UUID{star.characterID}},
		{"ab", []uuid.UUID{star.characterID, ab.characterID}},
		{"#AB", []uuid.UUID{star.characterID}},
		{"莓", []uuid.UUID{noCode.characterID}},
	} {
		var out onlineCharactersPage
		s.onlineCharacters(t, "?q="+url.QueryEscape(tc.q)).decode(t, &out)
		got := make([]uuid.UUID, len(out.Items))
		for i, item := range out.Items {
			got[i] = item.ID
		}
		require.ElementsMatch(t, tc.want, got, tc.q)
	}
}

func TestOnlineCharacters_FilterBeforePagination(t *testing.T) {
	s := newPresenceServer(t, newContainer(t))
	startGatewayAndOutbox(t, s.container, false)
	wrongName := s.member(t, "OTHER1", 55)
	wrongLevel := s.member(t, "PAGE1", 49)
	wrongJob := s.member(t, "PAGE2", 55)
	s.membershipRequest(t, wrongJob, http.MethodPatch, "/me/characters/"+wrongJob.characterID.String(), `{"job_class_id":0}`, http.StatusOK)
	first := s.member(t, "PAGE3", 50)
	second := s.member(t, "PAGE4", 60)
	for _, excluded := range []partyActor{wrongName, wrongLevel, wrongJob} {
		require.Less(t, excluded.characterID.String(), first.characterID.String())
		dialTestWS(t, s.srv, excluded.token)
	}
	require.Less(t, first.characterID.String(), second.characterID.String())
	dialTestWS(t, s.srv, first.token)
	dialTestWS(t, s.srv, second.token)
	require.Eventually(t, func() bool {
		return getOnlineCountHTTP(t, s.srv, "") == 5
	}, 3*time.Second, 20*time.Millisecond)

	const query = "?q=page&job_class_id=100&min_level=50&max_level=60&limit=1"
	var page1, page2 onlineCharactersPage
	s.onlineCharacters(t, query).decode(t, &page1)
	require.Len(t, page1.Items, 1)
	require.Equal(t, first.characterID, page1.Items[0].ID)
	require.NotNil(t, page1.Next)
	s.onlineCharacters(t, query+"&cursor="+url.QueryEscape(*page1.Next)).decode(t, &page2)
	require.Len(t, page2.Items, 1)
	require.Equal(t, second.characterID, page2.Items[0].ID)
	require.Nil(t, page2.Next)
}

func TestOnlineCharacters_SessionChangesWithoutCountChange(t *testing.T) {
	s := newPresenceServer(t, newContainer(t))
	c := s.container
	member := s.member(t, "ONLINE2", 51)
	otherDevice := s.member(t, "ONLINE2", 51)
	conn := dialTestWS(t, s.srv, member.token)
	otherConn := dialTestWS(t, s.srv, otherDevice.token)
	startGatewayAndOutbox(t, c, false)
	readWSUntil(t, conn, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	readWSUntil(t, otherConn, func(ev realtime.WireEvent) bool { return ev.Type == realtime.EventSystemResync })
	wantMain := fmt.Sprintf(`{"items":[{"id":"%s","player_code":%q,"name":"玩家ONLINE2","job_class_id":100,"level":51}],"next_cursor":null}`, member.characterID, s.playerCode(t, member.characterID))
	require.JSONEq(t, wantMain, string(s.onlineCharacters(t, "").body))
	broadcast := func() {
		t.Helper()
		for _, job := range c.Stats.Jobs() {
			if job.Name == "stats.online-broadcast" {
				require.NoError(t, job.Run(t.Context(), s.clk.Now()))
				break
			}
		}
		ev := readWSUntil(t, conn, func(ev realtime.WireEvent) bool { return ev.Type == "system.online_characters_changed" })
		require.Equal(t, realtime.RoomBroadcast, ev.Room)
		require.JSONEq(t, "{}", string(ev.Data))
	}
	broadcast()
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), member.token,
		`{"player_code":"TEST0074","name":"分身","job_class_id":0,"level":200}`)
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var alt struct{ ID uuid.UUID }
	created.decode(t, &alt)
	switchRes, _ := s.send(t, http.MethodPatch, "/me/session", randomIP(), member.token,
		fmt.Sprintf(`{"current_character_id":"%s"}`, alt.ID))
	require.Equal(t, http.StatusOK, switchRes.status, string(switchRes.body))
	broadcast()
	require.Equal(t, int64(2), getOnlineCountHTTP(t, s.srv, ""))
	require.JSONEq(t, wantMain, string(s.onlineCharacters(t, "?job_class_id=100").body))
	require.JSONEq(t, fmt.Sprintf(`{"items":[{"id":"%s","player_code":"TEST0074","name":"分身","job_class_id":0,"level":200}],"next_cursor":null}`, alt.ID),
		string(s.onlineCharacters(t, "?job_class_id=0").body))

	s.membershipRequest(t, member, http.MethodPatch, "/me/characters/"+alt.ID.String(), `{"name":"另一個名字"}`, http.StatusOK)
	broadcast()
	require.Contains(t, string(s.onlineCharacters(t, "?job_class_id=0").body), "另一個名字")

	p, err := c.Identity.Resolve(t.Context(), member.token)
	require.NoError(t, err)
	require.Equal(t, alt.ID, p.CharacterID)
	testkit.RevokeSession(t, c.Redis, p)
	require.JSONEq(t, wantMain, string(s.onlineCharacters(t, "").body))
	broadcast()
}

func TestOnlineCharacters_InactiveGuestBeforeLeaseExpiry(t *testing.T) {
	s := newPresenceServer(t, newContainer(t))
	guest := s.guestActor(t)
	dialTestWS(t, s.srv, guest.token)
	startGatewayAndOutbox(t, s.container, false)
	require.Eventually(t, func() bool {
		return getOnlineCountHTTP(t, s.srv, "") == 1
	}, 3*time.Second, 20*time.Millisecond)
	require.Contains(t, string(s.onlineCharacters(t, "").body), guest.characterID.String())
	_, err := s.pool.Exec(t.Context(), `UPDATE identity.accounts SET guest_expired_at = $1
		WHERE id = (SELECT account_id FROM identity.characters WHERE id = $2)`, s.clk.Now(), guest.characterID)
	require.NoError(t, err)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(s.onlineCharacters(t, "").body))
}

func TestOnlineCharacters_InvalidFilters(t *testing.T) {
	s := newPresenceServer(t, newContainer(t))
	for _, q := range []string{
		"?job_class_id=-1", "?min_level=0", "?max_level=201", "?min_level=50&max_level=2",
		"?limit=101", "?cursor=bad", "?q=123456789012345678901", "?q=%00", "?q=%FF",
	} {
		res, _ := s.send(t, http.MethodGet, onlineCharactersPath+q, randomIP(), "", "")
		require.Equal(t, http.StatusBadRequest, res.status, q)
		require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, res).Code, q)
	}
}

func TestOnlineCharacters_UnavailableLeases(t *testing.T) {
	p := testPlatform(t, config.EnvDemo, discord.NewFake(frontend+"/auth/discord/callback"), testkit.NewRedis(t))
	s := newPresenceServer(t, buildTestContainer(t, p))
	require.NoError(t, p.Redis.Set(t.Context(), p.PresenceKey, "unreadable", time.Minute).Err())
	res, _ := s.send(t, http.MethodGet, onlineCharactersPath, randomIP(), "", "")
	require.Equal(t, http.StatusServiceUnavailable, res.status)
	require.Equal(t, "STATS_PRESENCE_UNAVAILABLE", problem(t, res).Code)
	require.NotContains(t, string(res.body), "items")
	require.Equal(t, int64(0), getOnlineCountHTTP(t, s.srv, ""))
}
