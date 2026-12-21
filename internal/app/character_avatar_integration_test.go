//go:build integration

// 用途：角色頭像與圖片預覽的 HTTP 測試（需要真的 PostgreSQL 與 Redis）。以 imagefetch.Fake 取代連外讀取，
// 驗證儲存前的讀取與欄位錯誤、沿用已儲存連結時不重新讀取、儲存新連結與預覽共用額度、
// 公開顯示路由的標頭與 body、各種顯示失敗回 404，以及預覽路由。

package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
)

var avatarPNG = imagefetch.Image{Data: []byte("\x89PNG\r\n\x1a\navatar"), ContentType: "image/png"}

type avatarCharacter struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	AvatarURL *string `json:"avatar_url"`
}

func (s identityServer) images(t *testing.T) *imagefetch.Fake {
	t.Helper()
	fake, ok := s.container.Images.(*imagefetch.Fake)
	require.True(t, ok)
	return fake
}

// avatarMember 以快速登入註冊會員，回傳 session token 與主角色 ID。
func (s identityServer) avatarMember(t *testing.T, code string) (string, string) {
	t.Helper()
	a := s.quickLoginMember(t, code, 10)
	return a.token, a.characterID.String()
}

func (s identityServer) onlyCharacter(t *testing.T, tok string) avatarCharacter {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/me/characters", randomIP(), tok, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var list struct {
		Items []avatarCharacter `json:"items"`
	}
	r.decode(t, &list)
	require.Len(t, list.Items, 1)
	return list.Items[0]
}

func (s identityServer) patchAvatar(t *testing.T, tok, characterID, body string) result {
	t.Helper()
	return s.patchAvatarFrom(t, randomIP(), tok, characterID, body)
}

func (s identityServer) patchAvatarFrom(t *testing.T, ip, tok, characterID, body string) result {
	t.Helper()
	r, _ := s.send(t, http.MethodPatch, "/me/characters/"+characterID, ip, tok, body)
	return r
}

func (s identityServer) avatar(t *testing.T, characterID string) result {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/characters/"+characterID+"/avatar", randomIP(), "", "")
	return r
}

func requireImageUnavailable(t *testing.T, r result) {
	t.Helper()
	require.Equal(t, http.StatusNotFound, r.status, string(r.body))
	require.Equal(t, imagefetch.ErrNotAvailable.Code, problem(t, r).Code)
	require.Equal(t, "no-store", r.header.Get("Cache-Control"))
}

// requireAvatarFieldError 驗證回應是角色資料錯誤，且 avatar_url 欄位帶指定的錯誤碼。
func requireAvatarFieldError(t *testing.T, r result, fieldCode string) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	p := problem(t, r)
	require.Equal(t, identity.ErrProfileInvalid.Code, p.Code)
	require.Len(t, p.Errors, 1)
	require.Equal(t, "avatar_url", p.Errors[0].Field)
	require.Equal(t, fieldCode, p.Errors[0].Code)
}

