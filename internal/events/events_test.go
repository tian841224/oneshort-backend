// 用途：驗證 events.All 登記的事件類型名稱、struct tag 格式與 JSON 序列化輸出。

package events

import (
	"encoding/json"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

var (
	eventTypePattern = regexp.MustCompile(`^[a-z]+(\.[a-z0-9_]+)+$`)
	snakeTagPattern  = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
)

func checkStructTags(t *testing.T, rt reflect.Type) {
	t.Helper()
	require.Equal(t, reflect.Struct, rt.Kind(), "事件 payload 必須為 struct")
	seenTags := make(map[string]struct{}, rt.NumField())
	for field := range rt.Fields() {
		require.True(t, field.IsExported(), "事件欄位 %s 必須匯出", field.Name)
		tag := field.Tag.Get("json")
		require.NotEmpty(t, tag, "欄位 %s 缺少 json tag", field.Name)
		name := strings.Split(tag, ",")[0]
		require.Regexp(t, snakeTagPattern, name, "欄位 %s 的 json tag 必須為 snake_case", field.Name)
		_, dup := seenTags[name]
		require.False(t, dup, "重複的 json tag %s", name)
		seenTags[name] = struct{}{}

		ft := field.Type
		for ft.Kind() == reflect.Pointer || ft.Kind() == reflect.Slice {
			ft = ft.Elem()
		}
		if ft.Kind() == reflect.Struct && ft != reflect.TypeFor[time.Time]() && ft != reflect.TypeFor[uuid.UUID]() {
			checkStructTags(t, ft)
		}
	}
}

func TestAllEvents_RegistryAndTags(t *testing.T) {
	require.NotEmpty(t, All)

	for eventType, sample := range All {
		t.Run(eventType, func(t *testing.T) {
			require.Regexp(t, eventTypePattern, eventType)
			require.NotNil(t, sample)

			checkStructTags(t, reflect.TypeOf(sample))

			b, err := json.Marshal(sample)
			require.NoError(t, err)
			require.NotEmpty(t, b)
		})
	}
}

func TestSystemContentEvents_RequestRefetchOnly(t *testing.T) {
	for _, name := range []string{"system.announcements.changed", "system.notice.updated", "system.online_characters_changed"} {
		t.Run(name, func(t *testing.T) {
			event, ok := All[name]
			require.True(t, ok, "缺少廣播事件 %s", name)
			b, err := json.Marshal(event)
			require.NoError(t, err)
			require.JSONEq(t, `{}`, string(b))
		})
	}
}

func TestDirectRoomChangedHasNoChatContent(t *testing.T) {
	payload, ok := All["direct.room_changed"]
	require.True(t, ok)
	b, err := json.Marshal(payload)
	require.NoError(t, err)
	require.JSONEq(t, `{"room_id":"00000000-0000-0000-0000-000000000000"}`, string(b))
}

func TestGuildEvents_AnnouncementAndChatPayloads(t *testing.T) {
	for _, name := range []string{"guild.announcement.created", "guild.announcement.updated", "guild.announcement.deleted"} {
		t.Run(name, func(t *testing.T) {
			require.Contains(t, All, name)
			b, err := json.Marshal(All[name])
			require.NoError(t, err)
			require.JSONEq(t, `{"guild_id":"00000000-0000-0000-0000-000000000000","announcement_id":"00000000-0000-0000-0000-000000000000"}`, string(b))
		})
	}
	require.NotContains(t, All, "guild.chat")
	for _, tc := range []struct {
		msg         ChatMessageCreated
		field, omit string
	}{
		{ChatMessageCreated{Body: "文字"}, "body", "body_html"},
		{ChatMessageCreated{BodyHTML: "文字"}, "body_html", "body"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			b, err := json.Marshal(tc.msg)
			require.NoError(t, err)
			var payload map[string]any
			require.NoError(t, json.Unmarshal(b, &payload))
			require.Equal(t, "文字", payload[tc.field])
			require.NotContains(t, payload, tc.omit)
		})
	}
}

func TestEventPayloads_JSONSerialization(t *testing.T) {
	b, err := json.Marshal(SystemOnlineCount{OnlineCount: 42})
	require.NoError(t, err)
	require.JSONEq(t, `{"online_count":42}`, string(b))

	charID := uuid.MustParse("01930000-0000-7000-8000-000000000001")
	guestPayload, err := json.Marshal(CharacterUpdated{
		CharacterID: charID,
		PlayerCode:  nil,
		Name:        "訪客玩家",
		JobClassID:  0,
		Level:       10,
		IsActive:    true,
	})
	require.NoError(t, err)
	require.JSONEq(t, `{
		"character_id": "01930000-0000-7000-8000-000000000001",
		"player_code": null,
		"name": "訪客玩家",
		"job_class_id": 0,
		"level": 10,
		"is_active": true
	}`, string(guestPayload))

	code := "HERO01"
	memberPayload, err := json.Marshal(CharacterUpdated{
		CharacterID: charID,
		PlayerCode:  &code,
		Name:        "會員玩家",
		JobClassID:  132,
		Level:       150,
		IsActive:    false,
	})
	require.NoError(t, err)
	require.JSONEq(t, `{
		"character_id": "01930000-0000-7000-8000-000000000001",
		"player_code": "HERO01",
		"name": "會員玩家",
		"job_class_id": 132,
		"level": 150,
		"is_active": false
	}`, string(memberPayload))

	notifID := uuid.MustParse("01930000-0000-7000-8000-000000000002")
	createdAt := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC)
	notifPayload, err := json.Marshal(NotificationCreated{
		NotificationID: notifID,
		Type:           "party.member_joined",
		Data:           json.RawMessage(`{"party_id":"01930000-0000-7000-8000-000000000003"}`),
		Actor: &NotificationActor{
			ID:         charID,
			PlayerCode: &code,
			Name:       "會員玩家",
			JobClassID: 132,
			Level:      150,
		},
		CreatedAt: createdAt,
	})
	require.NoError(t, err)
	require.JSONEq(t, `{
		"notification_id": "01930000-0000-7000-8000-000000000002",
		"type": "party.member_joined",
		"data": {"party_id":"01930000-0000-7000-8000-000000000003"},
		"actor": {
			"id": "01930000-0000-7000-8000-000000000001",
			"player_code": "HERO01",
			"name": "會員玩家",
			"job_class_id": 132,
			"level": 150
		},
		"created_at": "2026-12-07T08:00:00Z"
	}`, string(notifPayload))
}
