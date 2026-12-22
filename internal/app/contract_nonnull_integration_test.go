//go:build integration

// 用途：確認每個標了 contract:"nonnull" 的請求欄位，送 null 都會被拒絕，換成有效值則能成功；
// 測試表必須與路由與 WebSocket 操作實際宣告的 nonnull 欄位完全一致。

package app_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// nonNullOutcome 是一次請求的結果；成功時 code 為空。
type nonNullOutcome struct {
	status int
	code   string
	fields []string
}

// nonNullCase 描述一個 nonnull 欄位：send 以 value 取代該欄位送出（nil 送 null）。
// valid 為 nil 代表這個欄位沒有可接受的值，只驗證 null 被拒絕。
type nonNullCase struct {
	send   func(t *testing.T, value any) nonNullOutcome
	valid  any
	ok     int
	status int
	code   string
	field  string
}

func TestContractNonNullFieldsRejectNull(t *testing.T) {
	groups := map[string]func(t *testing.T) map[string]nonNullCase{
		"party-settings": nonNullPartySettings,
		"party-slots":    nonNullPartySlots,
		"identity":       nonNullIdentity,
		"guild":          nonNullGuild,
		"guild-matching": nonNullGuildMatching,
		"moderation":     nonNullModeration,
		"bug-report":     nonNullBugReport,
		"chat":           nonNullChat,
	}
	var covered []string
	ran := map[string]bool{}
	for _, name := range slices.Sorted(func(yield func(string) bool) {
		for k := range groups {
			if !yield(k) {
				return
			}
		}
	}) {
		t.Run(name, func(t *testing.T) {
			ran[name] = true
			cases := groups[name](t)
			for _, key := range slices.Sorted(func(yield func(string) bool) {
				for k := range cases {
					if !yield(k) {
						return
					}
				}
			}) {
				covered = append(covered, key)
				c := cases[key]
				t.Run(key, func(t *testing.T) {
					got := c.send(t, nil)
					if c.status != 0 {
						require.Equal(t, c.status, got.status, "送 null 的狀態碼")
					}
					require.Equal(t, c.code, got.code, "送 null 的錯誤碼")
					if c.field != "" {
						require.Contains(t, got.fields, c.field, "送 null 的錯誤欄位")
					}
					if c.valid != nil {
						ok := c.send(t, c.valid)
						require.Equal(t, c.ok, ok.status, "有效值應成功：%s", ok.code)
						require.Empty(t, ok.code)
					}
				})
			}
		})
	}
	if len(ran) < len(groups) {
		t.Log("只執行部分分組，略過測試表與宣告欄位的比對")
		return
	}
	require.ElementsMatch(t, declaredNonNullFields(), covered, "測試表必須涵蓋所有宣告為 nonnull 的欄位")
}

// opt.Optional 包住的 struct 或陣列裡的 nonnull 欄位也要列出。
func TestWalkNonNull_EntersOptional(t *testing.T) {
	type inner struct {
		X opt.Optional[int] `json:"x" contract:"nonnull"`
	}
	type outer struct {
		A opt.Optional[[]inner] `json:"a"`
		B opt.Optional[inner]   `json:"b"`
	}
	var got []string
	walkNonNull(reflect.TypeFor[outer](), "", func(f string) { got = append(got, f) })
	require.ElementsMatch(t, []string{".a[].x", ".b.x"}, got)
}

// declaredNonNullFields 以反射列出路由請求與 WebSocket 操作中標了 contract:"nonnull" 的欄位。
func declaredNonNullFields() []string {
	var out []string
	for _, g := range app.ContractRouteGroups() {
		for _, r := range g.Routes {
			if r.Request == nil {
				continue
			}
			walkNonNull(reflect.TypeOf(r.Request), "", func(field string) {
				out = append(out, r.Method+" "+r.Path+" "+field)
			})
		}
	}
	for _, op := range app.ContractClientOps() {
		req, _ := op.Contract()
		walkNonNull(reflect.TypeOf(req), "", func(field string) {
			out = append(out, "WS "+op.Op()+" "+field)
		})
	}
	return out
}

