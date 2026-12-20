// 用途：驗證配對試算、草案與確認請求的格式，保留空席及本次覆寫的語意。

package guild

import (
	"fmt"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestRunMatchRequest_PreservesExplicitFalseAndJobSlotOverrides(t *testing.T) {
	a, b, c := uuid.UUID{1}, uuid.UUID{2}, uuid.UUID{3}
	body := fmt.Sprintf(`{"dry_run":false,"cycle":"CURRENT","boss_ids":[%q,%q,%q],"overrides":[
		{"boss_id":%q,"min_level":100},
		{"boss_id":%q,"job_slots":[]},
		{"boss_id":%q,"min_members":3,"job_slots":[{"job_class_ids":[112,122],"count":1,"max_count":2}]}
	]}`, a, b, c, a, b, c)
	var req runMatchRequest
	require.NoError(t, bindJSONForTest(t, body, &req))
	require.NotNil(t, req.DryRun)
	require.False(t, *req.DryRun)
	require.Equal(t, "CURRENT", req.Cycle)
	require.Equal(t, domain.MatchOptions{
		BossIDs: []uuid.UUID{a, b, c},
		Overrides: []domain.BossOverride{
			{BossID: a, MinLevel: opt.Of[int16](100)},
			{BossID: b, JobSlots: &[]domain.JobSlotInput{}},
			{BossID: c, MinMembers: opt.Of[int16](3), JobSlots: &[]domain.JobSlotInput{
				{JobClassIDs: []int16{112, 122}, Count: 1, MaxCount: opt.Of[int16](2)},
			}},
		},
	}, req.toOptions())
}

func TestRunMatchRequest_RejectsMalformedSettings(t *testing.T) {
	id := uuid.UUID{1}
	for _, body := range []string{
		`{}`, `{"dry_run":null}`, `{"dry_run":"true"}`,
		`{"dry_run":false,"boss_id":[]}`,
		`{"dry_run":false,"boss_ids":["bad"]}`,
		`{"dry_run":false,"overrides":[null]}`,
		`{"dry_run":false,"overrides":[{"min_members":2}]}`,
		fmt.Sprintf(`{"dry_run":true,"overrides":[{"boss_id":%q,"max_members":4}]}`, id),
		fmt.Sprintf(`{"dry_run":true,"overrides":[{"boss_id":%q,"job_slots":[{"count":1}]}]}`, id),
		fmt.Sprintf(`{"dry_run":true,"overrides":[{"boss_id":%q,"job_slots":[{"job_class_ids":[100]}]}]}`, id),
		fmt.Sprintf(`{"dry_run":true,"overrides":[{"boss_id":%q,"job_slots":[{"job_class_ids":[100],"count":1,"unknown":1}]}]}`, id),
	} {
		t.Run(body, func(t *testing.T) {
			var req runMatchRequest
			testkit.RequireCode(t, bindJSONForTest(t, body, &req), apperr.CodeRequestValidationFailed)
		})
	}
}

func TestGenerateRunRequest_OnlyJSONNullRepresentsAnEmptySeat(t *testing.T) {
	id := uuid.UUID{1}
	body := fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[null,%q]}]}`, id, id)
	var req generateRunRequest
	require.NoError(t, bindJSONForTest(t, body, &req))
	require.Equal(t, int32(1), req.Revision)
	require.Equal(t, []domain.PartyOverride{
		{PartyIndex: 0, LeaderCharacterID: id, CharacterIDs: []uuid.UUID{uuid.Nil, id}},
	}, req.toOverrides())
}

func TestMatchRequest_ArrayBoundaries(t *testing.T) {
	id := uuid.UUID{1}
	requireInvalid := func(t *testing.T, body, field string, dst any) {
		t.Helper()
		err := bindJSONForTest(t, body, dst)
		testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
		ae, ok := apperr.As(err)
		require.True(t, ok)
		require.Len(t, ae.Fields, 1)
		require.Equal(t, field, ae.Fields[0].Field)
	}
	classIDs := make([]string, 65)
	for i := range classIDs {
		classIDs[i] = fmt.Sprint(100 + i)
	}
	job := func(n int) string {
		return fmt.Sprintf(`{"job_class_ids":[%s],"count":1}`, strings.Join(classIDs[:n], ","))
	}
	six := strings.Repeat(job(1)+",", 5) + job(64)
	for _, tc := range []struct {
		field, template string
		request         func() any
	}{
		{
			"overrides", `{"dry_run":true,"overrides":[{"boss_id":%q,"job_slots":[%s]}]}`,
			func() any { return &runMatchRequest{} },
		},
		{
			"items", `{"items":[{"raid_target_id":%q,"max_members":6,"min_level":1,"enabled":true,"job_slots":[%s]}]}`,
			func() any { return &replaceBossConfigsRequest{} },
		},
	} {
		t.Run(tc.field, func(t *testing.T) {
			require.NoError(t, bindJSONForTest(t, fmt.Sprintf(tc.template, id, six), tc.request()))
			requireInvalid(t, fmt.Sprintf(tc.template, id, six+","+job(1)), tc.field+"[0].job_slots", tc.request())
			requireInvalid(t, fmt.Sprintf(tc.template, id, job(65)), tc.field+"[0].job_slots[0].job_class_ids", tc.request())
		})
	}
	party := func(n int) string {
		return fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[%q%s]}]}`, id, id, strings.Repeat(",null", n-1))
	}
	t.Run("character_ids", func(t *testing.T) {
		require.NoError(t, bindJSONForTest(t, party(6), &generateRunRequest{}))
		requireInvalid(t, party(7), "overrides[0].character_ids", &generateRunRequest{})
	})
}

