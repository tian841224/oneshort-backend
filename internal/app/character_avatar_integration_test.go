//go:build integration

// 用途：角色 ICON 的本機上傳、公開讀取、授權及資料完整性測試。

package app_test

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/png"
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

func iconPNG(t *testing.T, width int) string {
	t.Helper()
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, image.NewRGBA(image.Rect(0, 0, width, 1))))
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func requirePublicIcon(t *testing.T, s identityServer, path, token, icon string) {
	t.Helper()
	r, cookies := s.send(t, http.MethodGet, path, randomIP(), token, "")
	if icon == "" {
		require.Equal(t, http.StatusNotFound, r.status, string(r.body))
		require.Equal(t, "MEDIA_IMAGE_NOT_AVAILABLE", problem(t, r).Code)
		require.Equal(t, "no-store", r.header.Get("Cache-Control"))
		return
	}
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, "image/png", r.header.Get("Content-Type"))
	require.Equal(t, "public, max-age=3600", r.header.Get("Cache-Control"))
	require.Equal(t, "nosniff", r.header.Get("X-Content-Type-Options"))
	require.Empty(t, cookies)
	require.Empty(t, r.header.Values("Set-Cookie"))
	require.Equal(t, icon, base64.StdEncoding.EncodeToString(r.body))
}

func requireIconField(t *testing.T, r result, code, fieldCode string) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	p := problem(t, r)
	require.Equal(t, code, p.Code)
	require.Len(t, p.Errors, 1)
	require.Equal(t, "icon_base64", p.Errors[0].Field)
	require.Equal(t, fieldCode, p.Errors[0].Code)
	require.NotEmpty(t, p.Errors[0].Message)
}

func TestCharacterAvatarAPI_SaveServeAndClear(t *testing.T) {
	s := newIdentityServer(t)
	a := s.quickLoginMember(t, "AVA1", 10)
	primary := a.characterID.String()
	first, second := iconPNG(t, 1), iconPNG(t, 2)
	_, err := s.pool.Exec(t.Context(), `UPDATE identity.characters SET avatar_url='https://example.com/legacy.png' WHERE id=$1`, a.characterID)
	require.NoError(t, err)
	requirePublicIcon(t, s, "/characters/"+primary+"/avatar", "", "")
	requirePublicIcon(t, s, "/characters/"+uuid.NewString()+"/avatar", "", "")
	bad, _ := s.send(t, http.MethodGet, "/characters/not-a-uuid/avatar", randomIP(), "", "")
	require.Equal(t, http.StatusBadRequest, bad.status)
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, bad).Code)
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), a.token,
		`{"player_code":"AVT002","name":"分身","job_class_id":0,"level":1,"icon_base64":"`+first+`"}`)
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var ch struct {
		ID      string  `json:"id"`
		Version *string `json:"icon_version"`
	}
	created.decode(t, &ch)
	require.Contains(t, string(created.body), `"player_code":"AVT002"`)
	require.NotNil(t, ch.Version)
	require.NotContains(t, string(created.body), "avatar_url")
	require.NotContains(t, string(created.body), first)
	requirePublicIcon(t, s, "/characters/"+ch.ID+"/avatar", "", first)
	deleted, _ := s.send(t, http.MethodDelete, "/me/characters/"+ch.ID, randomIP(), a.token, "")
	require.Equal(t, http.StatusNoContent, deleted.status, string(deleted.body))
	requirePublicIcon(t, s, "/characters/"+ch.ID+"/avatar", "", "")

	patch := func(body string) {
		t.Helper()
		r, _ := s.send(t, http.MethodPatch, "/me/characters/"+primary, randomIP(), a.token, body)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		r.decode(t, &ch)
	}
	patch(`{"icon_base64":"` + first + `"}`)
	require.NotNil(t, ch.Version)
	ver := *ch.Version
	patch(`{"name":"改名"}`)
	require.Equal(t, ver, *ch.Version)
	patch(`{"icon_base64":"` + first + `"}`)
	require.Equal(t, ver, *ch.Version)
	patch(`{"player_code":"icon20","icon_base64":"` + second + `"}`)
	require.NotEqual(t, ver, *ch.Version)
	for _, path := range []string{"/me", "/me/characters"} {
		r, _ := s.send(t, http.MethodGet, path, randomIP(), a.token, "")
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		require.Contains(t, string(r.body), *ch.Version)
		require.Contains(t, string(r.body), `"player_code":"ICON20"`)
		require.NotContains(t, string(r.body), second)
		require.NotContains(t, string(r.body), "avatar_url")
	}
	s.clk.Advance(11 * time.Minute)
	requirePublicIcon(t, s, "/characters/"+primary+"/avatar", a.token, second)
	patch(`{"icon_base64":null}`)
	require.Nil(t, ch.Version)
	requirePublicIcon(t, s, "/characters/"+primary+"/avatar", "", "")
}