func walkNonNull(t reflect.Type, prefix string, found func(string)) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	switch {
	case strings.HasPrefix(t.Name(), "Optional[") && t.PkgPath() == reflect.TypeFor[opt.Optional[int]]().PkgPath():
		v, _ := t.FieldByName("v")
		walkNonNull(v.Type, prefix, found)
	case t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
		walkNonNull(t.Elem(), prefix+"[]", found)
	case t.Kind() == reflect.Struct && t.PkgPath() != "time":
		for i := range t.NumField() {
			f := t.Field(i)
			name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
			if f.Anonymous && name == "" {
				walkNonNull(f.Type, prefix, found)
				continue
			}
			if !f.IsExported() || name == "-" {
				continue
			}
			if hasContractKey(f.Tag.Get("contract"), "nonnull") {
				found(prefix + "." + name)
			}
			walkNonNull(f.Type, prefix+"."+name, found)
		}
	}
}

// call 以 JSON 送出請求並整理結果。
func (s identityServer) call(t *testing.T, actor partyActor, method, path string, body any) nonNullOutcome {
	t.Helper()
	b, err := json.Marshal(body)
	require.NoError(t, err)
	r, _ := s.send(t, method, path, randomIP(), actor.token, string(b))
	out := nonNullOutcome{status: r.status}
	if r.status >= http.StatusBadRequest {
		p := problem(t, r)
		out.code = p.Code
		for _, f := range p.Errors {
			out.fields = append(out.fields, f.Field)
		}
	}
	return out
}

// field 送出只帶單一欄位的 body。
func (s identityServer) field(actor partyActor, method, path, name string, extra map[string]any) func(*testing.T, any) nonNullOutcome {
	return func(t *testing.T, v any) nonNullOutcome {
		body := map[string]any{name: v}
		for k, x := range extra {
			body[k] = x
		}
		return s.call(t, actor, method, path, body)
	}
}

func nonNullPartySettings(t *testing.T) map[string]nonNullCase {
	s := newIdentityServer(t)
	leader := s.member(t, "NNPSET", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t)), http.StatusCreated)
	path := "/parties/" + pb.ID.String()
	r, _ := s.send(t, http.MethodGet, path, randomIP(), leader.token, "")
	var detail struct {
		ActiveUntil string `json:"active_until"`
	}
	r.decode(t, &detail)
	key := "PATCH /parties/:partyId ."
	patch := func(name string, valid any) nonNullCase {
		return nonNullCase{
			send: s.field(leader, http.MethodPatch, path, name, nil), valid: valid, ok: http.StatusOK,
			status: http.StatusBadRequest, code: "PARTY_INVALID", field: name,
		}
	}
	return map[string]nonNullCase{
		key + "type":              patch("type", "BOSS"),
		key + "title":             patch("title", "新標題"),
		key + "active_until":      patch("active_until", detail.ActiveUntil),
		key + "requires_password": patch("requires_password", false),
		key + "requires_approval": patch("requires_approval", false),
		key + "allow_unlinked":    patch("allow_unlinked", true),
		key + "hidden":            patch("hidden", true),
	}
}