func TestCharacterAvatarAPI_SaveServeAndClear(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok, primaryID := s.avatarMember(t, "AVA1")

	const createURL = "https://img.example/created.png"
	fake.Set(createURL, avatarPNG)
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), tok,
		fmt.Sprintf(`{"player_code":"TEST0019","code":"AVA2","name":"分身","job_class_id":0,"level":1,"avatar_url":%q}`, createURL))
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var ch avatarCharacter
	created.decode(t, &ch)
	require.NotNil(t, ch.AvatarURL)
	require.Equal(t, createURL, *ch.AvatarURL)
	require.Equal(t, 1, fake.Calls(createURL))

	shown := s.avatar(t, ch.ID)
	require.Equal(t, http.StatusOK, shown.status, string(shown.body))
	require.Equal(t, "image/png", shown.header.Get("Content-Type"))
	require.Equal(t, "public, max-age=3600", shown.header.Get("Cache-Control"))
	require.Equal(t, "nosniff", shown.header.Get("X-Content-Type-Options"))
	require.Equal(t, avatarPNG.Data, shown.body)
	require.Equal(t, 2, fake.Calls(createURL))

	// 沒有傳 avatar_url 的建立維持 null。
	plain, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), tok, `{"player_code":"TEST0020","code":"AVA3","name":"無頭像","job_class_id":0,"level":1}`)
	require.Equal(t, http.StatusCreated, plain.status, string(plain.body))
	var plainCh avatarCharacter
	plain.decode(t, &plainCh)
	require.Nil(t, plainCh.AvatarURL)
	requireImageUnavailable(t, s.avatar(t, plainCh.ID))

	const updateURL = "https://img.example/updated.webp"
	webp := imagefetch.Image{Data: []byte("RIFF\x00\x00\x00\x00WEBPVP8 "), ContentType: "image/webp"}
	fake.Set(updateURL, webp)
	updated := s.patchAvatar(t, tok, primaryID, fmt.Sprintf(`{"avatar_url":%q}`, updateURL))
	require.Equal(t, http.StatusOK, updated.status, string(updated.body))
	var up avatarCharacter
	updated.decode(t, &up)
	require.NotNil(t, up.AvatarURL)
	require.Equal(t, updateURL, *up.AvatarURL)
	shownUpdated := s.avatar(t, primaryID)
	require.Equal(t, http.StatusOK, shownUpdated.status, string(shownUpdated.body))
	require.Equal(t, "image/webp", shownUpdated.header.Get("Content-Type"))
	require.Equal(t, webp.Data, shownUpdated.body)

	// 只改其他欄位時保留頭像，也不重新讀取。
	callsBefore := fake.Calls(updateURL)
	renamed := s.patchAvatar(t, tok, primaryID, `{"name":"改名"}`)
	require.Equal(t, http.StatusOK, renamed.status, string(renamed.body))
	var renamedCh avatarCharacter
	renamed.decode(t, &renamedCh)
	require.NotNil(t, renamedCh.AvatarURL)
	require.Equal(t, updateURL, *renamedCh.AvatarURL)
	require.Equal(t, callsBefore, fake.Calls(updateURL))

	// null 清除，不連線。
	cleared := s.patchAvatar(t, tok, primaryID, `{"avatar_url":null}`)
	require.Equal(t, http.StatusOK, cleared.status, string(cleared.body))
	var clearedCh avatarCharacter
	cleared.decode(t, &clearedCh)
	require.Nil(t, clearedCh.AvatarURL)
	require.Equal(t, callsBefore, fake.Calls(updateURL))
	requireImageUnavailable(t, s.avatar(t, primaryID))
}

func TestCharacterAvatarAPI_GuestUpdatesOwnCharacter(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok := s.guest(t)
	charID := s.onlyCharacter(t, tok).ID

	const url = "https://img.example/guest.gif"
	fake.Set(url, imagefetch.Image{Data: []byte("GIF89a"), ContentType: "image/gif"})
	r := s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, url))
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	shown := s.avatar(t, charID)
	require.Equal(t, http.StatusOK, shown.status, string(shown.body))
	require.Equal(t, "image/gif", shown.header.Get("Content-Type"))
}

