//go:build integration

// 用途：隊伍端到端整合測試（需要真的 PostgreSQL 與 Redis），涵蓋建立、詳情遮罩、列表篩選與分頁、
// 密碼驗證與限流退還、活動排他、訪客限制，以及 parties.changed 事件寫入 outbox。

package app_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// partyActor 是測試用的登入者：session token 與角色 ID。
type partyActor struct {
	token       string
	characterID uuid.UUID
}

// testAccountName 讓測試沿用簡短的角色標籤，不足 4 碼時補成合法的註冊帳號。
func testAccountName(label string) string {
	if len(label) < 4 {
		return "ACCT" + label
	}
	return label
}

// testPINHash 是測試會員共用的 PIN 1234 雜湊。啟用競態檢查時計算很慢，每個測試程序只算一次。
var testPINHash = sync.OnceValues(func() (string, error) { return crypto.HashPIN("1234", testPINPepper) })

// member 直接寫入測試會員與主角色，再以免 PIN 用例登入，測試伺服器不會因此開放開發路由。
// 同一標籤再次呼叫時登入原會員。
func (s identityServer) member(t *testing.T, label string, level int) partyActor {
	t.Helper()
	hash, err := testPINHash()
	require.NoError(t, err)
	// 與正式程式一樣使用依時間遞增的 ID，測試會依此判斷建立順序。
	accountID, err := uuid.NewV7()
	require.NoError(t, err)
	characterID, err := uuid.NewV7()
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(), `WITH acc AS (
			INSERT INTO identity.accounts (id, kind, account_name, pin_hash, created_at)
			VALUES ($1, 'MEMBER', $2, $3, $4)
			ON CONFLICT (account_name) WHERE account_name IS NOT NULL DO NOTHING RETURNING id)
		INSERT INTO identity.characters (id, account_id, player_code, name, job_class_id, level, is_primary, created_at, updated_at)
		SELECT $5, id, $6, $7, 100, $8, true, $4, $4 FROM acc`,
		accountID, testAccountName(label), hash, s.clk.Now(),
		characterID, fmt.Sprintf("%X", characterID[12:]), "玩家"+label, level)
	require.NoError(t, err)
	m := identity.New(identity.Deps{
		Pool: s.pool, Tx: s.container.Tx, Redis: s.container.Redis, Clock: s.clk, Logger: s.container.Logger,
		PINPepper: testPINPepper, AllowDevSessions: true,
	})
	res, err := m.CreateDevSession(t.Context(), principal.Principal{}, identity.CreateDevSessionInput{AccountName: testAccountName(label)})
	require.NoError(t, err)
	return partyActor{token: res.Token, characterID: res.Character.ID}
}

// quickLoginMember 走正式的註冊與建立角色流程。
func (s identityServer) quickLoginMember(t *testing.T, label string, level int) partyActor {
	t.Helper()
	return s.registerWithCharacter(t, testAccountName(label), fmt.Sprintf(
		`{"player_code":%q,"name":"玩家%s","job_class_id":100,"level":%d}`, uuid.NewString()[:8], label, level))
}

// registerWithCharacter 註冊 PIN 為 1234 的會員，再以 character 建立第一隻角色。
func (s identityServer) registerWithCharacter(t *testing.T, accountName, character string) partyActor {
	t.Helper()
	token := s.registerAccount(t, accountName)
	r, _ := s.send(t, http.MethodPost, "/me/characters", randomIP(), token, character)
	require.Equal(t, http.StatusCreated, r.status, string(r.body))
	var ch struct {
		ID uuid.UUID `json:"id"`
	}
	r.decode(t, &ch)
	require.NotEqual(t, uuid.Nil, ch.ID)
	return partyActor{token: token, characterID: ch.ID}
}