func nonNullPartySlots(t *testing.T) map[string]nonNullCase {
	s := newIdentityServer(t)
	leader := s.member(t, "NNSLOT", 80)
	pb, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t), `"slots":[{},{},{}]`), http.StatusCreated)
	addAlt := s.createSecondCharacter(t, leader, "NNALTA", "分身甲", 70)
	editAlt := s.createSecondCharacter(t, leader, "NNALTB", "分身乙", 70)
	path := "/parties/" + pb.ID.String()
	// 放入角色的有效值會佔用該格，招募開關另用一個空格，避免案例互相影響。
	slots := s.slotIDs(t, pb.ID)
	placeTarget, toggleTarget := path+"/slots/"+slots[1].String(), path+"/slots/"+slots[2].String()
	slot := func(method, target, name string, valid any, ok int) nonNullCase {
		return nonNullCase{
			send: s.field(leader, method, target, name, nil), valid: valid, ok: ok,
			status: http.StatusBadRequest, code: "PARTY_INVALID", field: name,
		}
	}
	// 整隊編輯每次依最新名單組出請求，只把第二格的欄位換成 value。
	replace := func(name string) func(*testing.T, any) nonNullOutcome {
		return func(t *testing.T, v any) nonNullOutcome {
			edit := editRoster(s.partyDetail(t, leader, pb.ID))
			edit.Slots[1][name] = v
			var body any
			require.NoError(t, json.Unmarshal([]byte(edit.body(t)), &body))
			return s.call(t, leader, http.MethodPut, path, body)
		}
	}
	return map[string]nonNullCase{
		"POST /parties/:partyId/slots .is_open":               slot(http.MethodPost, path+"/slots", "is_open", true, http.StatusCreated),
		"POST /parties/:partyId/slots .character_id":          slot(http.MethodPost, path+"/slots", "character_id", addAlt.String(), http.StatusCreated),
		"PATCH /parties/:partyId/slots/:slotId .is_open":      slot(http.MethodPatch, toggleTarget, "is_open", true, http.StatusOK),
		"PATCH /parties/:partyId/slots/:slotId .character_id": slot(http.MethodPatch, placeTarget, "character_id", editAlt.String(), http.StatusOK),
		"PUT /parties/:partyId .slots[].is_open": {
			send: replace("is_open"), valid: true, ok: http.StatusOK, status: http.StatusBadRequest, code: "PARTY_INVALID",
		},
		// 整隊編輯不能放入新角色，character_id 任何值（含 null）都會被拒絕。
		"PUT /parties/:partyId .slots[].character_id": {
			send: replace("character_id"), status: http.StatusConflict, code: "PARTY_REPLACE_NEW_MEMBER",
		},
	}
}

func nonNullIdentity(t *testing.T) map[string]nonNullCase {
	s := newIdentityServer(t)
	actor := s.member(t, "NNIDEN", 80)
	path := "/me/characters/" + actor.characterID.String()
	key := "PATCH /me/characters/:characterId ."
	patch := func(name string, valid any, code string) nonNullCase {
		return nonNullCase{
			send: s.field(actor, http.MethodPatch, path, name, nil), valid: valid, ok: http.StatusOK,
			status: http.StatusBadRequest, code: code, field: name,
		}
	}
	return map[string]nonNullCase{
		"POST /auth/quick-login .intent": {
			send: s.field(partyActor{}, http.MethodPost, "/auth/quick-login", "intent", map[string]any{
				"code": "NNLOGIN", "pin": "1234", "name": "新手", "job_class_id": 0, "level": 1, "player_code": "NNGAME",
			}),
			valid: "register", ok: http.StatusOK, status: http.StatusBadRequest, code: "REQUEST_VALIDATION_FAILED", field: "intent",
		},
		key + "name":         patch("name", "新名字", "IDENTITY_PROFILE_INVALID"),
		key + "code":         patch("code", "NNIDEN2", "IDENTITY_CODE_INVALID"),
		key + "player_code":  patch("player_code", "GAME123", "IDENTITY_PLAYER_CODE_INVALID"),
		key + "job_class_id": patch("job_class_id", 100, "IDENTITY_PROFILE_INVALID"),
		key + "level":        patch("level", 81, "IDENTITY_PROFILE_INVALID"),
		key + "is_active":    patch("is_active", true, "IDENTITY_PROFILE_INVALID"),
	}
}

