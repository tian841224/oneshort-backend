//go:build integration

// 用途：透過公會公告路由驗證內容、職務權限、列表順序與即時事件。

package app_test

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
)

type guildAnnouncement struct {
	ID              uuid.UUID  `json:"id"`
	GuildID         uuid.UUID  `json:"guild_id"`
	Title           string     `json:"title"`
	BodyHTML        string     `json:"body_html"`
	Pinned          bool       `json:"pinned"`
	AuthorAccountID *uuid.UUID `json:"author_account_id"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

func (s identityServer) createAnnouncement(t *testing.T, actor partyActor, path, body string) guildAnnouncement {
	t.Helper()
	r := s.membershipRequest(t, actor, http.MethodPost, path, body, http.StatusCreated)
	var item guildAnnouncement
	r.decode(t, &item)
	require.NotEqual(t, uuid.Nil, item.ID)
	return item
}

func (s identityServer) announcements(t *testing.T, actor partyActor, path string) []guildAnnouncement {
	t.Helper()
	r := s.membershipRequest(t, actor, http.MethodGet, path, "", http.StatusOK)
	var page struct {
		Items []guildAnnouncement `json:"items"`
		Next  *string             `json:"next_cursor"`
	}
	r.decode(t, &page)
	require.NotNil(t, page.Items)
	require.Nil(t, page.Next)
	return page.Items
}

func TestGuildAnnouncement_Lifecycle(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GANEWS", 100)
	author := s.membershipAccount(t, leader)
	guild := s.membershipGuild(t, leader, `{"name":"公布欄","join_mode":"OPEN"}`)
	path := guild + "/announcements"
	r := s.membershipRequest(t, leader, http.MethodGet, path, "", http.StatusOK)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))

	item := s.createAnnouncement(t, leader, path, `{"title":"  <b>原文</b>  ","body_html":"<script>忽略</script><p>今晚集合</p>"}`)
	guildID := strings.TrimPrefix(guild, "/guilds/")
	require.Equal(t, guildAnnouncement{
		ID: item.ID, GuildID: uuid.MustParse(guildID), Title: "  <b>原文</b>  ", BodyHTML: "<p>今晚集合</p>",
		AuthorAccountID: &author, CreatedAt: s.clk.Now().UTC(), UpdatedAt: s.clk.Now().UTC(),
	}, item)
	require.Equal(t, []guildAnnouncement{item}, s.announcements(t, leader, path))

	s.clk.Advance(time.Second)
	target := path + "/" + item.ID.String()
	r = s.membershipRequest(t, leader, http.MethodPatch, target, `{"body_html":"<b class='x'>明天集合</b>","pinned":true}`, http.StatusOK)
	var updated guildAnnouncement
	r.decode(t, &updated)
	item.BodyHTML, item.Pinned, item.UpdatedAt = "<b>明天集合</b>", true, s.clk.Now().UTC()
	require.Equal(t, item, updated)
	require.Equal(t, []guildAnnouncement{item}, s.announcements(t, leader, path))

	// 事件寫入失敗時，公告也必須保留。
	_, err := s.pool.Exec(t.Context(), `ALTER TABLE platform.outbox_events ADD CONSTRAINT test_announcement_ck CHECK (type <> 'guild.announcement.deleted')`)
	require.NoError(t, err)
	r = s.membershipRequest(t, leader, http.MethodDelete, target, "", http.StatusInternalServerError)
	require.Equal(t, "SYSTEM_INTERNAL_ERROR", problem(t, r).Code)
	require.NotContains(t, string(r.body), "test_announcement_ck")
	require.Equal(t, []guildAnnouncement{item}, s.announcements(t, leader, path))
	_, err = s.pool.Exec(t.Context(), "ALTER TABLE platform.outbox_events DROP CONSTRAINT test_announcement_ck")
	require.NoError(t, err)
	s.membershipRequest(t, leader, http.MethodDelete, target, "", http.StatusNoContent)
	require.Empty(t, s.announcements(t, leader, path))

	s.requireGuildCount(t, 3, "SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'guild.announcement.%'")
	for _, name := range []string{"created", "updated", "deleted"} {
		s.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type = $1 AND room = $2 AND data = $3::jsonb`,
			"guild.announcement."+name, "guild:"+guildID, `{"guild_id":"`+guildID+`","announcement_id":"`+item.ID.String()+`"}`)
	}
	s.requireGuildCount(t, 0, "SELECT count(*) FROM messaging.notifications")
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE room IN ('lobby','parties:public','broadcast')")
}

