//go:build integration

// 用途：驗證公會 ICON 只接受本機檔案，僅授權角色可寫入，公開讀取不暴露 session。

package app_test

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

func (s identityServer) createIconGuild(t *testing.T, leader partyActor, body string) guildDetailResp {
	t.Helper()
	r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, body)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var d guildDetailResp
	r.decode(t, &d)
	return d
}

func TestGuildIcon_SaveAndShow(t *testing.T) {
	s := newIdentityServer(t)
	a := s.member(t, "GICN1", 90)
	first, second := iconPNG(t, 1), iconPNG(t, 2)
	g := s.createIconGuild(t, a, `{"name":"圖示公會","join_mode":"OPEN","icon_base64":"`+first+`"}`)
	require.NotNil(t, g.IconVersion)
	ver := *g.IconVersion
	path := "/guilds/" + g.ID.String()
	requirePublicIcon(t, s, path+"/icon", "", first)
	patch := func(body string) {
		t.Helper()
		r, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, body)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		r.decode(t, &g)
	}
	patch(`{"name":"圖示公會改名"}`)
	require.Equal(t, ver, *g.IconVersion)
	patch(`{"icon_base64":"` + second + `"}`)
	require.NotEqual(t, ver, *g.IconVersion)
	for _, url := range []string{path, "/guilds", "/me/guilds"} {
		r, _ := s.send(t, http.MethodGet, url, randomIP(), a.token, "")
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		require.Contains(t, string(r.body), *g.IconVersion)
		require.NotContains(t, string(r.body), second)
		require.NotContains(t, string(r.body), "icon_url")
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE data::text LIKE '%' || $1 || '%'", second)
	s.clk.Advance(11 * time.Minute)
	requirePublicIcon(t, s, path+"/icon", a.token, second)
	patch(`{"icon_base64":null}`)
	require.Nil(t, g.IconVersion)
	requirePublicIcon(t, s, path+"/icon", "", "")
}

func TestGuildIcon_RejectsUnreadableTooLargeAndUnauthorized(t *testing.T) {
	s := newIdentityServer(t)
	a := s.member(t, "GICN2", 90)
	other := s.member(t, "GICN3", 90)
	guest := s.guestActor(t)
	icon := iconPNG(t, 1)
	create := func(raw string) string { return `{"name":"原圖示","join_mode":"OPEN","icon_base64":"` + raw + `"}` }
	invalid := map[string]string{
		"broken":                       "MEDIA_IMAGE_UNREADABLE",
		"https://example.com/file.png": "MEDIA_IMAGE_UNREADABLE",
		base64.StdEncoding.EncodeToString(make([]byte, 524289)): "MEDIA_IMAGE_TOO_LARGE",
	}
	for raw, code := range invalid {
		r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), a.token, create(raw))
		requireIconField(t, r, domain.ErrInvalid.Code, code)
	}
	r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), "", create(icon))
	require.Equal(t, http.StatusUnauthorized, r.status)
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), guest.token, create(icon))
	require.Equal(t, http.StatusForbidden, r.status)
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), a.token, `{"name":"缺密碼","join_mode":"PASSWORD","icon_base64":"`+icon+`"}`)
	require.Equal(t, http.StatusBadRequest, r.status)
	s.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guilds")
	g := s.createIconGuild(t, a, create(icon))
	path := "/guilds/" + g.ID.String()
	for raw, code := range invalid {
		r, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"name":"不該改名","icon_base64":"`+raw+`"}`)
		requireIconField(t, r, domain.ErrInvalid.Code, code)
	}
	r, _ = s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"icon_url":"https://example.com/icon.png"}`)
	require.Equal(t, http.StatusBadRequest, r.status)
	for token, status := range map[string]int{"": http.StatusUnauthorized, guest.token: http.StatusForbidden, other.token: http.StatusNotFound} {
		r, _ := s.send(t, http.MethodPatch, path, randomIP(), token, `{"icon_base64":"`+iconPNG(t, 2)+`"}`)
		require.Equal(t, status, r.status, string(r.body))
		if token == other.token {
			require.Equal(t, domain.ErrNotFound.Code, problem(t, r).Code)
		}
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.updated' AND data->>'guild_id'=$1", g.ID.String())
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE id=$1 AND name='原圖示'", g.ID)
	requirePublicIcon(t, s, path+"/icon", "", icon)
}

func TestGuildIcon_NotAvailableForMissingOrDisbandedGuild(t *testing.T) {
	s := newIdentityServer(t)
	a := s.member(t, "GICN4", 90)
	requirePublicIcon(t, s, "/guilds/"+uuid.NewString()+"/icon", "", "")
	g := s.createIconGuild(t, a, `{"name":"將解散","join_mode":"OPEN","icon_base64":"`+iconPNG(t, 1)+`"}`)
	path := "/guilds/" + g.ID.String()
	r, _ := s.send(t, http.MethodDelete, path, randomIP(), a.token, "")
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	requirePublicIcon(t, s, path+"/icon", "", "")
	r, _ = s.send(t, http.MethodGet, "/guilds/not-a-uuid/icon", randomIP(), "", "")
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
}

// 簡介原文超過上限時，即使清洗後很短也直接拒絕，不更新圖示。
func TestGuildIcon_OverlongRawDescriptionRejectedBeforeUpload(t *testing.T) {
	s := newIdentityServer(t)

	leader := s.member(t, "GICN7", 90)
	first := iconPNG(t, 1)

	desc := func(n int) string { return "<script>" + strings.Repeat("x", n) + "</script><p>ok</p>" }
	requireRawTooLong := func(r result) {
		t.Helper()
		require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
		p := problem(t, r)
		require.Equal(t, apperr.CodeRequestValidationFailed, p.Code)
		require.Len(t, p.Errors, 1)
		require.Equal(t, "description_html", p.Errors[0].Field)
	}

	r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token,
		`{"name":"超長簡介","join_mode":"OPEN","icon_base64":"`+first+`","description_html":"`+desc(4000-25)+`"}`)
	requireRawTooLong(r)

	g := s.createIconGuild(t, leader, `{"name":"剛好上限","join_mode":"OPEN","icon_base64":"`+first+`","description_html":"`+desc(4000-26)+`"}`)
	require.NotNil(t, g.DescriptionHTML)
	require.Equal(t, "<p>ok</p>", *g.DescriptionHTML)

	r, _ = s.send(t, http.MethodPatch, "/guilds/"+g.ID.String(), randomIP(), leader.token,
		`{"icon_base64":"`+iconPNG(t, 2)+`","description_html":"`+desc(4000-25)+`"}`)
	requireRawTooLong(r)

	requirePublicIcon(t, s, "/guilds/"+g.ID.String()+"/icon", "", first)
}