func TestCharacterAvatarAPI_RejectsUnusableLinks(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok, charID := s.avatarMember(t, "AVB1")

	const savedURL = "https://img.example/saved.png"
	fake.Set(savedURL, avatarPNG)
	require.Equal(t, http.StatusOK, s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, savedURL)).status)

	const largeURL = "https://img.example/large.png"
	fake.Fail(largeURL, imagefetch.ErrTooLarge)
	requireAvatarFieldError(t, s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, largeURL)), imagefetch.ErrTooLarge.Code)
	require.Equal(t, 1, fake.Calls(largeURL))

	const brokenURL = "https://img.example/not-an-image"
	requireAvatarFieldError(t, s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, brokenURL)), imagefetch.ErrUnreadable.Code)
	require.Equal(t, 1, fake.Calls(brokenURL))

	const plainHTTP = "http://img.example/plain.png"
	fake.Set(plainHTTP, avatarPNG)
	requireAvatarFieldError(t, s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, plainHTTP)), imagefetch.ErrUnreadable.Code)
	require.Zero(t, fake.Calls(plainHTTP))

	longURL := "https://img.example/" + strings.Repeat("a", imagefetch.MaxURLLen)
	fake.Set(longURL, avatarPNG)
	requireAvatarFieldError(t, s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, longURL)), identity.ErrProfileInvalid.Code)
	require.Zero(t, fake.Calls(longURL))

	// 建立角色時同樣檢查，失敗不建立角色。
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), tok,
		fmt.Sprintf(`{"player_code":"TEST0021","code":"AVB2","name":"大圖","job_class_id":0,"level":1,"avatar_url":%q}`, largeURL))
	requireAvatarFieldError(t, created, imagefetch.ErrTooLarge.Code)
	require.Equal(t, savedURL, *s.onlyCharacter(t, tok).AvatarURL)

	// 驗證失敗不改動已儲存的頭像。
	shown := s.avatar(t, charID)
	require.Equal(t, http.StatusOK, shown.status, string(shown.body))
	require.Equal(t, avatarPNG.Data, shown.body)
}

func TestCharacterAvatarAPI_UnavailableAvatarsReturn404(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok, primaryID := s.avatarMember(t, "AVC1")

	requireImageUnavailable(t, s.avatar(t, primaryID))
	requireImageUnavailable(t, s.avatar(t, uuid.NewString()))

	bad, _ := s.send(t, http.MethodGet, "/characters/not-a-uuid/avatar", randomIP(), "", "")
	require.Equal(t, http.StatusBadRequest, bad.status, string(bad.body))
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, bad).Code)

	// 已儲存的連結之後讀不到時回 404，不刪除設定。
	const url = "https://img.example/expiring.png"
	fake.Set(url, avatarPNG)
	require.Equal(t, http.StatusOK, s.patchAvatar(t, tok, primaryID, fmt.Sprintf(`{"avatar_url":%q}`, url)).status)
	fake.Fail(url, imagefetch.ErrUnreadable)
	requireImageUnavailable(t, s.avatar(t, primaryID))
	fake.Fail(url, imagefetch.ErrTooLarge)
	requireImageUnavailable(t, s.avatar(t, primaryID))
	require.Equal(t, url, *s.onlyCharacter(t, tok).AvatarURL)

	// 停用的角色不顯示頭像。
	const secondURL = "https://img.example/second.png"
	fake.Set(secondURL, avatarPNG)
	created, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), tok,
		fmt.Sprintf(`{"player_code":"TEST0022","code":"AVC2","name":"停用","job_class_id":0,"level":1,"avatar_url":%q}`, secondURL))
	require.Equal(t, http.StatusCreated, created.status, string(created.body))
	var second avatarCharacter
	created.decode(t, &second)
	require.Equal(t, http.StatusOK, s.avatar(t, second.ID).status)
	del, _ := s.send(t, http.MethodDelete, "/me/characters/"+second.ID, randomIP(), tok, "")
	require.Equal(t, http.StatusNoContent, del.status, string(del.body))
	calls := fake.Calls(secondURL)
	requireImageUnavailable(t, s.avatar(t, second.ID))
	require.Equal(t, calls, fake.Calls(secondURL))
}