func TestGuildAnnouncement_Access(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GAHEAD", 100)
	member := s.member(t, "GAREAD", 100)
	guest := s.guestActor(t)
	guild := s.membershipGuild(t, leader, `{"name":"會內消息","join_mode":"OPEN"}`)
	path := guild + "/announcements"
	missing := path + "/" + uuid.NewString()
	cases := []struct{ method, path, body string }{
		{http.MethodGet, path, ""},
		{http.MethodPost, path, `{"title":"集合","body_html":"公會大廳"}`},
		{http.MethodPatch, missing, `{"pinned":true}`},
		{http.MethodDelete, missing, ""},
	}
	for _, tc := range cases {
		t.Run(tc.method, func(t *testing.T) {
			r := s.membershipRequest(t, partyActor{}, tc.method, tc.path, tc.body, http.StatusUnauthorized)
			require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)
			r = s.membershipRequest(t, guest, tc.method, tc.path, tc.body, http.StatusForbidden)
			require.Equal(t, apperr.CodeAccessMemberRequired, problem(t, r).Code)
			r = s.membershipRequest(t, member, tc.method, tc.path, tc.body, http.StatusNotFound)
			require.Equal(t, "GUILD_NOT_FOUND", problem(t, r).Code)
		})
	}
	s.joinGuildAs(t, member, guild, "{}", "JOINED")
	for _, tc := range cases[1:] {
		r := s.membershipRequest(t, member, tc.method, tc.path, tc.body, http.StatusForbidden)
		require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
	}
	require.Empty(t, s.announcements(t, member, path))
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'guild.announcement.%'")
}

func TestGuildAnnouncement_OfficerAndGuildScope(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GAOWNER", 100)
	officer := s.member(t, "GASTAFF", 80)
	guild := s.membershipGuild(t, leader, `{"name":"山","join_mode":"OPEN"}`)
	other := s.membershipGuild(t, leader, `{"name":"海","join_mode":"OPEN"}`) + "/announcements"
	path := guild + "/announcements"
	s.joinGuildAs(t, officer, guild, "{}", "JOINED")
	officerID := s.membershipAccount(t, officer)
	rolePath := guild + "/members/" + officerID.String()
	s.membershipRequest(t, leader, http.MethodPatch, rolePath, `{"role":"OFFICER"}`, http.StatusNoContent)
	post := s.createAnnouncement(t, leader, path, `{"title":"標題","body_html":"內文"}`)
	target := path + "/" + post.ID.String()
	for _, body := range []string{
		`{"title":"標題","pinned":true}`,
		`{"body_html":"內文","pinned":true}`,
		`{"title":"改標題"}`,
	} {
		r := s.membershipRequest(t, officer, http.MethodPatch, target, body, http.StatusForbidden)
		require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
		r = s.membershipRequest(t, leader, http.MethodPatch, other+"/"+post.ID.String(), body, http.StatusNotFound)
		require.Equal(t, "GUILD_ANNOUNCEMENT_NOT_FOUND", problem(t, r).Code)
	}
	wrongGuild := s.membershipRequest(t, leader, http.MethodDelete, other+"/"+post.ID.String(), "", http.StatusNotFound)
	require.Equal(t, "GUILD_ANNOUNCEMENT_NOT_FOUND", problem(t, wrongGuild).Code)
	require.Empty(t, s.announcements(t, leader, other))
	require.Equal(t, []guildAnnouncement{post}, s.announcements(t, officer, path))
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'guild.announcement.%'")
	for _, body := range []string{`{"pinned":true}`, `{"pinned":false}`} {
		s.clk.Advance(time.Second)
		s.membershipRequest(t, officer, http.MethodPatch, target, body, http.StatusOK)
		post.Pinned, post.UpdatedAt = !post.Pinned, s.clk.Now().UTC()
		require.Equal(t, []guildAnnouncement{post}, s.announcements(t, leader, path))
	}
	s.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.announcement.updated' AND data->>'announcement_id'=$1", post.ID.String())

	mine := s.createAnnouncement(t, officer, path, `{"title":"通知","body_html":"集合","pinned":true}`)
	require.Equal(t, &officerID, mine.AuthorAccountID)
	require.True(t, mine.Pinned)
	checkEdit := func(r result, want guildAnnouncement) {
		t.Helper()
		var updated guildAnnouncement
		r.decode(t, &updated)
		require.Equal(t, want, updated)
		require.Equal(t, []guildAnnouncement{want, post}, s.announcements(t, leader, path))
	}
	target = path + "/" + mine.ID.String()
	s.clk.Advance(time.Second)
	mine.Title, mine.Pinned, mine.UpdatedAt = "改期", false, s.clk.Now().UTC()
	checkEdit(s.membershipRequest(t, officer, http.MethodPatch, target, `{"title":"改期","pinned":false}`, http.StatusOK), mine)
	s.membershipRequest(t, officer, http.MethodDelete, target, "", http.StatusNoContent)

	mine = s.createAnnouncement(t, officer, path, `{"title":"再次通知","body_html":"集合"}`)
	target = path + "/" + mine.ID.String()
	r := s.raceOnAccountLock(t, officer, func() result {
		response, _ := s.send(t, http.MethodPatch, target, randomIP(), officer.token, `{"title":"改期"}`)
		return response
	}, func() {
		s.membershipRequest(t, leader, http.MethodPatch, rolePath, `{"role":"MEMBER"}`, http.StatusNoContent)
	})
	require.Equal(t, http.StatusForbidden, r.status, string(r.body))
	require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
	require.Equal(t, []guildAnnouncement{mine, post}, s.announcements(t, officer, path))
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.announcement.updated' AND data->>'announcement_id'=$1", mine.ID.String())
	r = s.membershipRequest(t, officer, http.MethodDelete, target, "", http.StatusForbidden)
	require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
	require.Equal(t, []guildAnnouncement{mine, post}, s.announcements(t, officer, path))
	s.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.announcement.deleted' AND data->>'announcement_id'=$1", mine.ID.String())
	s.clk.Advance(time.Second)
	mine.Title, mine.UpdatedAt = "會長代改", s.clk.Now().UTC()
	checkEdit(s.membershipRequest(t, leader, http.MethodPatch, target, `{"title":"會長代改"}`, http.StatusOK), mine)
	s.membershipRequest(t, leader, http.MethodDelete, target, "", http.StatusNoContent)
}

