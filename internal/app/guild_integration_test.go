//go:build integration

// 用途：guild API 與即時房間的端到端測試（需要真的 PostgreSQL 與 Redis）：
// 驗證建會、權限、HTML 白名單清洗、三態更新、解散、列表搜尋／篩選／分頁、幹部顯示名稱順序，
// 以及 WebSocket 訂閱權限與解散後的即時撤銷。

package app_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

type guildOfficerResp struct {
	AccountID   uuid.UUID `json:"account_id"`
	Role        string    `json:"role"`
	DisplayName *string   `json:"display_name"`
	JoinedAt    time.Time `json:"joined_at"`
}

type guildDetailResp struct {
	ID              uuid.UUID          `json:"id"`
	Name            string             `json:"name"`
	DescriptionHTML *string            `json:"description_html"`
	IconVersion     *string            `json:"icon_version"`
	JoinMode        string             `json:"join_mode"`
	Capacity        *int32             `json:"capacity"`
	MinLevel        int16              `json:"min_level"`
	MemberCount     int32              `json:"member_count"`
	CreatedBy       *uuid.UUID         `json:"created_by"`
	CreatedAt       time.Time          `json:"created_at"`
	UpdatedAt       time.Time          `json:"updated_at"`
	Officers        []guildOfficerResp `json:"officers"`
	MyRole          *string            `json:"my_role"`
}