func TestCharacterAvatarAPI_LegacyMemberConfirmsPlayerCodeWithIcon(t *testing.T) {
	s := newIdentityServer(t)
	a := s.member(t, "AVOLD", 10)
	other := s.member(t, "AVOTHER", 10)
	_, err := s.pool.Exec(t.Context(), `UPDATE identity.characters SET player_code=NULL WHERE id=$1`, a.characterID)
	require.NoError(t, err)
	taken, _ := s.send(t, http.MethodPatch, "/me/characters/"+other.characterID.String(), randomIP(), other.token, `{"player_code":"TAKEN1"}`)
	require.Equal(t, http.StatusOK, taken.status)
	path := "/me/characters/" + a.characterID.String()
	public := "/characters/" + a.characterID.String() + "/avatar"
	icon := iconPNG(t, 2)
	for _, tc := range []struct {
		body   string
		status int
		code   string
	}{
		{`{"icon_base64":"` + icon + `"}`, http.StatusBadRequest, "IDENTITY_PLAYER_CODE_INVALID"},
		{`{"icon_base64":null}`, http.StatusBadRequest, "IDENTITY_PLAYER_CODE_INVALID"},
		{`{"icon_base64":"` + icon + `","player_code":"taken1"}`, http.StatusConflict, "IDENTITY_PLAYER_CODE_TAKEN"},
	} {
		r, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, tc.body)
		require.Equal(t, tc.status, r.status, string(r.body))
		require.Equal(t, tc.code, problem(t, r).Code)
		requirePublicIcon(t, s, public, "", "")
	}
	updated, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"icon_base64":"`+icon+`","player_code":"free01"}`)
	require.Equal(t, http.StatusOK, updated.status, string(updated.body))
	require.Contains(t, string(updated.body), `"player_code":"FREE01"`)
	requirePublicIcon(t, s, public, "", icon)
}

func TestCharacterAvatarAPI_RejectsInvalidAndUnauthorized(t *testing.T) {
	s := newIdentityServer(t)
	a := s.quickLoginMember(t, "AVA4", 10)
	guest := s.guestActor(t)
	other := s.registerWithCharacter(t, "AVATAR5", `{"player_code":"AVA5CODE","name":"玩家AVA5","job_class_id":100,"level":10}`)
	path := "/me/characters/" + a.characterID.String()
	icon := iconPNG(t, 1)
	body := `{"icon_base64":"` + icon + `"}`
	for _, raw := range []string{"", "https://example.com/img.png", "aGVsbG8=", "broken"} {
		r, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"name":"不可變","icon_base64":"`+raw+`"}`)
		requireIconField(t, r, identity.ErrProfileInvalid.Code, "MEDIA_IMAGE_UNREADABLE")
	}
	r, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"avatar_url":"https://example.com/img.png"}`)
	require.Equal(t, http.StatusBadRequest, r.status)
	r, _ = s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"name":"","icon_base64":"x"}`)
	require.Equal(t, http.StatusBadRequest, r.status)
	require.Equal(t, "name", problem(t, r).Errors[0].Field)
	r, _ = s.send(t, http.MethodPost, "/me/characters", randomIP(), guest.token, `{"player_code":"AVT006","name":"分身","job_class_id":0,"level":1,"icon_base64":"`+icon+`"}`)
	require.Equal(t, http.StatusForbidden, r.status)
	r, _ = s.send(t, http.MethodPatch, path, randomIP(), "", body)
	require.Equal(t, http.StatusUnauthorized, r.status)
	r, _ = s.send(t, http.MethodPatch, path, randomIP(), other.token, body)
	require.Equal(t, http.StatusNotFound, r.status)
	require.Equal(t, identity.ErrCharacterNotFound.Code, problem(t, r).Code)
	// 圖示已寫入交易，玩家代碼衝突仍須將整筆變更回復。
	r, _ = s.send(t, http.MethodPatch, path, randomIP(), a.token, `{"player_code":"AVA5CODE","icon_base64":"`+icon+`"}`)
	require.Equal(t, http.StatusConflict, r.status, string(r.body))
	require.Equal(t, identity.ErrPlayerCodeTaken.Code, problem(t, r).Code)
	requirePublicIcon(t, s, "/characters/"+a.characterID.String()+"/avatar", "", "")
	r, _ = s.send(t, http.MethodGet, "/me/characters", randomIP(), a.token, "")
	require.NotContains(t, string(r.body), "不可變")
	r, _ = s.send(t, http.MethodPatch, "/me/characters/"+guest.characterID.String(), randomIP(), guest.token, body)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	requirePublicIcon(t, s, "/characters/"+guest.characterID.String()+"/avatar", "", icon)
	r, _ = s.send(t, http.MethodPost, "/media/previews", randomIP(), a.token, `{"url":"https://example.com/img.png"}`)
	require.Equal(t, http.StatusNotFound, r.status)
}