func TestGuildAnnouncement_OfficerDelete(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GADLEAD", 100)
	officer := s.member(t, "GADSTAFF", 80)
	author := s.member(t, "GADAUTH", 80)
	guild := s.membershipGuild(t, leader, `{"name":"公告管理","join_mode":"OPEN"}`)
	for _, staff := range []partyActor{officer, author} {
		s.joinGuildAs(t, staff, guild, "{}", "JOINED")
		s.membershipRequest(t, leader, http.MethodPatch, guild+"/members/"+s.membershipAccount(t, staff).String(), `{"role":"OFFICER"}`, http.StatusNoContent)
	}
	path := guild + "/announcements"
	other := s.membershipGuild(t, officer, `{"name":"其他公會","join_mode":"OPEN"}`) + "/announcements"
	keep := s.createAnnouncement(t, leader, path, `{"title":"保留","body_html":"時間"}`)
	for _, tc := range []struct {
		writer        partyActor
		deletedAuthor bool
	}{{leader, false}, {author, false}, {author, true}} {
		post := s.createAnnouncement(t, tc.writer, path, `{"title":"通知","body_html":"地點","pinned":true}`)
		if tc.deletedAuthor {
			_, err := s.pool.Exec(t.Context(), "UPDATE guild.guild_announcements SET author_account_id=NULL WHERE guild_id=$1 AND id=$2", post.GuildID, post.ID)
			require.NoError(t, err)
			post.AuthorAccountID = nil
		}
		target := path + "/" + post.ID.String()
		r := s.membershipRequest(t, officer, http.MethodDelete, other+"/"+post.ID.String(), "", http.StatusNotFound)
		require.Equal(t, "GUILD_ANNOUNCEMENT_NOT_FOUND", problem(t, r).Code)
		r = s.membershipRequest(t, officer, http.MethodPatch, target, `{"title":"改標題"}`, http.StatusForbidden)
		require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
		require.Equal(t, []guildAnnouncement{post, keep}, s.announcements(t, leader, path))
		s.membershipRequest(t, officer, http.MethodDelete, target, "", http.StatusNoContent)
		r = s.membershipRequest(t, officer, http.MethodDelete, target, "", http.StatusNotFound)
		require.Equal(t, "GUILD_ANNOUNCEMENT_NOT_FOUND", problem(t, r).Code)
		require.Equal(t, []guildAnnouncement{keep}, s.announcements(t, leader, path))
		s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.announcement.deleted' AND room=$1 AND data->>'announcement_id'=$2", "guild:"+post.GuildID.String(), post.ID.String())
	}

	target := path + "/" + keep.ID.String()
	rolePath := guild + "/members/" + s.membershipAccount(t, officer).String()
	r := s.raceOnAccountLock(t, officer, func() result {
		response, _ := s.send(t, http.MethodDelete, target, randomIP(), officer.token, "")
		return response
	}, func() {
		s.membershipRequest(t, leader, http.MethodPatch, rolePath, `{"role":"MEMBER"}`, http.StatusNoContent)
	})
	require.Equal(t, http.StatusForbidden, r.status, string(r.body))
	require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
	s.membershipRequest(t, leader, http.MethodDelete, rolePath, "", http.StatusNoContent)
	r = s.membershipRequest(t, officer, http.MethodDelete, target, "", http.StatusNotFound)
	require.Equal(t, "GUILD_NOT_FOUND", problem(t, r).Code)
	require.Equal(t, []guildAnnouncement{keep}, s.announcements(t, leader, path))
	s.requireGuildCount(t, 3, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.announcement.deleted'")
}

// 重送公告寫入時依目前的成員資格決定能否取回原回應：降職仍可讀公告，離會後拿不到公告內容也不重做寫入。
func TestGuildAnnouncement_ReplayRequiresCurrentMembership(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GARPLEAD", 100)
	officer := s.member(t, "GARPSTAF", 80)
	guild := s.membershipGuild(t, leader, `{"name":"重送公告","join_mode":"OPEN"}`)
	s.joinGuildAs(t, officer, guild, "{}", "JOINED")
	rolePath := guild + "/members/" + s.membershipAccount(t, officer).String()
	s.membershipRequest(t, leader, http.MethodPatch, rolePath, `{"role":"OFFICER"}`, http.StatusNoContent)

	type request struct {
		method, path, key, body string
		status                  int
		original                []byte
	}
	path := guild + "/announcements"
	create := request{method: http.MethodPost, path: path, key: uuid.NewString(), body: `{"title":"秘密集合","body_html":"<p>只給會員</p>"}`}
	r := sendIdem(t, s, create.method, create.path, officer.token, create.key, create.body)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	create.status, create.original = r.status, r.body
	var item guildAnnouncement
	r.decode(t, &item)
	update := request{method: http.MethodPatch, path: path + "/" + item.ID.String(), key: uuid.NewString(), body: `{"title":"改到明天"}`}
	r = sendIdem(t, s, update.method, update.path, officer.token, update.key, update.body)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	update.status, update.original = r.status, r.body

	check := func(member bool) {
		t.Helper()
		for _, q := range []request{create, update} {
			r := sendIdem(t, s, q.method, q.path, officer.token, q.key, q.body)
			if member {
				require.Equal(t, q.status, r.status, "%s %s", q.method, r.body)
				require.Equal(t, "true", r.header.Get("Idempotent-Replayed"))
				require.Equal(t, q.original, r.body)
				continue
			}
			require.Equal(t, http.StatusNotFound, r.status, "%s %s", q.method, r.body)
			require.Empty(t, r.header.Get("Idempotent-Replayed"))
			require.Equal(t, "GUILD_NOT_FOUND", problem(t, r).Code)
			for _, secret := range []string{item.ID.String(), "秘密集合", "只給會員", "改到明天"} {
				require.NotContains(t, string(r.body), secret)
			}
		}
		s.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_announcements")
		s.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'guild.announcement.%'")
	}
	s.membershipRequest(t, leader, http.MethodPatch, rolePath, `{"role":"MEMBER"}`, http.StatusNoContent)
	check(true)
	s.membershipRequest(t, leader, http.MethodDelete, rolePath, "", http.StatusNoContent)
	check(false)
}

func TestGuildAnnouncement_LatestFiftyBeforePinning(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GALIST", 100)
	guild := s.membershipGuild(t, leader, `{"name":"近期公告","join_mode":"OPEN"}`)
	path := guild + "/announcements"
	// 最舊三則同時建立，依固定 ID 決定最後兩席及刪除後遞補的順序。
	guildID := strings.TrimPrefix(guild, "/guilds/")
	start := s.clk.Now()
	s.clk.Advance(time.Minute)
	_, err := s.pool.Exec(t.Context(), `INSERT INTO guild.guild_announcements
		(id, guild_id, title, body_html, pinned, author_account_id, created_at, updated_at)
		SELECT ('00000000-0000-4000-8000-'||lpad(i::text, 12, '0'))::uuid, $1, '第'||i||'則', '內容', true,
		       $2, $3::timestamptz + greatest(i-3, 0) * interval '1 second', $4
		FROM generate_series(1, 50) AS seq(i)`, guildID, s.membershipAccount(t, leader), start, s.clk.Now())
	require.NoError(t, err)
	before := s.announcements(t, leader, path)
	require.Len(t, before, 50)
	first := before[49]
	require.Equal(t, uuid.MustParse("00000000-0000-4000-8000-000000000001"), first.ID)
	last := s.createAnnouncement(t, leader, path, `{"title":"第51則","body_html":"內容"}`)
	target := path + "/" + last.ID.String()
	s.membershipRequest(t, leader, http.MethodPatch, target, `{"pinned":true}`, http.StatusOK)
	s.requireGuildCount(t, 51, "SELECT count(*) FROM guild.guild_announcements WHERE pinned")
	s.membershipRequest(t, leader, http.MethodPatch, target, `{"pinned":false}`, http.StatusOK)
	items := s.announcements(t, leader, path)
	require.Len(t, items, 50)
	require.Equal(t, "第50則", items[0].Title)
	require.Equal(t, "第3則", items[47].Title)
	require.Equal(t, "第2則", items[48].Title)
	require.Equal(t, first.CreatedAt, items[48].CreatedAt)
	require.Equal(t, last.ID, items[49].ID)
	require.False(t, items[49].Pinned)
	require.NotContains(t, items, first)

	s.membershipRequest(t, leader, http.MethodDelete, target, "", http.StatusNoContent)
	require.Equal(t, before, s.announcements(t, leader, path))
}

func TestGuildAnnouncement_Validation(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GAFORM", 100)
	path := s.membershipGuild(t, leader, `{"name":"公告格式","join_mode":"OPEN"}`) + "/announcements"
	title := strings.Repeat("字", 128)
	html := strings.Repeat("<b>字</b>", 2500)
	post := s.createAnnouncement(t, leader, path, `{"title":"`+title+`","body_html":"`+html+`"}`)
	// 原文未超過上限，但跳脫特殊字元後清洗結果多出 4 字。
	escaped := strings.Repeat("<b>字</b>", 2499) + "<b>&</b>"
	require.Equal(t, title, post.Title)
	require.Equal(t, html, post.BodyHTML)
	target := path + "/" + post.ID.String()
	for _, tc := range []struct{ name, method, url, body, code string }{
		{"缺少內文", http.MethodPost, path, `{"title":"集合"}`, apperr.CodeRequestValidationFailed},
		{"空白標題", http.MethodPost, path, `{"title":"　 ","body_html":"集合"}`, "GUILD_INVALID"},
		{"新增內文含零字元", http.MethodPost, path, `{"title":"通知","body_html":"<p>今晚\u0000集合</p>"}`, "GUILD_INVALID"},
		{"清洗後為空", http.MethodPost, path, `{"title":"集合","body_html":"<script>忽略</script><p>&nbsp;</p>"}`, "GUILD_INVALID"},
		{"建立置頂空值", http.MethodPost, path, `{"title":"集合","body_html":"集合","pinned":null}`, "GUILD_INVALID"},
		{"空物件", http.MethodPatch, target, "{}", "GUILD_INVALID"},
		{"標題空值", http.MethodPatch, target, `{"title":null}`, "GUILD_INVALID"},
		{"內文空值", http.MethodPatch, target, `{"body_html":null}`, "GUILD_INVALID"},
		{"編輯內文含零字元", http.MethodPatch, target, `{"body_html":"<p>明天\u0000集合</p>","pinned":true}`, "GUILD_INVALID"},
		{"置頂空值", http.MethodPatch, target, `{"pinned":null}`, "GUILD_INVALID"},
		{"部分欄位無效", http.MethodPatch, target, `{"pinned":true,"body_html":"<p></p>"}`, "GUILD_INVALID"},
		{"可見文字過長", http.MethodPatch, target, `{"body_html":"` + strings.Repeat("字", 10001) + `"}`, "GUILD_INVALID"},
		{"清洗後 HTML 過長", http.MethodPatch, target, `{"body_html":"` + escaped + `"}`, "GUILD_INVALID"},
		{"新增原文過長", http.MethodPost, path, `{"title":"集合","body_html":"<script>` + html + `</script><p>集合</p>"}`, apperr.CodeRequestValidationFailed},
		{"編輯原文過長", http.MethodPatch, target, `{"body_html":"<script>` + html + `</script><p>集合</p>"}`, apperr.CodeRequestValidationFailed},
		{"無效路徑", http.MethodDelete, path + "/bad", "", apperr.CodeRequestValidationFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := s.membershipRequest(t, leader, tc.method, tc.url, tc.body, http.StatusBadRequest)
			require.Equal(t, tc.code, problem(t, r).Code)
		})
	}
	require.Equal(t, []guildAnnouncement{post}, s.announcements(t, leader, path))
	s.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'guild.announcement.%'")
}