func nonNullGuild(t *testing.T) map[string]nonNullCase {
	s := newIdentityServer(t)
	leader := s.member(t, "NNGLD", 80)
	guild := s.membershipGuild(t, leader, `{"name":"契約守門","join_mode":"OPEN"}`)
	ann := s.createAnnouncement(t, leader, guild+"/announcements", `{"title":"集合","body_html":"集合"}`)
	annPath := guild + "/announcements/" + ann.ID.String()
	invalid := func(method, path, name string, extra map[string]any, valid any, ok int, code, field string) nonNullCase {
		return nonNullCase{
			send: s.field(leader, method, path, name, extra), valid: valid, ok: ok,
			status: http.StatusBadRequest, code: code, field: field,
		}
	}
	return map[string]nonNullCase{
		"PATCH /guilds/:guildId .name":      invalid(http.MethodPatch, guild, "name", nil, "契約守門二", http.StatusOK, "GUILD_INVALID", "name"),
		"PATCH /guilds/:guildId .join_mode": invalid(http.MethodPatch, guild, "join_mode", nil, "OPEN", http.StatusOK, "GUILD_JOIN_MODE_INVALID", ""),
		"POST /guilds/:guildId/announcements .pinned": invalid(http.MethodPost, guild+"/announcements", "pinned",
			map[string]any{"title": "再集合", "body_html": "再集合"}, false, http.StatusCreated, "GUILD_INVALID", "pinned"),
		"PATCH /guilds/:guildId/announcements/:announcementId .title":     invalid(http.MethodPatch, annPath, "title", nil, "新標題", http.StatusOK, "GUILD_INVALID", "title"),
		"PATCH /guilds/:guildId/announcements/:announcementId .body_html": invalid(http.MethodPatch, annPath, "body_html", nil, "<p>內容</p>", http.StatusOK, "GUILD_INVALID", "body_html"),
		"PATCH /guilds/:guildId/announcements/:announcementId .pinned":    invalid(http.MethodPatch, annPath, "pinned", nil, false, http.StatusOK, "GUILD_INVALID", "pinned"),
	}
}

func nonNullGuildMatching(t *testing.T) map[string]nonNullCase {
	f := newMatchingFixture(t)
	configs := func(t *testing.T, v any) nonNullOutcome {
		return f.call(t, f.leader, http.MethodPut, f.guild+"/boss-configs", map[string]any{
			"require_discord": v,
			"items":           []any{map[string]any{"raid_target_id": f.boss, "max_members": 2, "min_level": 1, "enabled": true}},
		})
	}
	preference := func(name string) func(*testing.T, any) nonNullOutcome {
		return func(t *testing.T, v any) nonNullOutcome {
			return f.call(t, f.leader, http.MethodPut, f.guild+"/me/preferences", map[string]any{"items": []any{map[string]any{
				"character_id": f.leader.characterID, "boss_ids": []string{f.boss}, "time_slots": []int{2, 6}, name: v,
			}}})
		}
	}
	override := func(name string) func(*testing.T, any) nonNullOutcome {
		return func(t *testing.T, v any) nonNullOutcome {
			return f.call(t, f.leader, http.MethodPost, f.guild+"/match-runs", map[string]any{
				"dry_run": true, "overrides": []any{map[string]any{"boss_id": f.boss, name: v}},
			})
		}
	}
	invalid := func(send func(*testing.T, any) nonNullOutcome, valid any, field string) nonNullCase {
		return nonNullCase{send: send, valid: valid, ok: http.StatusOK, status: http.StatusBadRequest, code: "GUILD_INVALID", field: field}
	}
	return map[string]nonNullCase{
		"PUT /guilds/:guildId/boss-configs .require_discord":               invalid(configs, false, ""),
		"PUT /guilds/:guildId/me/preferences .items[].auto_schedule":       invalid(preference("auto_schedule"), true, "items[0].auto_schedule"),
		"PUT /guilds/:guildId/me/preferences .items[].confirmed_this_week": invalid(preference("confirmed_this_week"), true, "items[0].confirmed_this_week"),
		"POST /guilds/:guildId/match-runs .overrides[].min_members":        invalid(override("min_members"), 1, ""),
		"POST /guilds/:guildId/match-runs .overrides[].min_level":          invalid(override("min_level"), 1, ""),
	}
}