// playerCode 讀取角色目前的玩家代碼，供比對公開資料。
func (s identityServer) playerCode(t *testing.T, characterID uuid.UUID) string {
	t.Helper()
	var code string
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT player_code FROM identity.characters WHERE id=$1`, characterID).Scan(&code))
	return code
}

func (s identityServer) loginExistingMember(t *testing.T, label string) partyActor {
	t.Helper()
	r, token := s.quickLogin(t, "", fmt.Sprintf(`{"intent":"login","account_name":%q,"pin":"1234"}`, testAccountName(label)))
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var body accountLoginBody
	r.decode(t, &body)
	require.NotNil(t, body.Character)
	return partyActor{token: token, characterID: body.Character.ID}
}

func TestMemberFixture_IndependentMembersWithoutQuickLogin(t *testing.T) {
	s := newIdentityServer(t)
	first := s.member(t, "FXFIRST", 67)
	second := s.member(t, "FXSECOND", 89)
	profile := func(actor partyActor, label string, level int16) uuid.UUID {
		t.Helper()
		p, err := s.container.Identity.Resolve(t.Context(), actor.token)
		require.NoError(t, err)
		me, err := s.container.Identity.GetMe(t.Context(), p)
		require.NoError(t, err)
		require.True(t, p.IsMember())
		require.True(t, me.HasPIN)
		require.Equal(t, &label, me.AccountName)
		require.False(t, me.HasDiscord)
		require.NotNil(t, me.Character)
		require.Equal(t, actor.characterID, me.Character.ID)
		require.NotNil(t, me.Character.PlayerCode)
		require.Equal(t, "玩家"+label, me.Character.Name)
		require.Equal(t, int16(100), me.Character.JobClassID)
		require.Equal(t, level, me.Character.Level)
		return me.AccountID
	}
	require.NotEqual(t, first.characterID, second.characterID)
	require.NotEqual(t, profile(first, "FXFIRST", 67), profile(second, "FXSECOND", 89))
}

func (s identityServer) guestActor(t *testing.T) partyActor {
	t.Helper()
	token := s.guest(t)
	r, _ := s.send(t, http.MethodGet, "/me", randomIP(), token, "")
	var body struct {
		Character struct {
			ID uuid.UUID `json:"id"`
		} `json:"character"`
	}
	r.decode(t, &body)
	return partyActor{token: token, characterID: body.Character.ID}
}

// firstRaidTargetID 取得參照資料裡第一個 BOSS 目標的 ID。
func (s identityServer) firstRaidTargetID(t *testing.T) string {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, "/catalog/raid-targets?kind=BOSS", randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status)
	var body struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}
	r.decode(t, &body)
	require.NotEmpty(t, body.Items)
	return body.Items[0].ID
}

type partyBody struct {
	ID      uuid.UUID `json:"id"`
	Status  string    `json:"status"`
	Channel *string   `json:"channel"`
	// Password 只有管理者拿得到。
	Password *string `json:"password"`
	Revision int64   `json:"revision"`
	Viewer   struct {
		IsMember              bool `json:"is_member"`
		IsManager             bool `json:"is_manager"`
		IsVisitor             bool `json:"is_visitor"`
		HasPendingApplication bool `json:"has_pending_application"`
	} `json:"viewer"`
	Target struct {
		Name string `json:"name"`
	} `json:"target"`
	Slots []struct {
		ID          uuid.UUID `json:"id"`
		SlotOrder   int       `json:"slot_order"`
		IsOpen      bool      `json:"is_open"`
		JobClassIDs []int     `json:"job_class_ids"`
		MinLevel    *int      `json:"min_level"`
		Note        string    `json:"note"`
		Member      *struct {
			MemberID         uuid.UUID `json:"member_id"`
			PlaceholderLabel *string   `json:"placeholder_label"`
			JoinedAt         time.Time `json:"joined_at"`
			Role             string    `json:"role"`
			Character        struct {
				ID uuid.UUID `json:"id"`
			} `json:"character"`
		} `json:"member"`
	} `json:"slots"`
}

// createBody 組出建立隊伍的 JSON：extra 是要覆蓋或追加的欄位（已是 JSON 片段，例如 `"title":"x"`）。
func createBody(leader uuid.UUID, raid string, extra ...string) string {
	base := map[string]string{
		"leader_character_id": fmt.Sprintf("%q", leader),
		"kind":                `"STANDARD"`,
		"scope":               `"PUBLIC"`,
		"type":                `"BOSS"`,
		"target_raid_id":      fmt.Sprintf("%q", raid),
		"title":               `"週末練王"`,
		"slots":               `[{},{"job_class_ids":[100],"min_level":50,"max_level":100}]`,
	}
	for _, e := range extra {
		k, v, _ := strings.Cut(e, ":")
		if v == "-" { // 以 "key":- 移除預設欄位
			delete(base, strings.Trim(k, `"`))
			continue
		}
		base[strings.Trim(k, `"`)] = v
	}
	parts := make([]string, 0, len(base))
	for k, v := range base {
		parts = append(parts, fmt.Sprintf("%q:%s", k, v))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

func (s identityServer) createParty(t *testing.T, a partyActor, body string, wantStatus int) (partyBody, result) {
	t.Helper()
	r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), a.token, body)
	require.Equal(t, wantStatus, r.status, string(r.body))
	var pb partyBody
	if wantStatus == http.StatusCreated {
		r.decode(t, &pb)
	}
	return pb, r
}