func TestCharacterAvatarAPI_CannotChangeOthersCharacter(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	ownerTok, ownerCharID := s.avatarMember(t, "AVD1")
	otherTok, _ := s.avatarMember(t, "AVD2")

	const ownerURL = "https://img.example/owner.png"
	fake.Set(ownerURL, avatarPNG)
	require.Equal(t, http.StatusOK, s.patchAvatar(t, ownerTok, ownerCharID, fmt.Sprintf(`{"avatar_url":%q}`, ownerURL)).status)

	const otherURL = "https://img.example/other.png"
	fake.Set(otherURL, avatarPNG)
	r := s.patchAvatar(t, otherTok, ownerCharID, fmt.Sprintf(`{"avatar_url":%q}`, otherURL))
	require.Equal(t, http.StatusNotFound, r.status, string(r.body))
	require.Equal(t, identity.ErrCharacterNotFound.Code, problem(t, r).Code)
	// 頭像在交易外、擁有者檢查之前讀取，所以別人的角色也會先讀取一次。
	require.Equal(t, 1, fake.Calls(otherURL))
	require.Equal(t, ownerURL, *s.onlyCharacter(t, ownerTok).AvatarURL)

	// 路由層就擋下的請求不連線。
	guestTok := s.guest(t)
	const guestURL = "https://img.example/guest-create.png"
	fake.Set(guestURL, avatarPNG)
	guestCreate, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), guestTok,
		fmt.Sprintf(`{"player_code":"TEST0023","code":"AVD3","name":"訪客","job_class_id":0,"level":1,"avatar_url":%q}`, guestURL))
	require.Equal(t, http.StatusForbidden, guestCreate.status, string(guestCreate.body))
	anon, _ := s.send(t, http.MethodPatch, "/me/characters/"+ownerCharID, randomIP(), "", fmt.Sprintf(`{"avatar_url":%q}`, guestURL))
	require.Equal(t, http.StatusUnauthorized, anon.status, string(anon.body))
	require.Zero(t, fake.Calls(guestURL))
}

func TestMediaPreviewAPI(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok := s.guest(t)

	const okURL = "https://img.example/preview.jpg"
	jpeg := imagefetch.Image{Data: []byte("\xff\xd8\xff\xe0preview"), ContentType: "image/jpeg"}
	fake.Set(okURL, jpeg)
	ok, _ := s.send(t, http.MethodPost, "/media/previews", randomIP(), tok, fmt.Sprintf(`{"url":%q}`, okURL))
	require.Equal(t, http.StatusOK, ok.status, string(ok.body))
	require.Equal(t, "image/jpeg", ok.header.Get("Content-Type"))
	require.Equal(t, "nosniff", ok.header.Get("X-Content-Type-Options"))
	require.Equal(t, "no-store", ok.header.Get("Cache-Control"))
	require.Equal(t, jpeg.Data, ok.body)

	const largeURL = "https://img.example/preview-large.png"
	fake.Fail(largeURL, imagefetch.ErrTooLarge)
	large, _ := s.send(t, http.MethodPost, "/media/previews", randomIP(), tok, fmt.Sprintf(`{"url":%q}`, largeURL))
	require.Equal(t, http.StatusBadRequest, large.status, string(large.body))
	require.Equal(t, imagefetch.ErrTooLarge.Code, problem(t, large).Code)

	unreadable, _ := s.send(t, http.MethodPost, "/media/previews", randomIP(), tok, `{"url":"http://img.example/plain.png"}`)
	require.Equal(t, http.StatusBadRequest, unreadable.status, string(unreadable.body))
	require.Equal(t, imagefetch.ErrUnreadable.Code, problem(t, unreadable).Code)

	missing, _ := s.send(t, http.MethodPost, "/media/previews", randomIP(), tok, `{}`)
	require.Equal(t, http.StatusBadRequest, missing.status, string(missing.body))
	require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, missing).Code)

	anon, _ := s.send(t, http.MethodPost, "/media/previews", randomIP(), "", fmt.Sprintf(`{"url":%q}`, okURL))
	require.Equal(t, http.StatusUnauthorized, anon.status, string(anon.body))
	require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, anon).Code)
	require.Equal(t, 1, fake.Calls(okURL))
}

