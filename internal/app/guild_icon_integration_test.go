//go:build integration

// 用途：公會圖示的端到端測試（需要真的 PostgreSQL 與 Redis）：以假的圖片讀取驗證建立與更新時實際讀取圖示、
// 失敗時的欄位錯誤碼與資料不變、未授權請求不連線、沿用已儲存連結時不重新讀取、儲存新連結與預覽共用額度，
// 以及 GET /guilds/{id}/icon 的輸出與 404 情境。

package app_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
)

var (
	guildIconPNG  = []byte("\x89PNG\r\n\x1a\nguild-icon")
	guildIconWebP = []byte("RIFF\x00\x00\x00\x00WEBPguild-icon")
)

func (s identityServer) imageFake(t *testing.T) *imagefetch.Fake {
	t.Helper()
	f, ok := s.container.Images.(*imagefetch.Fake)
	require.True(t, ok)
	return f
}

func (s identityServer) createIconGuild(t *testing.T, leader partyActor, body string) guildDetailResp {
	t.Helper()
	r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, body)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var d guildDetailResp
	r.decode(t, &d)
	return d
}

func (s identityServer) requireIconNotAvailable(t *testing.T, guildID string) {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/guilds/"+guildID+"/icon", randomIP(), "", "")
	require.Equal(t, http.StatusNotFound, r.status, string(r.body))
	require.Equal(t, imagefetch.ErrNotAvailable.Code, problem(t, r).Code)
}

func requireIconFieldError(t *testing.T, r result, want string) {
	t.Helper()
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	p := problem(t, r)
	require.Equal(t, domain.ErrInvalid.Code, p.Code)
	msg := imagefetch.ErrUnreadable.Message
	if want == imagefetch.ErrTooLarge.Code {
		msg = imagefetch.ErrTooLarge.Message
	}
	require.Equal(t, []httpx.ProblemField{{Field: "icon_url", Code: want, Message: msg}}, p.Errors)
}

func TestGuildIcon_SaveAndShow(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.imageFake(t)
	leader := s.member(t, "GICN1", 90)
	pngURL := "https://cdn.example.com/guild-icon.png"
	webpURL := "https://cdn.example.com/guild-icon.webp"
	fake.Set(pngURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	fake.Set(webpURL, imagefetch.Image{Data: guildIconWebP, ContentType: "image/webp"})

	// 建立時讀取去掉前後空白後的連結一次，並儲存清理後的值。
	g := s.createIconGuild(t, leader, `{"name":"圖示公會","join_mode":"OPEN","icon_url":"  `+pngURL+`  "}`)
	require.NotNil(t, g.IconURL)
	require.Equal(t, pngURL, *g.IconURL)
	require.Equal(t, 1, fake.Calls(pngURL))
	id := g.ID.String()

	// 匿名可讀取圖示；只回圖片內容與指定的標頭。
	r, _ := s.send(t, http.MethodGet, "/guilds/"+id+"/icon", randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, "image/png", r.header.Get("Content-Type"))
	require.Equal(t, "public, max-age=3600", r.header.Get("Cache-Control"))
	require.Equal(t, "nosniff", r.header.Get("X-Content-Type-Options"))
	require.Equal(t, guildIconPNG, r.body)
	require.Equal(t, 2, fake.Calls(pngURL))

	// 更新成另一個連結時讀取新連結；顯示改用新圖片的格式。
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), leader.token, `{"icon_url":"`+webpURL+`"}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &g)
	require.NotNil(t, g.IconURL)
	require.Equal(t, webpURL, *g.IconURL)
	require.Equal(t, 1, fake.Calls(webpURL))
	r, _ = s.send(t, http.MethodGet, "/guilds/"+id+"/icon", randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, "image/webp", r.header.Get("Content-Type"))
	require.Equal(t, guildIconWebP, r.body)
	require.Equal(t, 2, fake.Calls(webpURL))

	// 沒有傳 icon_url 的更新不讀取圖片。
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), leader.token, `{"name":"圖示公會改名"}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, 2, fake.Calls(webpURL))

	// 已儲存的連結之後讀不到時，顯示回 404，前端改用預設圖。
	fake.Fail(webpURL, imagefetch.ErrUnreadable)
	s.requireIconNotAvailable(t, id)

	// 傳 null 或空白清除圖示且不連線，之後顯示回 404。
	for _, clear := range []string{`null`, `"   "`} {
		r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), leader.token, `{"icon_url":"`+pngURL+`"}`)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		before := fake.Calls(pngURL)
		r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), leader.token, `{"icon_url":`+clear+`}`)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		r.decode(t, &g)
		require.Nil(t, g.IconURL)
		require.Equal(t, before, fake.Calls(pngURL))
		s.requireIconNotAvailable(t, id)
		require.Equal(t, before, fake.Calls(pngURL))
	}

	// 建立時空白的 icon_url 視為未填，不連線。
	blank := s.createIconGuild(t, leader, `{"name":"無圖示公會","join_mode":"OPEN","icon_url":"   "}`)
	require.Nil(t, blank.IconURL)
	s.requireIconNotAvailable(t, blank.ID.String())
}

