//go:build integration

// 用途：確認訪客身分結束時的訊息保留、到期補處理與註冊例外。
package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/platform/config"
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
	r, cks := s.send(t, http.MethodPost, "/auth/quick-login", randomIP(), guest.token, `{"code":"NEWREG","pin":"1234","name":"新會員","job_class_id":100,"level":60}`)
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