func TestGuildHTTP_CreateUpdateDisbandAndValidation(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GLDH1", 90)
	other := s.member(t, "GLDH2", 80)
	guest := s.guestActor(t)

	// 1. 匿名與訪客呼叫 POST /guilds 被拒絕。
	r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), "", `{"name":"測試","join_mode":"OPEN"}`)
	require.Equal(t, http.StatusUnauthorized, r.status)
	require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)

	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), guest.token, `{"name":"測試","join_mode":"OPEN"}`)
	require.Equal(t, http.StatusForbidden, r.status)
	require.Equal(t, apperr.CodeAccessMemberRequired, problem(t, r).Code)

	// 2. 驗證失敗（缺密碼、不合法協定、含控制字元與 NUL 位元組）回 400 且不寫入資料庫。
	for _, body := range []string{
		`{"name":"密碼缺密碼","join_mode":"PASSWORD"}`,
		`{"name":"壞網址","join_mode":"OPEN","icon_url":"http://example.com/a.png"}`,
		`{"name":"壞網址2","join_mode":"OPEN","icon_url":"javascript:alert(1)"}`,
		`{"name":"公會\u0000名","join_mode":"OPEN"}`,
	} {
		r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, body)
		require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	}
	var guildRows int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM guild.guilds`).Scan(&guildRows))
	require.Zero(t, guildRows)

	// 3. 建立 OPEN 公會並清洗 XSS。
	r, _ = s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token,
		`{"name":" 聖光十字軍 ","description_html":"<script>alert(1)</script><p>歡迎<strong>加入</strong></p>","join_mode":"OPEN","min_level":30}`)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	require.NotContains(t, string(r.body), "password_hash")

	var detail guildDetailResp
	r.decode(t, &detail)
	require.Equal(t, "聖光十字軍", detail.Name)
	require.NotNil(t, detail.DescriptionHTML)
	require.Equal(t, "<p>歡迎<strong>加入</strong></p>", *detail.DescriptionHTML)
	require.Equal(t, int32(1), detail.MemberCount)
	require.NotNil(t, detail.MyRole)
	require.Equal(t, "LEADER", *detail.MyRole)
	require.Len(t, detail.Officers, 1)
	require.Equal(t, "LEADER", detail.Officers[0].Role)
	require.NotNil(t, detail.Officers[0].DisplayName)
	require.Equal(t, "玩家GLDH1", *detail.Officers[0].DisplayName)

	var createdEventCount int
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.created' AND data->>'guild_id' = $1`,
		detail.ID.String()).Scan(&createdEventCount))
	require.Equal(t, 1, createdEventCount)

	// 非成員看詳情時 my_role 為 null。
	r, _ = s.send(t, http.MethodGet, "/guilds/"+detail.ID.String(), randomIP(), other.token, "")
	require.Equal(t, http.StatusOK, r.status)
	var otherView guildDetailResp
	r.decode(t, &otherView)
	require.Nil(t, otherView.MyRole)

	// 4. 非會長（一般非成員及非成員管理員）不得更新或解散。
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+detail.ID.String(), randomIP(), other.token, `{"name":"劫持"}`)
	require.Equal(t, http.StatusNotFound, r.status)
	r, _ = s.send(t, http.MethodDelete, "/guilds/"+detail.ID.String(), randomIP(), other.token, "")
	require.Equal(t, http.StatusNotFound, r.status)

	var otherAccID uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT account_id FROM identity.characters WHERE id = $1`, other.characterID).Scan(&otherAccID))
	_, err := s.pool.Exec(t.Context(), `UPDATE identity.accounts SET is_admin = true WHERE id = $1`, otherAccID)
	require.NoError(t, err)
	s.container.Identity.ForgetAccountSessions(otherAccID)
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+detail.ID.String(), randomIP(), other.token, `{"name":"管理員越權"}`)
	require.Equal(t, http.StatusNotFound, r.status)
	r, _ = s.send(t, http.MethodDelete, "/guilds/"+detail.ID.String(), randomIP(), other.token, "")
	require.Equal(t, http.StatusNotFound, r.status)

	// 5. 三態部分更新：切入 PASSWORD、維持原值、空白描述清空、capacity 0 轉 null。
	s.clk.Advance(time.Minute)
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+detail.ID.String(), randomIP(), leader.token,
		`{"join_mode":"PASSWORD","password":"secret","description_html":"<p>   <br></p>","capacity":0}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.NotContains(t, string(r.body), "password_hash")
	require.NotContains(t, string(r.body), "secret")
	r.decode(t, &detail)
	require.Equal(t, "PASSWORD", detail.JoinMode)
	require.Nil(t, detail.DescriptionHTML)
	require.Nil(t, detail.Capacity)

	var updatedEventCount int
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.outbox_events WHERE type = 'guild.updated' AND data->>'guild_id' = $1`,
		detail.ID.String()).Scan(&updatedEventCount))
	require.Equal(t, 1, updatedEventCount)

	// 維持 PASSWORD 模式時傳入 password: null 或空字串必須被拒絕，不得靜默沿用原密碼。
	for _, body := range []string{`{"password":null}`, `{"password":""}`} {
		r, _ = s.send(t, http.MethodPatch, "/guilds/"+detail.ID.String(), randomIP(), leader.token, body)
		require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
		require.Equal(t, domain.ErrPasswordRequired.Code, problem(t, r).Code)
	}
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+detail.ID.String(), randomIP(), leader.token, `{"name":"公會\u0000名"}`)
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	require.Equal(t, domain.ErrInvalid.Code, problem(t, r).Code)

	// 切離 PASSWORD 模式時不可帶密碼，傳 null 或省略則可清除密碼並切換成功。
	r, _ = s.send(t, http.MethodPatch, "/guilds/"+detail.ID.String(), randomIP(), leader.token,
		`{"join_mode":"OPEN","password":"secret"}`)
	require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
	require.Equal(t, domain.ErrInvalid.Code, problem(t, r).Code)

	r, _ = s.send(t, http.MethodPatch, "/guilds/"+detail.ID.String(), randomIP(), leader.token,
		`{"join_mode":"OPEN","password":null}`)
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r.decode(t, &detail)
	require.Equal(t, "OPEN", detail.JoinMode)
	var storedPasswordHash *string
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT password_hash FROM guild.guilds WHERE id = $1`, detail.ID).Scan(&storedPasswordHash))
	require.Nil(t, storedPasswordHash)

	// 6. 會長解散後，列表不再出現、詳情回 404、重複解散回 404。
	r, _ = s.send(t, http.MethodDelete, "/guilds/"+detail.ID.String(), randomIP(), leader.token, "")
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))

	r, _ = s.send(t, http.MethodGet, "/guilds/"+detail.ID.String(), randomIP(), leader.token, "")
	require.Equal(t, http.StatusNotFound, r.status)
	require.Equal(t, domain.ErrNotFound.Code, problem(t, r).Code)

	r, _ = s.send(t, http.MethodGet, "/guilds", randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))

	r, _ = s.send(t, http.MethodDelete, "/guilds/"+detail.ID.String(), randomIP(), leader.token, "")
	require.Equal(t, http.StatusNotFound, r.status)
}