func TestPartyAPI_AnonymousAccess(t *testing.T) {
	s := newIdentityServer(t)

	r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), "", `{}`)
	require.Equal(t, http.StatusUnauthorized, r.status)

	r, _ = s.send(t, http.MethodGet, "/parties", randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status)
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))

	r, _ = s.send(t, http.MethodGet, "/parties?mine=true", randomIP(), "", "")
	require.Equal(t, http.StatusUnauthorized, r.status, "我的隊伍需要 session")

	r, _ = s.send(t, http.MethodGet, "/parties/"+uuid.NewString(), randomIP(), "", "")
	require.Equal(t, http.StatusNotFound, r.status)
	require.Equal(t, "PARTY_NOT_FOUND", problem(t, r).Code)

	r, _ = s.send(t, http.MethodPost, "/parties/"+uuid.NewString()+"/password-checks", randomIP(), "", `{"password":"1"}`)
	require.Equal(t, http.StatusUnauthorized, r.status)
}

func TestPartyAPI_CreateAndViewDetail(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYLEAD1", 80)

	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"note":"歡迎新手"`, `"channel":"12"`), http.StatusCreated)

	require.Equal(t, "RECRUITING", created.Status)
	require.EqualValues(t, 1, created.Revision)
	require.True(t, created.Viewer.IsMember)
	require.True(t, created.Viewer.IsManager)
	require.NotEmpty(t, created.Target.Name)
	require.Len(t, created.Slots, 2)
	require.Equal(t, "LEADER", created.Slots[0].Member.Role, "建隊時隊長佔第一格")
	require.Equal(t, leader.characterID, created.Slots[0].Member.Character.ID)
	require.Nil(t, created.Slots[1].Member)
	require.Empty(t, created.Slots[0].JobClassIDs)
	require.Equal(t, []int{100}, created.Slots[1].JobClassIDs)
	require.NotNil(t, created.Channel, "隊長看得到頻道")

	// 公開開放房的匿名檢視者看得到頻道。
	r, _ := s.send(t, http.MethodGet, "/parties/"+created.ID.String(), randomIP(), "", "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var anon partyBody
	r.decode(t, &anon)
	require.Equal(t, created.ID, anon.ID)
	require.NotNil(t, anon.Channel)
	require.Equal(t, "12", *anon.Channel)
	require.False(t, anon.Viewer.IsMember)
	require.False(t, anon.Viewer.IsManager)

	// 一般登入者同樣看得到頻道。
	other := s.member(t, "PTYOTHR1", 60)
	r, _ = s.send(t, http.MethodGet, "/parties/"+created.ID.String(), randomIP(), other.token, "")
	require.Equal(t, http.StatusOK, r.status)
	var seen partyBody
	r.decode(t, &seen)
	require.NotNil(t, seen.Channel)
	require.Equal(t, "12", *seen.Channel)

	// 建立時寫入 parties.changed。
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.outbox_events WHERE type = 'parties.changed' AND room = 'parties:public' AND data->>'party_id' = $1`,
		created.ID.String()).Scan(&n))
	require.Equal(t, 1, n)
}

func TestPartyAPI_CreateValidationAndOwnership(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYVAL01", 80)
	other := s.member(t, "PTYVAL02", 80)

	// 輸入錯誤：欄位明細與錯誤碼。
	for name, tc := range map[string]struct {
		extra []string
		field string
	}{
		"沒有席位":     {[]string{`"slots":[]`}, "slots"},
		"席位超過上限":   {[]string{`"slots":[{},{},{},{},{},{},{}]`}, "slots"},
		"標題空白":     {[]string{`"title":"  "`}, "title"},
		"公會隊伍缺少公會": {[]string{`"scope":"GUILD"`}, "guild_id"},
		"職業不存在":    {[]string{`"slots":[{"job_class_ids":[9999]}]`}, "slots[0].job_class_ids"},
		"目標類型不符":   {[]string{`"type":"GROUP"`}, "target"},
		"種類不正確":    {[]string{`"kind":"FOO"`}, "kind"},
		"範圍不正確":    {[]string{`"scope":"FOO"`}, "scope"},
		"類型不正確":    {[]string{`"type":"FOO"`}, "type"},
	} {
		t.Run(name, func(t *testing.T) {
			r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), leader.token, createBody(leader.characterID, raid, tc.extra...))
			require.GreaterOrEqual(t, r.status, 400, string(r.body))
			require.Less(t, r.status, 500)
			p := problem(t, r)
			require.Equal(t, "PARTY_INVALID", p.Code)
			var fields []string
			for _, f := range p.Errors {
				fields = append(fields, f.Field)
			}
			require.Contains(t, fields, tc.field)
		})
	}

	// 別人的角色不能當隊長，也不透露是否存在。
	r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), leader.token, createBody(other.characterID, raid))
	require.Equal(t, http.StatusNotFound, r.status, string(r.body))
	require.Equal(t, "IDENTITY_CHARACTER_NOT_FOUND", problem(t, r).Code)

	// 驗證失敗不會留下資料。
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.parties`).Scan(&n))
	require.Zero(t, n)
}

func TestPartyAPI_ActivityExclusiveAndGuests(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYEXC01", 80)
	future := s.clk.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)

	first, _ := s.createParty(t, leader, createBody(leader.characterID, raid), http.StatusCreated)

	// 同一角色不能同時領導第二個即時隊伍，第一個隊伍不受影響。
	_, r := s.createParty(t, leader, createBody(leader.characterID, raid, `"title":"第二隊"`), http.StatusConflict)
	require.Equal(t, "PARTY_ACTIVITY_CONFLICT", problem(t, r).Code)
	var n int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.parties`).Scan(&n))
	require.Equal(t, 1, n)

	// 預約隊伍不佔用活動排他，可以並存。
	scheduled, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"scheduled_at":"`+future+`"`), http.StatusCreated)
	require.NotEqual(t, first.ID, scheduled.ID)
	var exclusive bool
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT exclusive FROM party.party_members WHERE party_id = $1`, scheduled.ID).Scan(&exclusive))
	require.False(t, exclusive)

	// 訪客：可以建立公開即時隊伍，不能建立預約隊伍。
	guest := s.guestActor(t)
	_, r = s.createParty(t, guest, createBody(guest.characterID, raid, `"scheduled_at":"`+future+`"`), http.StatusForbidden)
	require.Equal(t, "PARTY_GUEST_NOT_ALLOWED", problem(t, r).Code)
	s.createParty(t, guest, createBody(guest.characterID, raid), http.StatusCreated)

	// 過去的預約時間是輸入錯誤。
	other := s.member(t, "PTYEXC02", 80)
	past := s.clk.Now().Add(-time.Hour).UTC().Format(time.RFC3339)
	r, _ = s.send(t, http.MethodPost, "/parties", randomIP(), other.token, createBody(other.characterID, raid, `"scheduled_at":"`+past+`"`))
	require.Equal(t, "PARTY_INVALID", problem(t, r).Code)
}