func TestCharacterAvatarAPI_SameStoredLinkSkipsFetch(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok, charID := s.avatarMember(t, "AVE1")

	const url = "https://img.example/expired-saved.png"
	const previewURL = "https://img.example/avatar-preview.png"
	fake.Set(url, avatarPNG)
	fake.Set(previewURL, avatarPNG)
	require.Equal(t, http.StatusOK, s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, url)).status)

	// 已儲存的連結過期且額度用完後，送回同一個連結並改名仍成功，不重新讀取也不扣額度。
	fake.Fail(url, imagefetch.ErrUnreadable)
	calls := fake.Calls(url)
	ip := randomIP()
	s.exhaustPreviewQuota(t, ip, tok, previewURL, 10)
	r := s.patchAvatarFrom(t, ip, tok, charID, fmt.Sprintf(`{"name":"改名","avatar_url":%q}`, url))
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var ch avatarCharacter
	r.decode(t, &ch)
	require.Equal(t, "改名", ch.Name)
	require.NotNil(t, ch.AvatarURL)
	require.Equal(t, url, *ch.AvatarURL)
	require.Equal(t, calls, fake.Calls(url))
}

func TestCharacterAvatarAPI_SaveSharesPreviewQuota(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok, charID := s.avatarMember(t, "AVF1")

	const previewURL = "https://img.example/quota-preview.png"
	const newURL = "https://img.example/quota-new.png"
	fake.Set(previewURL, avatarPNG)
	fake.Set(newURL, avatarPNG)

	// 預覽用完額度後，同一 IP 建立或更新新頭像都回 429，且不連線。
	ip := randomIP()
	s.exhaustPreviewQuota(t, ip, tok, previewURL, 10)
	requireRateLimited(t, s.patchAvatarFrom(t, ip, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, newURL)))
	created, _ := s.send(t, http.MethodPost, "/me/characters", ip, tok,
		fmt.Sprintf(`{"player_code":"TEST0024","code":"AVF2","name":"額度不足","job_class_id":0,"level":1,"avatar_url":%q}`, newURL))
	requireRateLimited(t, created)
	require.Zero(t, fake.Calls(newURL))
	require.Nil(t, s.onlyCharacter(t, tok).AvatarURL)

	// 儲存新頭像也扣同一份額度：儲存一次後只剩 9 次預覽。
	other := randomIP()
	r := s.patchAvatarFrom(t, other, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, newURL))
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, 1, fake.Calls(newURL))
	s.exhaustPreviewQuota(t, other, tok, previewURL, 9)
	preview, _ := s.send(t, http.MethodPost, "/media/previews", other, tok, fmt.Sprintf(`{"url":%q}`, previewURL))
	requireRateLimited(t, preview)
}

// 其他欄位不合法時，帶了新頭像也不扣額度、不連外。
func TestCharacterAvatarAPI_InvalidFieldsSkipFetch(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok, charID := s.avatarMember(t, "AVBAD1")
	const url = "https://img.example/never-read.png"
	fake.Set(url, avatarPNG)

	r := s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"name":"%s","avatar_url":%q}`, strings.Repeat("名", 21), url))
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	p := problem(t, r)
	require.Len(t, p.Errors, 1)
	require.Equal(t, "name", p.Errors[0].Field)
	require.Zero(t, fake.Calls(url))
}

// 公開快取的圖片回應不能帶 session 的 Set-Cookie，即使這次請求剛好延展了 session。
func TestCharacterAvatarAPI_PublicResponseOmitsSessionCookie(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.images(t)
	tok, charID := s.avatarMember(t, "AVCK1")
	const url = "https://img.example/cookie-check.png"
	fake.Set(url, avatarPNG)
	require.Equal(t, http.StatusOK, s.patchAvatar(t, tok, charID, fmt.Sprintf(`{"avatar_url":%q}`, url)).status)

	s.clk.Advance(11 * time.Minute)
	r, cookies := s.send(t, http.MethodGet, "/characters/"+charID+"/avatar", randomIP(), tok, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, "public, max-age=3600", r.header.Get("Cache-Control"))
	require.Empty(t, cookies, "公開快取的回應不帶 Set-Cookie")
	require.Empty(t, r.header.Values("Set-Cookie"))
}