func TestGenerateRunRequest_KeepsAllValidOverrides(t *testing.T) {
	changes := make([]string, 1024)
	for i := range changes {
		id := uuid.UUID{1, byte(i >> 8), byte(i)}
		changes[i] = fmt.Sprintf(`{"party_index":%d,"leader_character_id":%q,"character_ids":[%q,null]}`, i, id, id)
	}
	body := fmt.Sprintf(`{"revision":1,"overrides":[%s]}`, strings.Join(changes, ","))
	var req generateRunRequest
	require.NoError(t, bindJSONForTest(t, body, &req))
	got := req.toOverrides()
	require.Len(t, got, 1024)
	require.Equal(t, 1023, got[1023].PartyIndex)
	require.Equal(t, []uuid.UUID{{1, 3, 255}, uuid.Nil}, got[1023].CharacterIDs)
}

func TestGenerateRunRequest_RejectsInvalidRevisionAndSeatChanges(t *testing.T) {
	id := uuid.UUID{1}
	for _, body := range []string{
		`{}`, `{"revision":null}`, `{"revision":0}`, `{"revision":-1}`, `{"revision":2147483648}`,
		`{"revision":1,"parties":[]}`,
		`{"revision":1,"overrides":[null]}`,
		fmt.Sprintf(`{"revision":1,"overrides":[{"leader_character_id":%q,"character_ids":[%q]}]}`, id, id),
		fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":-1,"leader_character_id":%q,"character_ids":[%q]}]}`, id, id),
		fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[%q]}]}`, uuid.Nil, id),
		fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":null}]}`, id),
		fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[""]}]}`, id),
		fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":["bad"]}]}`, id),
		fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[%q,%q]}]}`, id, id, uuid.Nil),
		fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[%q],"min_level":1}]}`, id, id),
	} {
		t.Run(body, func(t *testing.T) {
			var req generateRunRequest
			testkit.RequireCode(t, bindJSONForTest(t, body, &req), apperr.CodeRequestValidationFailed)
		})
	}
}

func TestReplacePreferencesRequest_ListLimits(t *testing.T) {
	id := uuid.UUID{1}
	list := func(n int, item func(i int) string) string {
		parts := make([]string, n)
		for i := range parts {
			parts[i] = item(i)
		}
		return strings.Join(parts, ",")
	}
	pref := func(bosses, slots int) string {
		return fmt.Sprintf(`{"character_id":%q,"boss_ids":[%s],"time_slots":[%s]}`, id,
			list(bosses, func(int) string { return fmt.Sprintf("%q", id) }),
			list(slots, func(i int) string { return fmt.Sprint(i % 336) }))
	}
	body := func(items int, item string) string {
		return `{"items":[` + list(items, func(int) string { return item }) + `]}`
	}
	for _, tc := range []struct {
		name, ok, bad, field string
	}{
		{"items", body(100, pref(1, 1)), body(101, pref(1, 1)), "items"},
		{"boss_ids", body(1, pref(64, 1)), body(1, pref(65, 1)), "items[0].boss_ids"},
		{"time_slots", body(1, pref(1, 336)), body(1, pref(1, 337)), "items[0].time_slots"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoError(t, bindJSONForTest(t, tc.ok, &replacePreferencesRequest{}))
			err := bindJSONForTest(t, tc.bad, &replacePreferencesRequest{})
			testkit.RequireCode(t, err, apperr.CodeRequestValidationFailed)
			ae, ok := apperr.As(err)
			require.True(t, ok)
			require.Len(t, ae.Fields, 1)
			require.Equal(t, tc.field, ae.Fields[0].Field)
		})
	}
}