func TestPartyAPI_PasswordFlow(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYPWD01", 80)
	visitor := s.member(t, "PTYPWD02", 60)

	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"requires_password":true`, `"password":"s3cr3t"`, `"channel":"77"`), http.StatusCreated)

	// 建立回應不帶明文密碼（帶冪等鍵時回應會被存進資料庫）；隊長用 GET 詳情看得到密碼，明文不在資料庫裡。
	require.Nil(t, created.Password)
	r0, _ := s.send(t, http.MethodGet, "/parties/"+created.ID.String(), randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, r0.status)
	var asLeader partyBody
	r0.decode(t, &asLeader)
	require.NotNil(t, asLeader.Password)
	require.Equal(t, "s3cr3t", *asLeader.Password)
	var cipher []byte
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT password_ciphertext FROM party.parties WHERE id = $1`, created.ID).Scan(&cipher))
	require.NotContains(t, string(cipher), "s3cr3t")

	// 非成員、匿名都被擋下，列表仍顯示有密碼。
	path := "/parties/" + created.ID.String()
	for _, tok := range []string{"", visitor.token} {
		r, _ := s.send(t, http.MethodGet, path, randomIP(), tok, "")
		require.Equal(t, http.StatusForbidden, r.status)
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, r).Code)
	}
	list, _ := s.send(t, http.MethodGet, "/parties", randomIP(), "", "")
	require.Contains(t, string(list.body), `"requires_password":true`)
	require.NotContains(t, string(list.body), "s3cr3t")

	// 密碼錯誤、隊伍沒有密碼。
	r, _ := s.send(t, http.MethodPost, path+"/password-checks", randomIP(), visitor.token, `{"password":"nope"}`)
	require.Equal(t, http.StatusForbidden, r.status)
	require.Equal(t, "PARTY_PASSWORD_INCORRECT", problem(t, r).Code)

	// 密碼正確：授權後可以檢視，但不是成員，仍看不到頻道與密碼。
	r, _ = s.send(t, http.MethodPost, path+"/password-checks", randomIP(), visitor.token, `{"password":"s3cr3t"}`)
	require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	r, _ = s.send(t, http.MethodGet, path, randomIP(), visitor.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	var seen partyBody
	r.decode(t, &seen)
	require.Nil(t, seen.Password)
	require.Nil(t, seen.Channel)
	require.False(t, seen.Viewer.IsMember)

	// 授權過期後再次被擋下。
	s.clk.Advance(24*time.Hour + time.Second)
	r, _ = s.send(t, http.MethodGet, path, randomIP(), visitor.token, "")
	require.Equal(t, http.StatusForbidden, r.status)

	// 沒有密碼的隊伍不需要驗證。
	noPwdLeader := s.member(t, "PTYPWD03", 70)
	noPwd, _ := s.createParty(t, noPwdLeader, createBody(noPwdLeader.characterID, raid), http.StatusCreated)
	r, _ = s.send(t, http.MethodPost, "/parties/"+noPwd.ID.String()+"/password-checks", randomIP(), visitor.token, `{"password":"x"}`)
	require.Equal(t, http.StatusConflict, r.status)
	require.Equal(t, "PARTY_PASSWORD_NOT_REQUIRED", problem(t, r).Code)
}