func TestGuildHTTP_ListSearchFilterPaginationAndOfficerDisplayName(t *testing.T) {
	s := newIdentityServer(t)
	creator := s.member(t, "LIST1", 50)

	// 為創會帳號建立另一個等級較高的非主角色，驗證顯示名稱優先取「主角色 -> 等級高 -> 建立早」。
	r, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), creator.token,
		`{"player_code":"TEST0035","code":"LISTALT","name":"高等等分身","job_class_id":100,"level":200}`)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))

	createGuild := func(name, mode, pw string) uuid.UUID {
		t.Helper()
		body := `{"name":` + jsonQuote(name) + `,"join_mode":` + jsonQuote(mode)
		if pw != "" {
			body += `,"password":` + jsonQuote(pw)
		}
		body += `}`
		res, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), creator.token, body)
		require.Equal(t, http.StatusCreated, res.status, string(res.body))
		var d guildDetailResp
		res.decode(t, &d)
		return d.ID
	}

	g1 := createGuild("楓葉_100%騎士團", "OPEN", "")
	s.clk.Advance(time.Minute)
	g2 := createGuild("藍寶冒險團", "APPROVAL", "")
	s.clk.Advance(time.Minute)
	g3 := createGuild("楓葉守護者", "PASSWORD", "pass")

	// 幹部顯示名稱仍為主角色「玩家LIST1」，非等級較高的分身。
	r, _ = s.send(t, http.MethodGet, "/guilds/"+g1.String(), randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status)
	var d1 guildDetailResp
	r.decode(t, &d1)
	require.Equal(t, "玩家LIST1", *d1.Officers[0].DisplayName)

	// ?q= 必須跳脫 % 與 _，不把 % 當萬用字元；?join_mode= 篩選正確。
	type listResp struct {
		Items      []map[string]any `json:"items"`
		NextCursor *string          `json:"next_cursor"`
	}
	r, _ = s.send(t, http.MethodGet, "/guilds?q="+url.QueryEscape("_100%"), randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var l1 listResp
	r.decode(t, &l1)
	require.Len(t, l1.Items, 1)
	require.Equal(t, g1.String(), l1.Items[0]["id"])

	r, _ = s.send(t, http.MethodGet, "/guilds?join_mode=APPROVAL", randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status)
	var l2 listResp
	r.decode(t, &l2)
	require.Len(t, l2.Items, 1)
	require.Equal(t, g2.String(), l2.Items[0]["id"])

	// 搜尋字串含 NUL 位元組、控制字元或無效 UTF-8 時回 400，不得觸發 PostgreSQL UTF-8 錯誤回 500。
	for _, rawQ := range []string{"%00", "abc%00", "a%0Ab", "%FF"} {
		r, _ = s.send(t, http.MethodGet, "/guilds?q="+rawQ, randomIP(), "", "")
		require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
		require.Equal(t, apperr.CodeRequestValidationFailed, problem(t, r).Code)
	}

	// Keyset 分頁依 created_at DESC 順序（g3 -> g2 -> g1）。
	r, _ = s.send(t, http.MethodGet, "/guilds?limit=2", randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status)
	var p1 listResp
	r.decode(t, &p1)
	require.Len(t, p1.Items, 2)
	require.Equal(t, g3.String(), p1.Items[0]["id"])
	require.Equal(t, g2.String(), p1.Items[1]["id"])
	require.NotNil(t, p1.NextCursor)
	for _, it := range p1.Items {
		require.NotContains(t, it, "password_hash")
	}

	r, _ = s.send(t, http.MethodGet, "/guilds?limit=2&cursor="+url.QueryEscape(*p1.NextCursor), randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status)
	var p2 listResp
	r.decode(t, &p2)
	require.Len(t, p2.Items, 1)
	require.Equal(t, g1.String(), p2.Items[0]["id"])
	require.Nil(t, p2.NextCursor)
}