func TestCharacterAvatarAPI_IconUploadQuota(t *testing.T) {
	s := newIdentityServer(t)
	a := s.member(t, "AVA7", 90)
	other := s.member(t, "AVAIP", 80)
	g := s.createIconGuild(t, a, `{"name":"額度公會","join_mode":"OPEN"}`)
	ip := randomIP()
	path := "/me/characters/" + a.characterID.String()
	body := `{"icon_base64":"` + iconPNG(t, 1) + `"}`
	for range 10 {
		r, _ := s.send(t, http.MethodPatch, path, ip, a.token, body)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
	}
	otherPath := "/me/characters/" + other.characterID.String()
	blocked, _ := s.send(t, http.MethodPatch, otherPath, ip, other.token, body)
	require.Equal(t, http.StatusTooManyRequests, blocked.status, string(blocked.body))
	require.Equal(t, apperr.CodeRequestRateLimited, problem(t, blocked).Code)
	require.NotEmpty(t, blocked.header.Get("Retry-After"))
	requirePublicIcon(t, s, "/characters/"+other.characterID.String()+"/avatar", "", "")
	allowed, _ := s.send(t, http.MethodPatch, path, randomIP(), a.token, body)
	require.Equal(t, http.StatusOK, allowed.status, string(allowed.body))
	for url, create := range map[string]string{
		"/me/characters": `{"player_code":"AVT008","name":"分身","job_class_id":0,"level":1,"icon_base64":"` + iconPNG(t, 1) + `"}`,
		"/guilds":        `{"name":"額度不足","join_mode":"OPEN","icon_base64":"` + iconPNG(t, 1) + `"}`,
	} {
		r, _ := s.send(t, http.MethodPost, url, ip, a.token, create)
		require.Equal(t, http.StatusTooManyRequests, r.status, string(r.body))
		require.Equal(t, apperr.CodeRequestRateLimited, problem(t, r).Code)
		require.NotEmpty(t, r.header.Get("Retry-After"))
	}
	for _, url := range []string{path, "/guilds/" + g.ID.String()} {
		r, _ := s.send(t, http.MethodPatch, url, ip, a.token, body)
		require.Equal(t, http.StatusTooManyRequests, r.status, string(r.body))
		require.Equal(t, apperr.CodeRequestRateLimited, problem(t, r).Code)
		require.NotEmpty(t, r.header.Get("Retry-After"))
		r, _ = s.send(t, http.MethodPatch, url, ip, a.token, `{"icon_base64":null}`)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
	}
}