func TestPartyAPI_PasswordCheckLengthLimit(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "PWDLIMIT", 80)
	viewer := s.member(t, "PWDVIEW", 60)
	password := strings.Repeat("字", 20)
	created, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"requires_password":true`, fmt.Sprintf(`"password":%q`, password)), http.StatusCreated)
	check := func(value string) result {
		t.Helper()
		r, _ := s.send(t, http.MethodPost, "/parties/"+created.ID.String()+"/password-checks",
			randomIP(), viewer.token, fmt.Sprintf(`{"password":%q}`, value))
		return r
	}
	for _, value := range []string{"", strings.Repeat("a", 21), password + "字"} {
		r := check(value)
		require.Equal(t, http.StatusBadRequest, r.status, string(r.body))
		require.Equal(t, "REQUEST_VALIDATION_FAILED", problem(t, r).Code)
	}
	require.Equal(t, http.StatusNoContent, check(password).status)
}

func TestPartyAPI_PasswordRateLimitCountsOnlyFailures(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYRL001", 80)
	guesser := s.member(t, "PTYRL002", 60)
	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"right"`), http.StatusCreated)
	path := "/parties/" + created.ID.String() + "/password-checks"
	ip := randomIP()

	// 密碼正確的驗證不消耗額度：連續 8 次（超過每 10 分鐘 5 次的上限）都成功。
	for range 8 {
		r, _ := s.send(t, http.MethodPost, path, ip, guesser.token, `{"password":"right"}`)
		require.Equal(t, http.StatusNoContent, r.status, string(r.body))
	}

	// 密碼錯誤只能 5 次，第 6 次被限流，且限流之後連正確密碼也要等。
	for range 5 {
		r, _ := s.send(t, http.MethodPost, path, ip, guesser.token, `{"password":"wrong"}`)
		require.Equal(t, http.StatusForbidden, r.status, string(r.body))
	}
	r, _ := s.send(t, http.MethodPost, path, ip, guesser.token, `{"password":"wrong"}`)
	require.Equal(t, http.StatusTooManyRequests, r.status, string(r.body))
	require.NotEmpty(t, r.header.Get("Retry-After"))
	r, _ = s.send(t, http.MethodPost, path, ip, guesser.token, `{"password":"right"}`)
	require.Equal(t, http.StatusTooManyRequests, r.status, "額度用完時不比對密碼")

	// 額度依「帳號 × 隊伍」計：同一帳號對另一支隊伍、另一個帳號對同一支隊伍都不受影響。
	other := s.member(t, "PTYRL003", 60)
	r, _ = s.send(t, http.MethodPost, path, randomIP(), other.token, `{"password":"wrong"}`)
	require.Equal(t, http.StatusForbidden, r.status)
}

func TestPartyAPI_PasswordRateLimitByIPAcrossParties(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	ip := randomIP()

	// 同一個 IP 每小時 30 次錯誤，不分隊伍：分散在 7 支隊伍各猜 5 次（35 次）會在第 31 次被擋。
	// 每支隊伍用不同帳號猜，避開「同帳號同隊伍」與一般寫入限流，只剩 IP 這一層。
	type target struct {
		path    string
		guesser partyActor
	}
	var targets []target
	for i := range 7 {
		l := s.member(t, fmt.Sprintf("PTYIPL%02d", i), 80)
		p, _ := s.createParty(t, l, createBody(l.characterID, raid, `"requires_password":true`, `"password":"right"`), http.StatusCreated)
		targets = append(targets, target{"/parties/" + p.ID.String() + "/password-checks", s.member(t, fmt.Sprintf("PTYIPG%02d", i), 60)})
	}
	attempt := 0
	var limited int
	for _, tg := range targets {
		for range 5 {
			attempt++
			r, _ := s.send(t, http.MethodPost, tg.path, ip, tg.guesser.token, `{"password":"wrong"}`)
			if r.status == http.StatusTooManyRequests {
				limited = attempt
				break
			}
			require.Equal(t, http.StatusForbidden, r.status)
		}
		if limited != 0 {
			break
		}
	}
	require.Equal(t, 31, limited)
}

