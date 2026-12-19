// 用途：驗證 guild 主套件的純輔助邏輯（ILIKE 跳脫、游標驗證、模組建構檢查與房間格式守衛）。

package guild

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/httpx"
	"github.com/tian841224/oneshort-backend/internal/platform/imagefetch"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestEscapeILIKE(t *testing.T) {
	require.Equal(t, `%楓葉\_100\%\\團%`, escapeILIKE("  楓葉_100%\\團  "))
	require.Equal(t, `%%`, escapeILIKE(""))
}

func TestListCursor_Valid(t *testing.T) {
	now := time.Now()
	id := uuid.New()
	require.True(t, (ListCursor{CreatedAt: now, ID: id}).Valid())
	require.False(t, (ListCursor{CreatedAt: time.Time{}, ID: id}).Valid())
	require.False(t, (ListCursor{CreatedAt: now, ID: uuid.Nil}).Valid())
}

func TestNew_PanicsOnMissingDeps(t *testing.T) {
	require.Panics(t, func() {
		New(Deps{})
	})
}

func TestAuthorize_RejectsMalformedRoomIDAndAnonymous(t *testing.T) {
	m := &Module{}
	require.Equal(t, realtime.RoomPrefixGuild, m.Prefix())
	require.Len(t, m.Rooms(), 1)

	for _, roomID := range []string{"", "not-a-uuid", uuid.Nil.String(), uuid.New().String() + ":unknown"} {
		access, err := m.Authorize(t.Context(), principal.Principal{AccountID: uuid.New(), Kind: principal.KindMember}, roomID)
		require.NoError(t, err)
		require.False(t, access.Allowed, roomID)
	}

	// 未登入不查資料庫直接回傳未授權。
	access, err := m.Authorize(t.Context(), principal.Principal{}, uuid.New().String())
	require.NoError(t, err)
	require.False(t, access.Allowed)
}

func TestPrepareUpdatePatch_PasswordNullAndModeConflict(t *testing.T) {
	patch, emptySent, err := (&Module{}).prepareUpdatePatch(t.Context(), uuid.Nil, UpdateInput{Password: opt.Null[string]()})
	require.NoError(t, err)
	require.True(t, emptySent)
	require.Nil(t, patch.NewPassword)

	_, _, err = (&Module{}).prepareUpdatePatch(t.Context(), uuid.Nil, UpdateInput{
		JoinMode: opt.Of(domain.JoinModeOpen),
		Password: opt.Of("secret"),
	})
	require.ErrorIs(t, err, domain.ErrInvalid)
}

// 公會名稱與加入方式只能修改，不能清空。
func TestPrepareUpdatePatch_RejectsNullNameAndJoinMode(t *testing.T) {
	_, _, err := (&Module{}).prepareUpdatePatch(t.Context(), uuid.Nil, UpdateInput{Name: opt.Null[string]()})
	testkit.RequireCode(t, err, domain.ErrInvalid.Code)

	_, _, err = (&Module{}).prepareUpdatePatch(t.Context(), uuid.Nil, UpdateInput{JoinMode: opt.Null[domain.JoinMode]()})
	require.ErrorIs(t, err, domain.ErrJoinModeInvalid)
}

// 圖示連結格式不合時與讀取失敗同樣回 MEDIA_IMAGE_UNREADABLE，只有超過長度上限維持長度錯誤；格式不合不連線。
func TestPrepareUpdatePatch_IconURLFieldCodes(t *testing.T) {
	images := imagefetch.NewFake()
	m := &Module{images: images}
	for _, bad := range []string{
		"http://example.com/a.png",
		"https://",
		"https://user:pass@example.com/a.png",
		"https://example.com/a b.png",
	} {
		_, _, err := m.prepareUpdatePatch(t.Context(), uuid.Nil, UpdateInput{IconURL: opt.Of(bad)})
		requireIconField(t, err, imagefetch.ErrUnreadable.Code)
		require.Zero(t, images.Calls(bad))
	}

	tooLong := "https://example.com/" + strings.Repeat("a", imagefetch.MaxURLLen)
	_, _, err := m.prepareUpdatePatch(t.Context(), uuid.Nil, UpdateInput{IconURL: opt.Of(tooLong)})
	requireIconField(t, err, domain.ErrInvalid.Code)
	require.Zero(t, images.Calls(tooLong))
}

func requireIconField(t *testing.T, err error, code string) {
	t.Helper()
	var ae *apperr.Error
	require.ErrorAs(t, err, &ae)
	require.Equal(t, domain.ErrInvalid.Code, ae.Code)
	require.Len(t, ae.Fields, 1)
	require.Equal(t, "icon_url", ae.Fields[0].Field)
	require.Equal(t, code, ae.Fields[0].Code)
}

func bindJSONForTest(t *testing.T, body string, dst any) error {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	req := httptest.NewRequestWithContext(t.Context(), http.MethodPut, "/", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	c.Request = req
	return httpx.BindJSON(c, dst)
}

func TestMatchingSetupHTTP_RequestBinding(t *testing.T) {
	id := uuid.NewString()

	t.Run("boss_configs 驗證邊界", func(t *testing.T) {
		var okEmpty replaceBossConfigsRequest
		require.NoError(t, bindJSONForTest(t, `{"items":[]}`, &okEmpty))
		require.NotNil(t, okEmpty.Items)
		require.Empty(t, *okEmpty.Items)

		var okFalse replaceBossConfigsRequest
		require.NoError(t, bindJSONForTest(t,
			`{"items":[{"raid_target_id":"`+id+`","max_members":6,"min_level":1,"enabled":false}]}`,
			&okFalse,
		))
		require.Len(t, *okFalse.Items, 1)
		require.False(t, *(*okFalse.Items)[0].Enabled)

		for _, bad := range []string{
			`{}`,
			`{"items":null}`,
			`{"items":[{"raid_target_id":"` + id + `","max_members":6,"min_level":1,"enabled":true,"job_slots":[{"count":1}]}]}`,
			`{"items":[{"raid_target_id":"` + id + `","max_members":6,"min_level":1,"enabled":true,"job_slots":[{"job_class_ids":[100]}]}]}`,
		} {
			var req replaceBossConfigsRequest
			err := bindJSONForTest(t, bad, &req)
			testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
		}
	})

	t.Run("me/preferences 驗證邊界", func(t *testing.T) {
		var okEmpty replacePreferencesRequest
		require.NoError(t, bindJSONForTest(t, `{"items":[]}`, &okEmpty))
		require.NotNil(t, okEmpty.Items)
		require.Empty(t, *okEmpty.Items)

		// boss_ids 為空陣列可通過傳輸層綁定，交由 domain 回報 GUILD_INVALID。
		var okEmptyBosses replacePreferencesRequest
		require.NoError(t, bindJSONForTest(t,
			`{"items":[{"character_id":"`+id+`","boss_ids":[],"time_slots":[0]}]}`,
			&okEmptyBosses,
		))
		require.Empty(t, *(*okEmptyBosses.Items)[0].BossIDs)

		for _, bad := range []string{
			`{}`,
			`{"items":null}`,
			`{"items":[{"character_id":"` + id + `","boss_ids":["bad-uuid"],"time_slots":[0]}]}`,
			`{"items":[{"character_id":"` + id + `","boss_ids":null,"time_slots":[0]}]}`,
			`{"items":[{"character_id":"` + id + `","boss_ids":["` + id + `"],"time_slots":null}]}`,
		} {
			var req replacePreferencesRequest
			err := bindJSONForTest(t, bad, &req)
			testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
		}
	})
}