func nonNullModeration(t *testing.T) map[string]nonNullCase {
	s := newAdminServer(t)
	admin := s.contentAdmin(t, "NNMOD")
	item := s.postAnnouncement(t, admin, `{"content":"公告"}`)
	path := "/admin/announcements/" + item.ID.String()
	invalid := func(method, target, name string, extra map[string]any, valid any, ok int) nonNullCase {
		return nonNullCase{
			send: s.field(admin, method, target, name, extra), valid: valid, ok: ok,
			status: http.StatusBadRequest, code: "MODERATION_INVALID",
		}
	}
	create := map[string]any{"content": "新公告"}
	return map[string]nonNullCase{
		"POST /admin/announcements .pinned":                   invalid(http.MethodPost, "/admin/announcements", "pinned", create, false, http.StatusCreated),
		"POST /admin/announcements .active":                   invalid(http.MethodPost, "/admin/announcements", "active", create, true, http.StatusCreated),
		"PATCH /admin/announcements/:announcementId .content": invalid(http.MethodPatch, path, "content", nil, "變更", http.StatusOK),
		"PATCH /admin/announcements/:announcementId .pinned":  invalid(http.MethodPatch, path, "pinned", nil, false, http.StatusOK),
		"PATCH /admin/announcements/:announcementId .active":  invalid(http.MethodPatch, path, "active", nil, true, http.StatusOK),
	}
}

func nonNullBugReport(t *testing.T) map[string]nonNullCase {
	c := newContainer(t)
	h, err := c.HTTPHandlerWithTestRoutes(append(c.Moderation.BugReportRoutes(), c.Moderation.AdminRoutes()...))
	require.NoError(t, err)
	s := startIdentityServer(t, c, h)
	admin := s.contentAdmin(t, "NNBUG")
	id := s.submitReport(t, `{"title":"題","description":"文"}`)
	return map[string]nonNullCase{
		"PATCH /admin/bug-reports/:reportId .visibility": {
			send: s.field(admin, http.MethodPatch, "/admin/bug-reports/"+id, "visibility", nil), valid: "HIDDEN", ok: http.StatusOK,
			status: http.StatusBadRequest, code: "MODERATION_BUG_REPORT_INVALID",
		},
		"PATCH /admin/bug-reports/:reportId .status": {
			send: s.field(admin, http.MethodPatch, "/admin/bug-reports/"+id, "status", nil), valid: "IN_PROGRESS", ok: http.StatusOK,
			status: http.StatusBadRequest, code: "MODERATION_BUG_REPORT_INVALID",
		},
	}
}

func nonNullChat(t *testing.T) map[string]nonNullCase {
	s := newIdentityServer(t)
	leader := s.member(t, "NNCHAT", 80)
	guild := s.membershipGuild(t, leader, `{"name":"聊天守門","join_mode":"OPEN"}`)
	guildID := uuid.MustParse(strings.TrimPrefix(guild, "/guilds/"))
	p, err := s.container.Identity.Resolve(t.Context(), leader.token)
	require.NoError(t, err)
	var op realtime.ClientOpHandler
	for _, h := range s.container.Messaging.ClientOps() {
		if h.Op() == "chat.send" {
			op = h
		}
	}
	require.NotNil(t, op)
	send := func(room, name string) func(*testing.T, any) nonNullOutcome {
		return func(t *testing.T, v any) nonNullOutcome {
			raw, err := json.Marshal(map[string]any{"room": room, "client_msg_id": uuid.NewString(), name: v})
			require.NoError(t, err)
			_, err = op.Handle(t.Context(), p, raw)
			if err == nil {
				return nonNullOutcome{status: http.StatusOK}
			}
			e, ok := apperr.As(err)
			require.True(t, ok, fmt.Sprintf("非預期的錯誤：%v", err))
			return nonNullOutcome{status: e.Kind.HTTPStatus(), code: e.Code}
		}
	}
	return map[string]nonNullCase{
		"WS chat.send .body": {
			send: send(realtime.RoomLobby, "body"), valid: "嗨", ok: http.StatusOK,
			status: http.StatusBadRequest, code: apperr.CodeRequestValidationFailed,
		},
		"WS chat.send .body_html": {
			send: send(realtime.GuildRoom(guildID), "body_html"), valid: "<p>集合</p>", ok: http.StatusOK,
			status: http.StatusBadRequest, code: apperr.CodeRequestValidationFailed,
		},
	}
}

// hasContractKey 回報 contract tag 是否含有 key；pattern 必須是最後一個鍵，它之後的逗號屬於 regex。
func hasContractKey(tag, key string) bool {
	for tag != "" && !strings.HasPrefix(tag, "pattern=") {
		var part string
		part, tag, _ = strings.Cut(tag, ",")
		if part == key {
			return true
		}
	}
	return false
}