func TestPartyAPI_ListFiltersAndPagination(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)

	var ids []uuid.UUID
	for i, spec := range []struct {
		kind, typ, extra string
		level            int
	}{
		{"STANDARD", "BOSS", `"slots":[{},{"job_class_ids":[100],"min_level":50,"max_level":100}]`, 80},
		{"QUICK", "BOSS", `"slots":[{},{}]`, 70},
		{"STANDARD", "TRAINING", `"target_map_id":1001`, 60},
	} {
		l := s.member(t, fmt.Sprintf("PTYLST%02d", i), spec.level)
		extra := []string{fmt.Sprintf(`"kind":%q`, spec.kind), fmt.Sprintf(`"type":%q`, spec.typ), fmt.Sprintf(`"title":"隊伍%d"`, i)}
		if spec.extra != "" {
			k, v, _ := strings.Cut(spec.extra, ":")
			extra = append(extra, k+":"+v)
		}
		if spec.typ == "TRAINING" {
			extra = append(extra, `"target_raid_id":-`)
		}
		p, _ := s.createParty(t, l, createBody(l.characterID, raid, extra...), http.StatusCreated)
		ids = append(ids, p.ID)
		s.clk.Advance(time.Second) // 讓 created_at 有先後
	}

	type list struct {
		Items []struct {
			ID          uuid.UUID `json:"id"`
			MemberCount int       `json:"member_count"`
			SlotCount   int       `json:"slot_count"`
			Leader      *struct {
				Name string `json:"name"`
			} `json:"leader"`
		} `json:"items"`
		NextCursor *string `json:"next_cursor"`
	}
	get := func(query string) list {
		r, _ := s.send(t, http.MethodGet, "/parties"+query, randomIP(), "", "")
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var l list
		r.decode(t, &l)
		return l
	}

	// 預設：公開招募中的隊伍，新到舊；卡片帶人數與隊長。
	all := get("")
	require.Len(t, all.Items, 3)
	require.Equal(t, []uuid.UUID{ids[2], ids[1], ids[0]}, []uuid.UUID{all.Items[0].ID, all.Items[1].ID, all.Items[2].ID})
	require.Equal(t, 1, all.Items[2].MemberCount)
	require.Equal(t, 2, all.Items[2].SlotCount)
	require.NotNil(t, all.Items[2].Leader)

	// 篩選：種類、類型、狀態（不分大小寫與空白）、等級、職業。
	require.Len(t, get("?kind=QUICK").Items, 1)
	require.Len(t, get("?type=TRAINING").Items, 1)
	require.Len(t, get("?status=%20recruiting%20").Items, 3)
	require.Empty(t, get("?status=ACTIVE").Items)
	require.Len(t, get("?level=40&job_class_id=100").Items, 1, "一般隊伍的空位要求 50–100 級，只有快速隊伍的空位不限條件")
	require.Len(t, get("?level=80&job_class_id=0").Items, 1, "一般隊伍的空位要求職業 100，只有快速隊伍接受")
	require.Len(t, get("?level=80&job_class_id=100").Items, 3)
	require.Len(t, get("?time_scope=now").Items, 3)

	// keyset 分頁：每頁 1 筆走完 3 頁，不重複不遺漏。
	var seen []uuid.UUID
	cursor := ""
	for range 3 {
		page := get("?limit=1" + cursor)
		require.Len(t, page.Items, 1)
		seen = append(seen, page.Items[0].ID)
		if page.NextCursor == nil {
			break
		}
		cursor = "&cursor=" + *page.NextCursor
	}
	require.Equal(t, []uuid.UUID{ids[2], ids[1], ids[0]}, seen)

	// 輸入錯誤回 400，不是空結果。
	for _, q := range []string{"?status=HIDDEN", "?kind=huge", "?type=RAID", "?level=0", "?level=201", "?time_scope=later", "?limit=0", "?cursor=bogus"} {
		r, _ := s.send(t, http.MethodGet, "/parties"+q, randomIP(), "", "")
		require.Equal(t, http.StatusBadRequest, r.status, q+": "+string(r.body))
	}
}

func TestPartyAPI_PublicAndMineShareFiltersAndOrdering(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "LISTBOTH", 80)
	raid := s.firstRaidTargetID(t)
	live, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"kind":"QUICK"`, `"slots":[{},{}]`), http.StatusCreated)
	s.clk.Advance(time.Second)
	future := s.clk.Now().Add(72 * time.Hour).UTC().Format(time.RFC3339)
	scheduled, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"scheduled_at":"`+future+`"`, `"type":"TRAINING"`, `"target_raid_id":-`, `"target_map_id":1001`), http.StatusCreated)

	// 除了公開卡片的預覽，兩種查詢的每個欄位和游標都應一致。
	check := func(query string, want ...uuid.UUID) *string {
		t.Helper()
		public, _ := s.send(t, http.MethodGet, "/parties?"+query, randomIP(), "", "")
		mine, _ := s.send(t, http.MethodGet, "/parties?mine=true&"+query, randomIP(), leader.token, "")
		require.Equal(t, http.StatusOK, public.status, query)
		require.Equal(t, http.StatusOK, mine.status, query)
		var publicPage, minePage map[string]any
		public.decode(t, &publicPage)
		mine.decode(t, &minePage)
		for _, item := range publicPage["items"].([]any) {
			card := item.(map[string]any)
			require.NotNil(t, card["preview"], query)
			delete(card, "preview")
		}
		require.Equal(t, publicPage, minePage, query)
		var page struct {
			Items []struct {
				ID uuid.UUID `json:"id"`
			} `json:"items"`
			Next *string `json:"next_cursor"`
		}
		public.decode(t, &page)
		require.Len(t, page.Items, len(want), query)
		for i, id := range want {
			require.Equal(t, id, page.Items[i].ID, query)
		}
		return page.Next
	}
	check("", scheduled.ID, live.ID)
	check("kind=STANDARD", scheduled.ID)
	check("type=BOSS", live.ID)
	check("status=ACTIVE")
	check("target="+url.QueryEscape(scheduled.Target.Name), scheduled.ID)
	check("time_scope=now", live.ID)
	check("level=40", live.ID)
	check("job_class_id=0", live.ID)
	check("level=80&job_class_id=100", scheduled.ID, live.ID)
	cursor := check("limit=1", scheduled.ID)
	require.NotNil(t, cursor)
	require.Nil(t, check("limit=1&cursor="+url.QueryEscape(*cursor), live.ID))
}