func TestGuildIcon_RejectsUnreadableTooLargeAndUnauthorized(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.imageFake(t)
	leader := s.member(t, "GICN2", 90)
	guest := s.guestActor(t)
	okURL := "https://cdn.example.com/ok.png"
	bigURL := "https://cdn.example.com/big.png"
	brokenURL := "https://cdn.example.com/broken.png"
	httpURL := "http://cdn.example.com/plain.png"
	fake.Set(okURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	fake.Fail(bigURL, imagefetch.ErrTooLarge)
	fake.Set(httpURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})

	guildCount := func() int {
		t.Helper()
		var n int
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM guild.guilds`).Scan(&n))
		return n
	}

	// 建立：超過容量與讀不到分開回欄位錯誤碼，且不寫入公會。
	r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, `{"name":"太大","join_mode":"OPEN","icon_url":"`+bigURL+`"}`)
	requireIconFieldError(t, r, imagefetch.ErrTooLarge.Code)
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, `{"name":"壞圖","join_mode":"OPEN","icon_url":"`+brokenURL+`"}`)
	requireIconFieldError(t, r, imagefetch.ErrUnreadable.Code)
	require.Equal(t, 1, fake.Calls(bigURL))
	require.Equal(t, 1, fake.Calls(brokenURL))

	// http 連結在格式驗證就被拒絕，與讀不到同樣回 MEDIA_IMAGE_UNREADABLE，不連線。
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, `{"name":"明碼","join_mode":"OPEN","icon_url":"`+httpURL+`"}`)
	requireIconFieldError(t, r, imagefetch.ErrUnreadable.Code)
	require.Zero(t, fake.Calls(httpURL))

	// 超過長度上限維持長度錯誤，讓前端提示縮短網址，不連線。
	longURL := "https://cdn.example.com/" + strings.Repeat("a", imagefetch.MaxURLLen)
	fake.Set(longURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, `{"name":"太長","join_mode":"OPEN","icon_url":"`+longURL+`"}`)
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	p := problem(t, r)
	require.Equal(t, domain.ErrInvalid.Code, p.Code)
	require.Len(t, p.Errors, 1)
	require.Equal(t, "icon_url", p.Errors[0].Field)
	require.Equal(t, domain.ErrInvalid.Code, p.Errors[0].Code)
	require.Zero(t, fake.Calls(longURL))

	// 其他欄位驗證失敗時不連線。
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, `{"name":"缺密碼","join_mode":"PASSWORD","icon_url":"`+okURL+`"}`)
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	require.Zero(t, fake.Calls(okURL))

	// 匿名與訪客建立公會被拒絕，不連線。
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), "", `{"name":"匿名","join_mode":"OPEN","icon_url":"`+okURL+`"}`)
	require.Equal(t, http.StatusUnauthorized, r.status, string(r.body))
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), guest.token, `{"name":"訪客","join_mode":"OPEN","icon_url":"`+okURL+`"}`)
	require.Equal(t, http.StatusForbidden, r.status, string(r.body))
	require.Zero(t, fake.Calls(okURL))
	require.Zero(t, guildCount())

	g := s.createIconGuild(t, leader, `{"name":"原圖示","join_mode":"OPEN","icon_url":"`+okURL+`"}`)
	id := g.ID.String()
	require.Equal(t, 1, fake.Calls(okURL))
	updatedEvents := func() int {
		t.Helper()
		var n int
		require.NoError(t, s.pool.QueryRow(t.Context(),
			`SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.updated' AND data->>'guild_id' = $1`, id).Scan(&n))
		return n
	}
	storedIcon := func() *string {
		t.Helper()
		var v *string
		require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT icon_url FROM guild.guilds WHERE id = $1`, g.ID).Scan(&v))
		return v
	}

	// 更新：讀取失敗時原圖示、名稱與事件都不變。
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), leader.token, `{"name":"不該改名","icon_url":"`+bigURL+`"}`)
	requireIconFieldError(t, r, imagefetch.ErrTooLarge.Code)
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), leader.token, `{"name":"不該改名","icon_url":"`+brokenURL+`"}`)
	requireIconFieldError(t, r, imagefetch.ErrUnreadable.Code)
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), leader.token, `{"icon_url":"`+httpURL+`"}`)
	requireIconFieldError(t, r, imagefetch.ErrUnreadable.Code)
	require.Zero(t, fake.Calls(httpURL))
	require.Equal(t, okURL, *storedIcon())
	require.Zero(t, updatedEvents())
	r, _ = s.send(t, http.MethodGet, "/guilds/"+id, randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &g)
	require.Equal(t, "原圖示", g.Name)

	// 匿名與訪客更新被拒絕，不連線。
	before := fake.Calls(okURL)
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), "", `{"icon_url":"`+okURL+`"}`)
	require.Equal(t, http.StatusUnauthorized, r.status, string(r.body))
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, randomIP(), guest.token, `{"icon_url":"`+okURL+`"}`)
	require.Equal(t, http.StatusForbidden, r.status, string(r.body))
	require.Equal(t, before, fake.Calls(okURL))
}

// 簡介原文超過上限時，即使清洗後很短也直接拒絕，不讀取圖示。
func TestGuildIcon_OverlongRawDescriptionRejectedBeforeFetch(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.imageFake(t)
	leader := s.member(t, "GICN7", 90)
	createURL := "https://cdn.example.com/raw-create.png"
	updateURL := "https://cdn.example.com/raw-update.png"
	fake.Set(createURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	fake.Set(updateURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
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
		`{"name":"超長簡介","join_mode":"OPEN","icon_url":"`+createURL+`","description_html":"`+desc(4000-25)+`"}`)
	requireRawTooLong(r)
	require.Zero(t, fake.Calls(createURL))

	g := s.createIconGuild(t, leader, `{"name":"剛好上限","join_mode":"OPEN","icon_url":"`+createURL+`","description_html":"`+desc(4000-26)+`"}`)
	require.NotNil(t, g.DescriptionHTML)
	require.Equal(t, "<p>ok</p>", *g.DescriptionHTML)
	require.Equal(t, 1, fake.Calls(createURL))

	r, _ = s.send(t, http.MethodPatch, "/guilds/"+g.ID.String(), randomIP(), leader.token,
		`{"icon_url":"`+updateURL+`","description_html":"`+desc(4000-25)+`"}`)
	requireRawTooLong(r)
	require.Zero(t, fake.Calls(updateURL))
	s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE id=$1 AND icon_url=$2", g.ID, createURL)
}

func TestGuildIcon_NotAvailableForMissingOrDisbandedGuild(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.imageFake(t)
	leader := s.member(t, "GICN3", 90)
	iconURL := "https://cdn.example.com/disband.png"
	fake.Set(iconURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})

	s.requireIconNotAvailable(t, uuid.NewString())

	g := s.createIconGuild(t, leader, `{"name":"將解散","join_mode":"OPEN","icon_url":"`+iconURL+`"}`)
	id := g.ID.String()
	r, _ := s.send(t, http.MethodDelete, "/guilds/"+id, randomIP(), leader.token, "")
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))

	// 已解散的公會視為不存在，不讀取已儲存的連結。
	before := fake.Calls(iconURL)
	s.requireIconNotAvailable(t, id)
	require.Equal(t, before, fake.Calls(iconURL))

	r, _ = s.send(t, http.MethodGet, "/guilds/not-a-uuid/icon", randomIP(), "", "")
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
}

// exhaustPreviewQuota 從指定 IP 預覽到用完 media_preview 額度（每分鐘 10 次）。
func (s identityServer) exhaustPreviewQuota(t *testing.T, ip, token, previewURL string, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		r, _ := s.send(t, http.MethodPost, "/media/previews", ip, token, `{"url":"`+previewURL+`"}`)
		require.Equal(t, http.StatusOK, r.status, string(r.body))
	}
}

func requireRateLimited(t *testing.T, r result) {
	t.Helper()
	require.Equal(t, http.StatusTooManyRequests, r.status, string(r.body))
	require.Equal(t, apperr.CodeRequestRateLimited, problem(t, r).Code)
	require.NotEmpty(t, r.header.Get("Retry-After"))
}

func TestGuildIcon_SameStoredLinkSkipsFetch(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.imageFake(t)
	leader := s.member(t, "GICN4", 90)
	iconURL := "https://cdn.example.com/expired.png"
	previewURL := "https://cdn.example.com/guild-preview.png"
	fake.Set(iconURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	fake.Set(previewURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	g := s.createIconGuild(t, leader, `{"name":"舊圖示","join_mode":"OPEN","icon_url":"`+iconURL+`"}`)
	id := g.ID.String()

	// 已儲存的連結過期且額度用完後，送回同一個連結（含前後空白）並改名仍成功，不重新讀取也不扣額度。
	fake.Fail(iconURL, imagefetch.ErrUnreadable)
	calls := fake.Calls(iconURL)
	ip := randomIP()
	s.exhaustPreviewQuota(t, ip, leader.token, previewURL, 10)
	for i, body := range []string{
		`{"name":"改名一","icon_url":"` + iconURL + `"}`,
		`{"name":"改名二","icon_url":"  ` + iconURL + `  "}`,
	} {
		r, _ := s.send(t, http.MethodPatch, "/guilds/"+id, ip, leader.token, body)
		require.Equal(t, http.StatusOK, r.status, "第 %d 次：%s", i+1, string(r.body))
		r.decode(t, &g)
		require.NotNil(t, g.IconURL)
		require.Equal(t, iconURL, *g.IconURL)
	}
	require.Equal(t, "改名二", g.Name)
	require.Equal(t, calls, fake.Calls(iconURL))
}

func TestGuildIcon_SaveSharesPreviewQuota(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.imageFake(t)
	leader := s.member(t, "GICN5", 90)
	previewURL := "https://cdn.example.com/quota-preview.png"
	newURL := "https://cdn.example.com/quota-new.png"
	fake.Set(previewURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	fake.Set(newURL, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	g := s.createIconGuild(t, leader, `{"name":"額度公會","join_mode":"OPEN"}`)
	id := g.ID.String()

	// 預覽用完額度後，同一 IP 建立或更新新圖示都回 429，且不連線。
	ip := randomIP()
	s.exhaustPreviewQuota(t, ip, leader.token, previewURL, 10)
	r, _ := s.send(t, http.MethodPost, "/guilds", ip, leader.token, `{"name":"額度不足","join_mode":"OPEN","icon_url":"`+newURL+`"}`)
	requireRateLimited(t, r)
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, ip, leader.token, `{"icon_url":"`+newURL+`"}`)
	requireRateLimited(t, r)
	require.Zero(t, fake.Calls(newURL))

	// 儲存新圖示也扣同一份額度：儲存一次後只剩 9 次預覽。
	other := randomIP()
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+id, other, leader.token, `{"icon_url":"`+newURL+`"}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, 1, fake.Calls(newURL))
	s.exhaustPreviewQuota(t, other, leader.token, previewURL, 9)
	r, _ = s.send(t, http.MethodPost, "/media/previews", other, leader.token, `{"url":"`+previewURL+`"}`)
	requireRateLimited(t, r)
}

// 公開快取的圖示回應不能帶 session 的 Set-Cookie，即使這次請求剛好延展了 session。
func TestGuildIcon_PublicResponseOmitsSessionCookie(t *testing.T) {
	s := newIdentityServer(t)
	fake := s.imageFake(t)
	leader := s.member(t, "GICK1", 90)
	const url = "https://cdn.example.com/cookie-check.png"
	fake.Set(url, imagefetch.Image{Data: guildIconPNG, ContentType: "image/png"})
	g := s.createIconGuild(t, leader, `{"name":"快取公會","join_mode":"OPEN","icon_url":"`+url+`"}`)

	s.clk.Advance(11 * time.Minute)
	r, cookies := s.send(t, http.MethodGet, "/guilds/"+g.ID.String()+"/icon", randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Equal(t, "public, max-age=3600", r.header.Get("Cache-Control"))
	require.Empty(t, cookies, "公開快取的回應不帶 Set-Cookie")
	require.Empty(t, r.header.Values("Set-Cookie"))
}