func TestGuildWS_RoomAuthorizationAndRevocationOnDisband(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "GWSLD", 80)
	member := s.member(t, "GWSMB", 70)
	outsider := s.member(t, "GWSOT", 60)

	r, _ := s.send(t, http.MethodPost, "/guilds", randomIP(), leader.token, `{"name":"WS公會","join_mode":"OPEN"}`)
	require.Equal(t, http.StatusCreated, r.status)
	var created guildDetailResp
	r.decode(t, &created)

	// 取得 member 帳號 ID 並直接寫入一般成員紀錄，以驗證一般成員的房間訂閱與撤銷。
	var memberAccID uuid.UUID
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT account_id FROM identity.characters WHERE id = $1`, member.characterID).Scan(&memberAccID))
	_, err := s.pool.Exec(t.Context(), `INSERT INTO guild.guild_members (guild_id, account_id, role, joined_at) VALUES ($1, $2, 'MEMBER', $3)`,
		created.ID, memberAccID, s.clk.Now())
	require.NoError(t, err)

	wsLeader := dialTestWS(t, s.srv, leader.token)
	wsMember := dialTestWS(t, s.srv, member.token)
	wsOutsider := dialTestWS(t, s.srv, outsider.token)
	// 只啟動 WebSocket gateway，不啟動 outbox 派送者，驗證解散時由撤銷快速通道立即送達。
	const withOutboxDispatcher = false
	startGatewayAndOutbox(t, s.container, withOutboxDispatcher)
	for _, conn := range []*websocket.Conn{wsLeader, wsMember, wsOutsider} {
		readWSUntil(t, conn, func(e realtime.WireEvent) bool { return e.Type == realtime.EventSystemResync })
	}

	subscribe := func(tokenWS *websocket.Conn, room string, wantAllowed bool) {
		t.Helper()
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		resp := lobbyWSCall(t, ctx, tokenWS, map[string]string{"op": "subscribe", "ref": "sub", "room": room})
		if wantAllowed {
			require.Equal(t, "ack", resp.Op, room)
			return
		}
		require.Equal(t, "ACCESS_FORBIDDEN", resp.Code, room)
	}

	guildRoom := realtime.GuildRoom(created.ID)
	officersRoom := realtime.GuildOfficersRoom(created.ID)

	subscribe(wsLeader, guildRoom, true)
	subscribe(wsLeader, officersRoom, true)
	subscribe(wsMember, guildRoom, true)
	subscribe(wsMember, officersRoom, false)
	subscribe(wsOutsider, guildRoom, false)
	subscribe(wsOutsider, officersRoom, false)

	// 解散公會後，會長與一般成員均立即收到 subscription.revoked，且無法再訂閱。
	r, _ = s.send(t, http.MethodDelete, "/guilds/"+created.ID.String(), randomIP(), leader.token, "")
	require.Equal(t, http.StatusNoContent, r.status)

	for _, conn := range []*websocket.Conn{wsLeader, wsMember} {
		ev := readWSUntil(t, conn, func(e realtime.WireEvent) bool {
			return e.Type == realtime.EventSubscriptionRevoked
		})
		var rev realtime.SubscriptionRevoked
		require.NoError(t, json.Unmarshal(ev.Data, &rev))
		require.True(t, rev.Matches(guildRoom))
		require.True(t, rev.Matches(officersRoom))
	}

	// outbox 派送者未啟動時紀錄仍未標記已發布，確認 WS 是由 commit 後直接發布的撤銷快速通道送達。
	var pendingRevocations int
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.outbox_events WHERE type = 'subscription.revoked' AND published_at IS NULL`).Scan(&pendingRevocations))
	require.Equal(t, 2, pendingRevocations)

	subscribe(wsLeader, guildRoom, false)
	subscribe(wsMember, guildRoom, false)
}

func jsonQuote(s string) string {
	b, _ := json.Marshal(strings.Clone(s))
	return string(b)
}