func TestPartyAPI_MineAndHiddenAndClosedVisibility(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYMINE1", 80)
	stranger := s.member(t, "PTYMINE2", 80)
	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid), http.StatusCreated)
	path := "/parties/" + created.ID.String()

	type items struct {
		Items []struct {
			ID uuid.UUID `json:"id"`
		} `json:"items"`
	}
	mine := func(tok string) items {
		r, _ := s.send(t, http.MethodGet, "/parties?mine=true", randomIP(), tok, "")
		require.Equal(t, http.StatusOK, r.status, string(r.body))
		var it items
		r.decode(t, &it)
		return it
	}
	require.Len(t, mine(leader.token).Items, 1)
	require.Empty(t, mine(stranger.token).Items)

	// 隱藏：不出現在公開列表，成員仍看得到，其他人視為不存在。
	_, err := s.pool.Exec(t.Context(), `UPDATE party.parties SET status = 'HIDDEN', hidden_reason = 'MANUAL' WHERE id = $1`, created.ID)
	require.NoError(t, err)
	r, _ := s.send(t, http.MethodGet, "/parties", randomIP(), "", "")
	require.JSONEq(t, `{"items":[],"next_cursor":null}`, string(r.body))
	require.Len(t, mine(leader.token).Items, 1, "我的隊伍包含隱藏中的隊伍")
	r, _ = s.send(t, http.MethodGet, path, randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, r.status)
	r, _ = s.send(t, http.MethodGet, path, randomIP(), stranger.token, "")
	require.Equal(t, http.StatusNotFound, r.status)

	// 關閉：成員在 72 小時內仍看得到，之後從我的隊伍消失；其他人一律視為不存在。
	now := s.clk.Now()
	_, err = s.pool.Exec(t.Context(),
		`UPDATE party.party_members SET left_at = $2, leave_reason = 'PARTY_CLOSED' WHERE party_id = $1`, created.ID, now)
	require.NoError(t, err)
	_, err = s.pool.Exec(t.Context(),
		`UPDATE party.parties SET status = 'CLOSED', hidden_reason = NULL, close_reason = 'LEADER_CLOSED', closed_at = $2 WHERE id = $1`, created.ID, now)
	require.NoError(t, err)
	require.Len(t, mine(leader.token).Items, 1)
	r, _ = s.send(t, http.MethodGet, path, randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	r, _ = s.send(t, http.MethodGet, path, randomIP(), stranger.token, "")
	require.Equal(t, http.StatusNotFound, r.status)

	s.clk.Advance(72*time.Hour + time.Second)
	require.Empty(t, mine(leader.token).Items)
	r, _ = s.send(t, http.MethodGet, path, randomIP(), leader.token, "")
	require.Equal(t, http.StatusNotFound, r.status)
}

func TestPartyAPI_ConcurrentCreatesTakeExclusiveOnce(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYCON01", 80)

	const n = 6
	statuses := make([]int, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r, _ := s.send(t, http.MethodPost, "/parties", randomIP(), leader.token, createBody(leader.characterID, raid, fmt.Sprintf(`"title":"同時建立%d"`, i)))
			statuses[i] = r.status
		}()
	}
	wg.Wait()

	created, conflicts := 0, 0
	for _, st := range statuses {
		switch st {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
		default:
			t.Fatalf("非預期的狀態碼 %d（全部：%v）", st, statuses)
		}
	}
	require.Equal(t, 1, created, "同一角色同時只能領導一個即時隊伍")
	require.Equal(t, n-1, conflicts)
	var parties, members int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.parties`).Scan(&parties))
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_members`).Scan(&members))
	require.Equal(t, 1, parties, "失敗的建立不留下隊伍")
	require.Equal(t, 1, members)
}

