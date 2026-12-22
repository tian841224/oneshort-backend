//go:build integration

// 用途：驗證公開隊伍卡片分頁、密碼房的預覽範圍，以及席位異動後的名單與缺額。
package app_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/app"
	"github.com/tian841224/oneshort-backend/internal/party"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

type previewCard struct {
	ID          uuid.UUID       `json:"id"`
	Revision    int64           `json:"revision"`
	MemberCount int             `json:"member_count"`
	SlotCount   int             `json:"slot_count"`
	Preview     json.RawMessage `json:"preview"`
}

func (s identityServer) publicCards(t *testing.T, path, token string) ([]previewCard, *string) {
	t.Helper()
	r, _ := s.send(t, http.MethodGet, path, randomIP(), token, "")
	require.Equal(t, http.StatusOK, r.status, string(r.body))
	require.Contains(t, r.header.Get("Content-Type"), "application/json")
	var page struct {
		Items []previewCard `json:"items"`
		Next  *string       `json:"next_cursor"`
	}
	r.decode(t, &page)
	for _, card := range page.Items {
		require.NotEmpty(t, card.Preview, "公開卡片應有可直接顯示的預覽")
	}
	return page.Items, page.Next
}

func TestPartyPreview_PasswordAndSlotConditions(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "PRVLEAD", 80)
	player := s.member(t, "PRVJOIN", 65)
	outsider := s.member(t, "PRVOTHER", 70)
	raid := s.firstRaidTargetID(t)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"requires_password":true`, `"password":"不能外傳"`, `"channel":"351"`, `"note":"房間備註"`,
		`"slots":[{},{"job_class_ids":[100],"min_level":60,"max_level":70},{},{"job_class_ids":[100,200],"min_level":50,"max_level":100,"is_required":true,"note":"席位備註"},{"min_level":110,"max_level":130}]`), http.StatusCreated)
	path := "/parties/" + room.ID.String()
	s.apply(t, player, room.ID, `,"password":"不能外傳"`, http.StatusCreated)
	s.editSlot(t, leader, http.MethodPatch, path+"/slots/"+room.Slots[2].ID.String(), `{"placeholder_label":"未公開的名字"}`, http.StatusOK)
	revision := s.partyDetail(t, leader, room.ID).Revision

	// 搜尋只決定是否列出這支隊伍，預覽仍列出所有空位。
	for _, token := range []string{"", outsider.token} {
		cards, _ := s.publicCards(t, "/parties?job_class_id=200&level=60", token)
		require.Len(t, cards, 1)
		card := cards[0]
		require.Equal(t, room.ID, card.ID)
		require.Equal(t, revision, card.Revision)
		require.Equal(t, 5, card.SlotCount)
		require.Equal(t, 3, card.MemberCount)
		require.JSONEq(t, fmt.Sprintf(`{
			"vacancy_count":2,
			"vacancies":[
				{"slot_order":4,"job_class_ids":[100,200],"min_level":50,"max_level":100,"is_required":false},
				{"slot_order":5,"job_class_ids":[],"min_level":110,"max_level":130,"is_required":false}
			],
			"members":[
				{"slot_order":1,"player_code":%q,"name":"玩家PRVLEAD","job_class_id":100,"level":80,"is_leader":true},
				{"slot_order":2,"player_code":%q,"name":"玩家PRVJOIN","job_class_id":100,"level":65,"is_leader":false}
			]
		}`, s.playerCode(t, leader.characterID), s.playerCode(t, player.characterID)), string(card.Preview))
		r, _ := s.send(t, http.MethodGet, path, randomIP(), token, "")
		require.Equal(t, http.StatusForbidden, r.status)
		require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, r).Code)
	}
	list, _ := s.send(t, http.MethodGet, "/parties", randomIP(), leader.token, "")
	require.Equal(t, http.StatusOK, list.status)
	for _, private := range []string{"不能外傳", "未公開的名字", "房間備註", "席位備註", player.characterID.String(), `"channel":"351"`, `"code"`, `"member_id"`, `"account_id"`} {
		require.NotContains(t, string(list.body), private)
	}
	s.editSlot(t, leader, http.MethodPatch, path+"/slots/"+room.Slots[3].ID.String(), `{"min_level":75}`, http.StatusOK)
	old, _ := s.publicCards(t, "/parties?job_class_id=200&level=60", "")
	require.Empty(t, old)
	updated, _ := s.publicCards(t, "/parties?job_class_id=200&level=75", "")
	require.Len(t, updated, 1)
	require.Equal(t, revision+1, updated[0].Revision)
	var preview struct {
		Vacancies []struct {
			MinLevel int `json:"min_level"`
		} `json:"vacancies"`
	}
	require.NoError(t, json.Unmarshal(updated[0].Preview, &preview))
	require.Len(t, preview.Vacancies, 2)
	require.Equal(t, 75, preview.Vacancies[0].MinLevel)
}

func TestPartyPreview_QuickPageAndRosterChanges(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "PRVQUICK", 82)
	other := s.member(t, "PRVFULL", 77)
	player := s.member(t, "PRVUSER", 66)
	raid := s.firstRaidTargetID(t)
	full, _ := s.createParty(t, other, createBody(other.characterID, raid, `"slots":[{}]`), http.StatusCreated)
	s.clk.Advance(time.Second)
	quick, _ := s.createParty(t, leader, createBody(leader.characterID, raid,
		`"kind":"QUICK"`, `"requires_password":true`, `"password":"房間密碼"`), http.StatusCreated)

	cards, next := s.publicCards(t, "/parties?limit=1", player.token)
	require.Len(t, cards, 1)
	require.NotNil(t, next)
	require.Equal(t, quick.ID, cards[0].ID)
	require.Equal(t, quick.Revision, cards[0].Revision)
	require.JSONEq(t, fmt.Sprintf(`{
		"vacancy_count":1,
		"vacancies":[{"slot_order":2,"job_class_ids":[],"min_level":null,"max_level":null,"is_required":false}],
		"members":[{"slot_order":1,"player_code":%q,"name":"玩家PRVQUICK","job_class_id":100,"level":82,"is_leader":true}]
	}`, s.playerCode(t, leader.characterID)), string(cards[0].Preview))
	second, last := s.publicCards(t, "/parties?limit=1&cursor="+*next, player.token)
	require.Len(t, second, 1)
	require.Nil(t, last)
	require.Equal(t, full.ID, second[0].ID)
	require.JSONEq(t, fmt.Sprintf(`{"vacancy_count":0,"vacancies":[],"members":[{"slot_order":1,"player_code":%q,"name":"玩家PRVFULL","job_class_id":100,"level":77,"is_leader":true}]}`, s.playerCode(t, other.characterID)), string(second[0].Preview))
	recent, _ := s.publicCards(t, "/activity/recent", "")
	require.Equal(t, []previewCard{cards[0], second[0]}, recent)
	var visits int
	require.NoError(t, s.pool.QueryRow(t.Context(), `SELECT count(*) FROM party.party_visitors WHERE party_id=$1`, quick.ID).Scan(&visits))
	require.Zero(t, visits)
	denied := s.visitorCaseJoin(t, player, quick.ID, "", http.StatusForbidden)
	require.Equal(t, "PARTY_PASSWORD_REQUIRED", problem(t, denied).Code)
	s.visitorCaseJoin(t, player, quick.ID, "房間密碼", http.StatusNoContent)
	joined, _ := s.publicCards(t, "/parties?kind=QUICK", "")
	require.Len(t, joined, 1)
	require.Equal(t, quick.Revision+1, joined[0].Revision)
	require.Equal(t, 2, joined[0].MemberCount)
	require.JSONEq(t, fmt.Sprintf(`{
		"vacancy_count":0,"vacancies":[],
		"members":[
			{"slot_order":1,"player_code":%q,"name":"玩家PRVQUICK","job_class_id":100,"level":82,"is_leader":true},
			{"slot_order":2,"player_code":%q,"name":"玩家PRVUSER","job_class_id":100,"level":66,"is_leader":false}
		]
	}`, s.playerCode(t, leader.characterID), s.playerCode(t, player.characterID)), string(joined[0].Preview))
	s.removePartyMember(t, quick.ID, player, "me?all=true", http.StatusNoContent)
	left, _ := s.publicCards(t, "/parties?kind=QUICK", "")
	require.Len(t, left, 1)
	require.Equal(t, quick.Revision+2, left[0].Revision)
	require.Equal(t, 1, left[0].MemberCount)
	require.JSONEq(t, string(cards[0].Preview), string(left[0].Preview))
}

type beforePublicSlots func()

func (f beforePublicSlots) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "-- name: ListPublicPartySlots ") {
		f()
	}
	return ctx
}

func (beforePublicSlots) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPartyPreview_JoinBetweenCardAndSlots(t *testing.T) {
	s := newIdentityServer(t)
	leader := s.member(t, "SNAPLEAD", 82)
	player := s.member(t, "SNAPJOIN", 66)
	room, _ := s.createParty(t, leader, createBody(leader.characterID, s.firstRaidTargetID(t),
		`"kind":"QUICK"`, `"slots":[{},{}]`), http.StatusCreated)

	// 只攔截這次列表讀取。卡片查完後，等另一條連線提交入隊才讓席位查詢送出。
	cfg := s.pool.Config()
	cfg.ConnConfig.Tracer = beforePublicSlots(func() {
		s.visitorCaseJoin(t, player, room.ID, "", http.StatusNoContent)
	})
	pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
	require.NoError(t, err)
	t.Cleanup(pool.Close)
	reader := buildTestContainer(t, app.Platform{
		Config: s.container.Config, Logger: s.container.Logger, Clock: s.clk,
		Pool: pool, Redis: s.container.Redis, Metrics: s.container.Metrics,
		PresenceKey: testPresenceKey(t, s.container.Redis),
	})
	read := func(c *app.Container) party.Summary {
		t.Helper()
		cards, err := c.Party.ListParties(t.Context(), principal.Principal{}, party.ListFilter{}, page.Request[party.ListCursor]{Limit: 1})
		require.NoError(t, err)
		require.Len(t, cards.Items, 1)
		require.Equal(t, room.ID, cards.Items[0].ID)
		return cards.Items[0]
	}

	leaderCode, playerCode := s.playerCode(t, leader.characterID), s.playerCode(t, player.characterID)
	host := party.PreviewMember{SlotOrder: 1, PlayerCode: &leaderCode, Name: "玩家SNAPLEAD", JobClassID: 100, Level: 82, IsLeader: true}
	before := read(reader)
	require.Equal(t, room.Revision, before.Revision)
	require.Equal(t, 1, before.MemberCount)
	require.Equal(t, &party.PublicPreview{
		VacancyCount: 1,
		Vacancies:    []party.Vacancy{{SlotOrder: 2, JobClassIDs: []int16{}}},
		Members:      []party.PreviewMember{host},
	}, before.Preview)

	after := read(s.container)
	require.Equal(t, room.Revision+1, after.Revision)
	require.Equal(t, 2, after.MemberCount)
	require.Equal(t, &party.PublicPreview{
		Vacancies: []party.Vacancy{},
		Members:   []party.PreviewMember{host, {SlotOrder: 2, PlayerCode: &playerCode, Name: "玩家SNAPJOIN", JobClassID: 100, Level: 66}},
	}, after.Preview)
}