func TestPartyJobs_PurgeExpiredPasswordGrants(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYJOB01", 80)
	early := s.member(t, "PTYJOB02", 60)
	late := s.member(t, "PTYJOB03", 60)
	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"pw"`), http.StatusCreated)
	path := "/parties/" + created.ID.String() + "/password-checks"

	r, _ := s.send(t, http.MethodPost, path, randomIP(), early.token, `{"password":"pw"}`)
	require.Equal(t, http.StatusNoContent, r.status)
	s.clk.Advance(12 * time.Hour)
	r, _ = s.send(t, http.MethodPost, path, randomIP(), late.token, `{"password":"pw"}`)
	require.Equal(t, http.StatusNoContent, r.status)

	// 第一筆在 24 小時 + 1 秒後過期，第二筆還有效。
	s.clk.Advance(12*time.Hour + time.Second)
	n, err := s.container.Party.PurgeExpiredPasswordGrants(t.Context(), s.clk.Now())
	require.NoError(t, err)
	require.EqualValues(t, 1, n)
	var left int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_password_grants`).Scan(&left))
	require.Equal(t, 1, left)

	n, err = s.container.Party.PurgeExpiredPasswordGrants(t.Context(), s.clk.Now())
	require.NoError(t, err)
	require.Zero(t, n, "重複執行沒有東西可刪")
}

func TestPartyJobs_PurgeExpiredPasswordGrantsSkipsGrantBeingRenewed(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYJOB04", 80)
	viewer := s.member(t, "PTYJOB05", 60)
	created, _ := s.createParty(t, leader, createBody(leader.characterID, raid, `"requires_password":true`, `"password":"pw"`), http.StatusCreated)
	r, _ := s.send(t, http.MethodPost, "/parties/"+created.ID.String()+"/password-checks", randomIP(), viewer.token, `{"password":"pw"}`)
	require.Equal(t, http.StatusNoContent, r.status)
	s.clk.Advance(24*time.Hour + time.Second)
	now := s.clk.Now()

	// 一個交易鎖住已過期的授權並延長，尚未提交。
	tx, err := s.pool.Begin(t.Context())
	require.NoError(t, err)
	defer func() { _ = tx.Rollback(t.Context()) }()
	_, err = tx.Exec(t.Context(), `UPDATE party.party_password_grants SET expires_at = $2 WHERE party_id = $1`,
		created.ID, now.Add(24*time.Hour))
	require.NoError(t, err)

	// 清除要略過被鎖住的列而不是等鎖；逾時代表退回成會等鎖的行為。
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	n, err := s.container.Party.PurgeExpiredPasswordGrants(ctx, now)
	require.NoError(t, err)
	require.Zero(t, n, "被鎖住的授權不能被刪")

	// 提交後授權已延長，再清除仍不能刪。
	require.NoError(t, tx.Commit(t.Context()))
	n, err = s.container.Party.PurgeExpiredPasswordGrants(t.Context(), now)
	require.NoError(t, err)
	require.Zero(t, n, "延長後的授權不能被刪")
	var left int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_password_grants WHERE party_id = $1`, created.ID).Scan(&left))
	require.Equal(t, 1, left)
}

func TestPartyAPI_IdempotentCreateDoesNotStorePlaintextPassword(t *testing.T) {
	s := newIdentityServer(t)
	raid := s.firstRaidTargetID(t)
	leader := s.member(t, "PTYIDEM1", 80)
	body := createBody(leader.characterID, raid, `"requires_password":true`, `"password":"s3cr3t"`)
	key := uuid.NewString()

	post := func() (int, string) {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, s.srv.URL+"/api/v3/parties", strings.NewReader(body))
		require.NoError(t, err)
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", frontend)
		req.Header.Set("X-Forwarded-For", randomIP())
		req.Header.Set("Idempotency-Key", key)
		req.AddCookie(&http.Cookie{Name: "oneshort_session", Value: leader.token})
		resp, err := s.srv.Client().Do(req)
		require.NoError(t, err)
		defer func() { _ = resp.Body.Close() }()
		return resp.StatusCode, resp.Header.Get("Idempotent-Replayed")
	}
	status, _ := post()
	require.Equal(t, http.StatusCreated, status)

	// 冪等紀錄存下的回應不含明文密碼；重送時回放同一份回應。
	var stored int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM platform.idempotency_keys WHERE response_body IS NOT NULL`).Scan(&stored))
	require.Equal(t, 1, stored, "回應已經存下，下面的檢查才有意義")
	require.NoError(t, s.pool.QueryRow(t.Context(),
		`SELECT count(*) FROM platform.idempotency_keys WHERE position('s3cr3t' IN convert_from(response_body, 'UTF8')) > 0`).Scan(&stored))
	require.Zero(t, stored)
	status, replayed := post()
	require.Equal(t, http.StatusCreated, status)
	require.Equal(t, "true", replayed)
}
