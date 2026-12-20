//go:build integration

// 用途：透過 HTTP 與 PostgreSQL 驗證公會試算、草案取代、確認、配對紀錄和個人行事曆。

package app_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

type matchingFixture struct {
	identityServer
	leader, member partyActor
	guild, boss    string
}

type matchResponse struct {
	ID         uuid.UUID `json:"id"`
	Revision   int       `json:"revision"`
	Mode       string    `json:"mode"`
	Status     string    `json:"status"`
	CycleStart time.Time `json:"cycle_start"`
	CycleEnd   time.Time `json:"cycle_end"`
	Parties    []struct {
		ID          *uuid.UUID `json:"party_id"`
		BossID      string     `json:"boss_id"`
		Leader      uuid.UUID  `json:"leader_character_id"`
		TimeSlot    int        `json:"time_slot"`
		MinMembers  int        `json:"min_members"`
		MinLevel    int        `json:"min_level"`
		ScheduledAt time.Time  `json:"scheduled_at"`
		Slots       []struct {
			CharacterID *uuid.UUID `json:"character_id"`
			Required    bool       `json:"required"`
			JobClassIDs []int16    `json:"job_class_ids"`
		} `json:"slots"`
	} `json:"parties"`
	Skipped []struct {
		CharacterID uuid.UUID `json:"character_id"`
		Reason      string    `json:"reason"`
	} `json:"skipped"`
	Unmatched []struct {
		CharacterID uuid.UUID `json:"character_id"`
		Reason      string    `json:"reason"`
	} `json:"unmatched"`
}

func newMatchingFixture(t *testing.T) matchingFixture {
	t.Helper()
	s := newIdentityServer(t)
	s.clk.Set(time.Date(2026, 12, 17, 0, 0, 0, 0, time.UTC))
	f := matchingFixture{identityServer: s, leader: s.member(t, "RUNADM", 120), member: s.member(t, "RUNMEM", 90), boss: s.raidTargetIDsByKind(t, "BOSS")[0]}
	f.guild = s.membershipGuild(t, f.leader, `{"name":"團隊排程","join_mode":"OPEN"}`)
	s.joinGuildAs(t, f.member, f.guild, "{}", "JOINED")
	f.config(t, 2, true, false)
	f.preference(t, f.leader, "[2,6]")
	f.preference(t, f.member, "[2,6]")
	return f
}

func (f matchingFixture) weeklyGuildID() uuid.UUID {
	return uuid.MustParse(strings.TrimPrefix(f.guild, "/guilds/"))
}

func (f matchingFixture) config(t *testing.T, maxMembers int, enabled, requireDiscord bool) {
	t.Helper()
	f.membershipRequest(t, f.leader, http.MethodPut, f.guild+"/boss-configs", fmt.Sprintf(
		`{"require_discord":%t,"items":[{"raid_target_id":%q,"max_members":%d,"min_level":1,"enabled":%t}]}`, requireDiscord, f.boss, maxMembers, enabled), http.StatusOK)
}

func (f matchingFixture) preference(t *testing.T, actor partyActor, slots string) {
	t.Helper()
	f.membershipRequest(t, actor, http.MethodPut, f.guild+"/me/preferences", fmt.Sprintf(
		`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":%s}]}`, actor.characterID, f.boss, slots), http.StatusOK)
}

func (f matchingFixture) match(t *testing.T, method, suffix, body string) matchResponse {
	t.Helper()
	r := f.membershipRequest(t, f.leader, method, f.guild+"/match-runs"+suffix, body, http.StatusOK)
	var out matchResponse
	r.decode(t, &out)
	return out
}

func (f matchingFixture) draft(t *testing.T) matchResponse {
	t.Helper()
	d := f.match(t, http.MethodPost, "", `{"dry_run":false}`)
	require.NotEqual(t, uuid.Nil, d.ID)
	require.Equal(t, "DRAFT", d.Status)
	require.Equal(t, 1, d.Revision)
	require.Equal(t, "MANUAL", d.Mode)
	return d
}

func (r matchResponse) generation() string { return "/" + r.ID.String() + "/generation" }

func TestGuildMatchRuns_DraftAndPreview(t *testing.T) {
	f := newMatchingFixture(t)
	f.config(t, 3, true, false)
	dry := f.match(t, http.MethodPost, "", fmt.Sprintf(`{"dry_run":true,"boss_ids":[%q],"overrides":[{"boss_id":%q,"min_level":85,"min_members":2,"job_slots":[{"job_class_ids":[100],"count":1}]}]}`, f.boss, f.boss))
	require.Equal(t, uuid.Nil, dry.ID)
	require.Equal(t, time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC), dry.CycleStart)
	require.Equal(t, time.Date(2026, 12, 27, 15, 59, 59, 0, time.UTC), dry.CycleEnd)
	require.Len(t, dry.Parties, 1)
	p := dry.Parties[0]
	require.Nil(t, p.ID)
	require.Equal(t, f.leader.characterID, p.Leader)
	require.Equal(t, f.boss, p.BossID)
	require.Equal(t, 2, p.TimeSlot)
	require.Equal(t, 85, p.MinLevel)
	require.Equal(t, 2, p.MinMembers)
	require.Equal(t, time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC), p.ScheduledAt)
	require.Len(t, p.Slots, 3)
	require.True(t, p.Slots[0].Required)
	require.Equal(t, []int16{100}, p.Slots[0].JobClassIDs)
	require.Nil(t, p.Slots[2].CharacterID)
	f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_runs")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_boss_configs WHERE min_level=1 AND max_members=3 AND job_slots='[]'")
	empty := f.match(t, http.MethodPost, "", `{"dry_run":true}`)
	require.Empty(t, empty.Parties)
	require.Len(t, empty.Unmatched, 2)
	require.Equal(t, "INSUFFICIENT_CANDIDATES", empty.Unmatched[0].Reason)

	f.config(t, 2, true, false)
	first := f.draft(t)
	second := f.draft(t)
	require.NotEqual(t, first.ID, second.ID)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_match_runs WHERE status='CANCELLED' AND revision=2 AND id=$1`, first.ID)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_match_runs WHERE status='DRAFT' AND plan::text NOT LIKE '%RUNADM%' AND plan::text NOT LIKE '%account_id%'`)
	f.config(t, 2, true, true)
	excluded := f.match(t, http.MethodPost, "", `{"dry_run":true}`)
	require.Len(t, excluded.Skipped, 2)
	for _, skip := range excluded.Skipped {
		require.Equal(t, "DISCORD_REQUIRED", skip.Reason)
	}
	require.Equal(t, second, f.match(t, http.MethodGet, "/current-draft", ""))
	f.match(t, http.MethodPost, "", `{"dry_run":false}`)
	f.requireGuildCount(t, 2, `SELECT count(*) FROM guild.guild_match_runs WHERE status='CANCELLED'`)
	r := f.membershipRequest(t, f.leader, http.MethodGet, f.guild+"/match-runs/current-draft", "", http.StatusNotFound)
	require.Equal(t, "GUILD_MATCH_RUN_NOT_FOUND", problem(t, r).Code)
}

func TestGuildMatchRuns_AccessAndTransport(t *testing.T) {
	f := newMatchingFixture(t)
	d := f.draft(t)
	guest, outsider := f.guestActor(t), f.identityServer.member(t, "RUNOUT", 100)
	other := f.membershipGuild(t, f.leader, `{"name":"另一個公會","join_mode":"OPEN"}`)
	for _, tc := range []struct {
		method, suffix, body string
		memberStatus         int
	}{
		{http.MethodPost, "/match-runs", `{"dry_run":true}`, http.StatusForbidden},
		{http.MethodPost, "/match-runs", `{"dry_run":false}`, http.StatusForbidden},
		{http.MethodGet, "/match-runs/current-draft", "", http.StatusForbidden},
		{http.MethodPost, "/match-runs" + d.generation(), `{"revision":1}`, http.StatusForbidden},
		{http.MethodGet, "/match-runs?status=GENERATED", "", http.StatusOK},
		{http.MethodGet, "/me/calendar", "", http.StatusOK},
	} {
		path := f.guild + tc.suffix
		r := f.membershipRequest(t, partyActor{}, tc.method, path, tc.body, http.StatusUnauthorized)
		require.Equal(t, apperr.CodeAccessSessionRequired, problem(t, r).Code)
		r = f.membershipRequest(t, guest, tc.method, path, tc.body, http.StatusForbidden)
		require.Equal(t, apperr.CodeAccessMemberRequired, problem(t, r).Code)
		r = f.membershipRequest(t, outsider, tc.method, path, tc.body, http.StatusNotFound)
		require.Equal(t, "GUILD_NOT_FOUND", problem(t, r).Code)
		r = f.membershipRequest(t, f.member, tc.method, path, tc.body, tc.memberStatus)
		if tc.memberStatus == http.StatusForbidden {
			require.Equal(t, "GUILD_FORBIDDEN", problem(t, r).Code)
		}
	}
	r := f.membershipRequest(t, f.leader, http.MethodPost, other+"/match-runs"+d.generation(), `{"revision":1}`, http.StatusNotFound)
	require.Equal(t, "GUILD_MATCH_RUN_NOT_FOUND", problem(t, r).Code)
	for _, body := range []string{
		`{"dry_run":null}`, `{"dry_run":false,"cycle":"PREVIOUS"}`, `{"dry_run":true,"boss_ids":["oops"]}`,
		fmt.Sprintf(`{"dry_run":false,"overrides":[{"boss_id":%q,"min_members":3}]}`, f.boss),
		fmt.Sprintf(`{"dry_run":false,"overrides":[{"boss_id":%q,"job_slots":[{"count":1}]}]}`, f.boss),
	} {
		f.membershipRequest(t, f.leader, http.MethodPost, f.guild+"/match-runs", body, http.StatusBadRequest)
	}
	for _, body := range []string{
		`{}`, `{"revision":0}`, `{"revision":"1"}`, `{"revision":1,"parties":[]}`, `{"revision":1,"overrides":[{"party_index":0}]}`,
		fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[%q,%q],"min_level":1}]}`, f.leader.characterID, f.leader.characterID, f.member.characterID),
	} {
		f.membershipRequest(t, f.leader, http.MethodPost, f.guild+"/match-runs"+d.generation(), body, http.StatusBadRequest)
	}
	for _, suffix := range []string{"?status=DRAFT", "?limit=101", "?cursor=bad", "/current-draft?cycle=PREVIOUS"} {
		f.membershipRequest(t, f.leader, http.MethodGet, f.guild+"/match-runs"+suffix, "", http.StatusBadRequest)
	}
	require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
}

func TestGuildMatchRuns_BoundedValidationErrors(t *testing.T) {
	f := newMatchingFixture(t)
	d := f.draft(t)
	badItems := strings.Repeat(`{},`, 255) + `{}`
	badIDs := strings.Repeat(`"",`, 255) + `""`
	for _, tc := range []struct {
		name, method, suffix, body, field string
	}{
		{
			"boss filter", http.MethodPost, "/match-runs",
			fmt.Sprintf(`{"dry_run":true,"boss_ids":[%q,%s]}`, f.boss, badIDs), "boss_ids[1]",
		},
		{
			"boss filter type", http.MethodPost, "/match-runs",
			fmt.Sprintf(`{"dry_run":true,"boss_ids":[%q,42]}`, f.boss), "boss_ids[1]",
		},
		{
			"unknown override", http.MethodPost, "/match-runs",
			fmt.Sprintf(`{"dry_run":true,"overrides":[{"boss_id":%q},{"unknown":1}]}`, f.boss), "overrides[1]",
		},
		{
			"seat type", http.MethodPost, "/match-runs" + d.generation(),
			`{"revision":1,"overrides":[{"party_index":"zero"}]}`, "overrides[0].party_index",
		},
		{
			"settings type", http.MethodPut, "/boss-configs",
			`{"items":[{"enabled":"oops"}]}`, "items[0].enabled",
		},
		{
			"boss overrides", http.MethodPost, "/match-runs",
			fmt.Sprintf(`{"dry_run":true,"overrides":[{"boss_id":%q},%s]}`, f.boss, badItems), "overrides[1].boss_id",
		},
		{
			"jobs", http.MethodPost, "/match-runs",
			fmt.Sprintf(`{"dry_run":true,"overrides":[{"boss_id":%q,"job_slots":[%s]}]}`, f.boss, badItems), "overrides[0].job_slots",
		},
		{
			"generation", http.MethodPost, "/match-runs" + d.generation(),
			fmt.Sprintf(`{"revision":1,"overrides":[%s]}`, badItems), "overrides[0].party_index",
		},
		{
			"seats", http.MethodPost, "/match-runs" + d.generation(),
			fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[%s]}]}`, f.leader.characterID, badIDs), "overrides[0].character_ids",
		},
		{
			"settings", http.MethodPut, "/boss-configs",
			fmt.Sprintf(`{"items":[%s]}`, badItems), "items[0].raid_target_id",
		},
		{
			"settings jobs", http.MethodPut, "/boss-configs",
			fmt.Sprintf(`{"items":[{"raid_target_id":%q,"max_members":2,"min_level":1,"enabled":true,"job_slots":[%s]}]}`, f.boss, badItems), "items[0].job_slots",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := f.membershipRequest(t, f.member, tc.method, f.guild+tc.suffix, tc.body, http.StatusBadRequest)
			p := problem(t, r)
			require.Equal(t, apperr.CodeRequestValidationFailed, p.Code)
			require.LessOrEqual(t, len(p.Errors), 4)
			require.Less(t, len(r.body), 2048)
			require.NotEmpty(t, p.Errors)
			require.Equal(t, tc.field, p.Errors[0].Field)
		})
	}
	require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
}

func TestGuildMatchRuns_GenerateOnceAndRead(t *testing.T) {
	f := newMatchingFixture(t)
	f.membershipRequest(t, f.leader, http.MethodPatch, f.guild+"/members/"+f.membershipAccount(t, f.member).String(), `{"role":"OFFICER"}`, http.StatusNoContent)
	d := f.draft(t)
	path := f.guild + "/match-runs" + d.generation()
	r := f.membershipRequest(t, f.leader, http.MethodPost, path, `{"revision":2}`, http.StatusConflict)
	require.Equal(t, "GUILD_MATCH_RUN_CHANGED", problem(t, r).Code)
	require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
	responses := make([]result, 2)
	for _, err := range testkit.RunConcurrently(2, func(i int) error {
		responses[i], _ = f.send(t, http.MethodPost, path, randomIP(), []string{f.leader.token, f.member.token}[i], `{"revision":1}`)
		return nil
	}) {
		require.NoError(t, err)
	}
	require.ElementsMatch(t, []int{http.StatusOK, http.StatusConflict}, []int{responses[0].status, responses[1].status})
	for _, r := range responses {
		if r.status == http.StatusConflict {
			require.Equal(t, "GUILD_MATCH_RUN_CHANGED", problem(t, r).Code)
		}
	}
	f.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_match_runs WHERE id=$1 AND status='GENERATED' AND revision=2`, d.ID)
	var pid uuid.UUID
	require.NoError(t, f.pool.QueryRow(t.Context(), `SELECT p.id FROM party.parties p JOIN guild.guild_match_run_parties rp ON rp.party_id=p.id
		WHERE rp.run_id=$1 AND rp.party_index=0 AND p.generated_by_match_run_id=$1 AND p.status='ACTIVE' AND p.allow_unlinked
		AND p.scheduled_at='2026-12-20T17:00:00Z' AND p.active_until='2026-12-20T19:00:00Z'`, d.ID).Scan(&pid))
	f.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE room=$1 AND type='guild.match.completed' AND data->>'run_id'=$2`,
		"guild:"+strings.TrimPrefix(f.guild, "/guilds/"), d.ID.String())
	f.requireGuildCount(t, 2, `SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.assigned' AND data->>'party_id'=$1`, pid.String())
	for _, actor := range []partyActor{f.leader, f.member} {
		f.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.assigned' AND room=$1
			AND data=jsonb_build_object('guild_id',$2::text,'run_id',$3::text,'party_id',$4::text,'character_ids',jsonb_build_array($5::text))`,
			"account:"+f.membershipAccount(t, actor).String(), f.weeklyGuildID().String(), d.ID.String(), pid.String(), actor.characterID.String())
	}
	f.requireGuildCount(t, 0, `SELECT count(*) FROM platform.outbox_events WHERE room='parties:public'`)
	h := f.membershipRequest(t, f.member, http.MethodGet, f.guild+"/match-runs?status=GENERATED", "", http.StatusOK)
	require.Contains(t, string(h.body), pid.String())
	require.Contains(t, string(h.body), d.ID.String())
	for _, secret := range []string{"leader_character_id", "skipped", "unmatched", "account_id", "slots", f.leader.characterID.String()} {
		require.NotContains(t, string(h.body), secret)
	}
	cal := f.membershipRequest(t, f.member, http.MethodGet, f.guild+"/me/calendar", "", http.StatusOK)
	require.Contains(t, string(cal.body), f.member.characterID.String())
	require.Contains(t, string(cal.body), pid.String())
	require.NotContains(t, string(cal.body), f.leader.characterID.String())
	again := f.match(t, http.MethodPost, "", `{"dry_run":true}`)
	require.Empty(t, again.Parties)
	require.Len(t, again.Skipped, 2)
	for _, x := range again.Skipped {
		require.Equal(t, "ALREADY_ASSIGNED", x.Reason)
	}
}

func TestGuildMatchRuns_OverridesUseLiveRoster(t *testing.T) {
	f := newMatchingFixture(t)
	alt := f.createSecondCharacter(t, f.member, "RUNCH2", "候補", 95)
	d := f.draft(t)
	f.membershipRequest(t, f.member, http.MethodPut, f.guild+"/me/preferences", `{"items":[]}`, http.StatusOK)
	body := fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":0,"leader_character_id":%q,"character_ids":[%q,%q]}]}`, alt, f.member.characterID, alt)
	path := f.guild + "/match-runs" + d.generation()
	for _, c := range []struct{ enabled, requireDiscord bool }{{false, false}, {true, true}} {
		f.config(t, 4, c.enabled, c.requireDiscord)
		r := f.membershipRequest(t, f.leader, http.MethodPost, path, body, http.StatusConflict)
		require.Equal(t, "GUILD_MATCH_INELIGIBLE", problem(t, r).Code)
		require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
	}
	f.config(t, 4, true, false)
	outsider := f.identityServer.member(t, "NOTMEM", 100)
	r := f.membershipRequest(t, f.leader, http.MethodPost, path, strings.ReplaceAll(body, alt.String(), outsider.characterID.String()), http.StatusConflict)
	require.Equal(t, "GUILD_MATCH_INELIGIBLE", problem(t, r).Code)
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
	generated := f.match(t, http.MethodPost, d.generation(), body)
	require.Equal(t, 2, generated.Revision)
	require.Equal(t, "GENERATED", generated.Status)
	require.Len(t, generated.Parties, 1)
	p := generated.Parties[0]
	require.NotNil(t, p.ID)
	require.Len(t, p.Slots, 2)
	require.Equal(t, alt, p.Leader)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM party.party_members m JOIN party.party_slots s ON s.party_id=m.party_id AND s.id=m.slot_id
		WHERE m.party_id=$1 AND m.role='LEADER' AND m.character_id=$2 AND s.slot_order=2`, *p.ID, alt)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.assigned'`)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.assigned' AND room=$1
		AND data->>'party_id'=$2 AND data->'character_ids'=jsonb_build_array($3::text,$4::text)`,
		"account:"+f.membershipAccount(t, f.member).String(), p.ID.String(), f.member.characterID.String(), alt.String())
}

func TestGuildMatchRuns_AssignmentBeforeConfirmation(t *testing.T) {
	for _, minMembers := range []int{1, 2} {
		t.Run(fmt.Sprintf("minimum_%d", minMembers), func(t *testing.T) {
			f := newMatchingFixture(t)
			d := f.match(t, http.MethodPost, "", fmt.Sprintf(`{"dry_run":false,"overrides":[{"boss_id":%q,"min_members":%d}]}`, f.boss, minMembers))
			f.guildParty(t, f.guild, f.leader, `"scheduled_at":"2026-12-21T05:00:00Z"`, `"allow_unlinked":true`)
			got := f.match(t, http.MethodPost, d.generation(), `{"revision":1}`)
			if minMembers == 2 {
				require.Equal(t, "CANCELLED", got.Status)
				require.Empty(t, got.Parties)
				f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_run_parties")
				f.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type LIKE 'guild.match.%'")
			} else {
				require.Equal(t, "GENERATED", got.Status)
				require.Len(t, got.Parties, 1)
				require.Equal(t, f.member.characterID, got.Parties[0].Leader)
				f.requireGuildCount(t, 1, `SELECT count(*) FROM party.parties WHERE generated_by_match_run_id=$1 AND status='RECRUITING'`, d.ID)
			}
		})
	}
}

func TestGuildMatchRuns_CurrentWeek(t *testing.T) {
	f := newMatchingFixture(t)
	f.config(t, 1, true, false)
	f.preference(t, f.leader, "[2]")
	f.preference(t, f.member, "[6]")
	d := f.draft(t)
	require.Len(t, d.Parties, 2)
	f.clk.Set(time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC))
	next := f.draft(t)
	require.Equal(t, time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC), next.CycleStart)
	require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft?cycle=CURRENT", ""))
	preview := f.match(t, http.MethodPost, "", `{"cycle":"CURRENT","dry_run":true}`)
	require.Len(t, preview.Parties, 1)
	require.Equal(t, 6, preview.Parties[0].TimeSlot)
	require.Len(t, preview.Skipped, 1)
	require.Equal(t, f.leader.characterID, preview.Skipped[0].CharacterID)
	got := f.match(t, http.MethodPost, d.generation(), `{"revision":1}`)
	require.Len(t, got.Parties, 1)
	require.Equal(t, time.Date(2026, 12, 20, 19, 0, 0, 0, time.UTC), got.Parties[0].ScheduledAt)
	f.preference(t, f.leader, "[8]")
	late := f.match(t, http.MethodPost, "", `{"cycle":"CURRENT","dry_run":false}`)
	require.Len(t, late.Parties, 1)
	require.Equal(t, 8, late.Parties[0].TimeSlot)
	require.Equal(t, next, f.match(t, http.MethodGet, "/current-draft", ""))
	f.match(t, http.MethodPost, late.generation(), `{"revision":1}`)
	var first struct {
		Items  []matchResponse `json:"items"`
		Cursor *string         `json:"next_cursor"`
	}
	f.membershipRequest(t, f.member, http.MethodGet, f.guild+"/match-runs?limit=1", "", http.StatusOK).decode(t, &first)
	require.Len(t, first.Items, 1)
	require.NotNil(t, first.Cursor)
	require.Equal(t, late.ID, first.Items[0].ID)
	last := f.membershipRequest(t, f.member, http.MethodGet, f.guild+"/match-runs?limit=1&cursor="+*first.Cursor, "", http.StatusOK)
	require.Contains(t, string(last.body), d.ID.String())
	require.NotContains(t, string(last.body), late.ID.String())
	require.NotContains(t, string(last.body), next.ID.String())
}

// 在查詢既有佔席時暫停，讓手動確認或排程跨過場次及週期邊界。
func (f matchingFixture) advanceDuringAssignmentRead(t *testing.T, boundary time.Time, run func()) {
	t.Helper()
	ctx := t.Context()
	tx, err := f.pool.Begin(ctx)
	require.NoError(t, err)
	defer func() { _ = testkit.Rollback(tx) }()
	_, err = tx.Exec(ctx, "LOCK TABLE party.party_members IN ACCESS EXCLUSIVE MODE")
	require.NoError(t, err)
	var blocker int
	require.NoError(t, tx.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&blocker))
	f.clk.Set(boundary.Add(-time.Second))
	done := make(chan struct{})
	go func() {
		defer close(done)
		run()
	}()
	f.waitForPartyQueryLock(t, blocker, "party.party_members")
	f.clk.Set(boundary)
	require.NoError(t, tx.Commit(ctx))
	select {
	case <-done:
	case <-time.After(6 * time.Second):
		t.Fatal("讀取佔席後未完成配對")
	}
}

func TestGuildMatchRuns_ClockCrossesBoundaryDuringAssignmentRead(t *testing.T) {
	for _, tc := range []struct {
		name     string
		boundary time.Time
		status   int
	}{
		{"第一隊開打", time.Date(2026, 12, 20, 17, 0, 0, 0, time.UTC), http.StatusOK},
		{"整週結束", time.Date(2026, 12, 27, 16, 0, 0, 0, time.UTC), http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMatchingFixture(t)
			f.config(t, 1, true, false)
			f.preference(t, f.leader, "[2]")
			f.preference(t, f.member, "[6]")
			d := f.draft(t)
			require.Len(t, d.Parties, 2)
			var r result
			f.advanceDuringAssignmentRead(t, tc.boundary, func() {
				r, _ = f.send(t, http.MethodPost, f.guild+"/match-runs"+d.generation(), randomIP(), f.leader.token, `{"revision":1}`)
			})
			require.Equal(t, tc.status, r.status, string(r.body))
			if tc.status == http.StatusConflict {
				require.Equal(t, "GUILD_MATCH_RUN_CHANGED", problem(t, r).Code)
				f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_runs WHERE id=$1 AND status='DRAFT' AND revision=1", d.ID)
				f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
				return
			}
			var got matchResponse
			r.decode(t, &got)
			require.Len(t, got.Parties, 1)
			require.Equal(t, 6, got.Parties[0].TimeSlot)
			f.requireGuildCount(t, 1, `SELECT count(*) FROM party.parties p JOIN guild.guild_match_runs r ON r.id=p.generated_by_match_run_id
				WHERE r.id=$1 AND r.generated_at=$2 AND p.created_at=r.generated_at AND p.scheduled_at='2026-12-20T19:00:00Z'`, d.ID, tc.boundary)
		})
	}
}

func TestGuildMatchRuns_ClockBehindDraftCreation(t *testing.T) {
	f := newMatchingFixture(t)
	f.clk.Advance(time.Minute)
	d := f.draft(t)
	created := f.clk.Now()
	f.clk.Advance(-time.Second)
	got := f.match(t, http.MethodPost, d.generation(), `{"revision":1}`)
	require.Equal(t, "GENERATED", got.Status)
	f.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_match_runs r JOIN party.parties p ON p.generated_by_match_run_id=r.id
		WHERE r.id=$1 AND r.created_at=$2 AND r.generated_at=r.created_at AND p.created_at=r.generated_at`, d.ID, created)
}

func TestGuildMatchRuns_RollbackOnAttachFailure(t *testing.T) {
	f := newMatchingFixture(t)
	d := f.draft(t)
	_, err := f.pool.Exec(t.Context(), `ALTER TABLE guild.guild_match_run_parties ADD CONSTRAINT test_reject_party_ck CHECK (party_index < 0)`)
	require.NoError(t, err)
	f.membershipRequest(t, f.leader, http.MethodPost, f.guild+"/match-runs"+d.generation(), `{"revision":1}`, http.StatusInternalServerError)
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type IN ('parties.changed','guild.match.completed','guild.match.assigned')")
	require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
}

func TestGuildMatchRuns_OneCharacterOnTwoTeams(t *testing.T) {
	f := newMatchingFixture(t)
	f.config(t, 1, true, false)
	d := f.draft(t)
	require.Len(t, d.Parties, 2)
	f.bindDiscordSubject(t, f.leader)
	f.config(t, 1, true, true)
	body := fmt.Sprintf(`{"revision":1,"overrides":[{"party_index":1,"leader_character_id":%q,"character_ids":[%q]}]}`, f.leader.characterID, f.leader.characterID)
	got := f.match(t, http.MethodPost, d.generation(), body)
	require.Len(t, got.Parties, 2)
	require.NotEqual(t, got.Parties[0].ID, got.Parties[1].ID)
	f.requireGuildCount(t, 2, `SELECT count(*) FROM party.parties p
		JOIN party.party_members m ON m.party_id=p.id JOIN catalog.raid_targets t ON t.id=p.target_raid_id
		WHERE p.generated_by_match_run_id=$1 AND m.character_id=$2 AND NOT p.allow_unlinked AND p.title=t.name`, d.ID, f.leader.characterID)
	f.requireGuildCount(t, 2, `SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.assigned' AND room=$1`, "account:"+f.membershipAccount(t, f.leader).String())
	f.requireGuildCount(t, 1, `SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.completed' AND data->>'party_count'='2'`)
}

func TestGuildMatchRuns_LockedRevalidation(t *testing.T) {
	for _, tc := range []struct {
		name, sql, code string
		status          int
	}{
		{"操作者被降職", `UPDATE guild.guild_members SET role='MEMBER' WHERE guild_id=$1 AND account_id=$2`, "GUILD_FORBIDDEN", http.StatusForbidden},
		{"原成員已離會", `DELETE FROM guild.guild_members WHERE guild_id=$1 AND account_id=$2`, "GUILD_MATCH_INELIGIBLE", http.StatusConflict},
		{"角色在等待中停用", `UPDATE identity.characters SET deleted_at=updated_at WHERE account_id=$2 AND EXISTS (SELECT 1 FROM guild.guilds WHERE id=$1)`, "GUILD_MATCH_INELIGIBLE", http.StatusConflict},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMatchingFixture(t)
			d := f.draft(t)
			who := f.leader
			memberID := f.membershipAccount(t, f.member)
			if tc.status == http.StatusForbidden {
				f.membershipRequest(t, f.leader, http.MethodPatch, f.guild+"/members/"+memberID.String(), `{"role":"OFFICER"}`, http.StatusNoContent)
				who = f.member
			}
			r := f.raceOnAccountLock(t, f.leader, func() result {
				got, _ := f.send(t, http.MethodPost, f.guild+"/match-runs"+d.generation(), randomIP(), who.token, `{"revision":1}`)
				return got
			}, func() {
				_, err := f.pool.Exec(t.Context(), tc.sql, f.weeklyGuildID(), memberID)
				require.NoError(t, err)
			})
			require.Equal(t, tc.status, r.status, string(r.body))
			require.Equal(t, tc.code, problem(t, r).Code)
			require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
			f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
		})
	}
}

func TestGuildMatchRuns_CurrentParticipation(t *testing.T) {
	f := newMatchingFixture(t)
	f.config(t, 1, true, false)
	put := func(actor partyActor, confirm bool) {
		t.Helper()
		f.membershipRequest(t, actor, http.MethodPut, f.guild+"/me/preferences", fmt.Sprintf(
			`{"items":[{"character_id":%q,"boss_ids":[%q],"time_slots":[7],"auto_schedule":false,"confirmed_this_week":%t}]}`, actor.characterID, f.boss, confirm), http.StatusOK)
	}
	put(f.leader, true)
	put(f.member, false)
	f.clk.Set(time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC))
	put(f.member, true)
	thisWeek := f.match(t, http.MethodPost, "", `{"cycle":"CURRENT","dry_run":true}`)
	next := f.match(t, http.MethodPost, "", `{"dry_run":true}`)
	require.Len(t, thisWeek.Parties, 1)
	require.Len(t, next.Parties, 1)
	require.Equal(t, f.leader.characterID, thisWeek.Parties[0].Leader)
	require.Equal(t, f.member.characterID, next.Parties[0].Leader)
}

func TestGuildMatchRuns_RunPartiesFollowCreationOrder(t *testing.T) {
	f := newMatchingFixture(t)
	f.config(t, 1, true, false)
	d := f.draft(t)
	require.Len(t, d.Parties, 2)
	got := f.match(t, http.MethodPost, d.generation(), `{"revision":1}`)
	require.Len(t, got.Parties, 2)
	require.NotEqual(t, got.Parties[0].Leader, got.Parties[1].Leader)
	for i, p := range got.Parties {
		require.NotNil(t, p.ID)
		f.requireGuildCount(t, 1, `SELECT count(*) FROM guild.guild_match_run_parties rp JOIN party.party_members m ON m.party_id=rp.party_id AND m.role='LEADER'
			WHERE rp.run_id=$1 AND rp.party_index=$2 AND rp.party_id=$3 AND m.character_id=$4`, d.ID, i, *p.ID, p.Leader)
	}
	f.requireGuildCount(t, 2, `SELECT count(*) FROM guild.guild_match_run_parties WHERE run_id=$1`, d.ID)
}

// 登記配對紀錄的筆數少於隊伍數時，整批生成都要回滾。
func TestGuildMatchRuns_PartialRunPartyInsertRollsBack(t *testing.T) {
	f := newMatchingFixture(t)
	f.config(t, 1, true, false)
	d := f.draft(t)
	require.Len(t, d.Parties, 2)
	_, err := f.pool.Exec(t.Context(), `CREATE FUNCTION guild.skip_second_party() RETURNS trigger LANGUAGE plpgsql AS
		$$ BEGIN IF NEW.party_index = 1 THEN RETURN NULL; END IF; RETURN NEW; END $$`)
	require.NoError(t, err)
	_, err = f.pool.Exec(t.Context(), `CREATE TRIGGER skip_second_party BEFORE INSERT ON guild.guild_match_run_parties
		FOR EACH ROW EXECUTE FUNCTION guild.skip_second_party()`)
	require.NoError(t, err)
	r := f.membershipRequest(t, f.leader, http.MethodPost, f.guild+"/match-runs"+d.generation(), `{"revision":1}`, http.StatusConflict)
	require.Equal(t, "GUILD_MATCH_RUN_CHANGED", problem(t, r).Code)
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_run_parties")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM platform.outbox_events WHERE type IN ('parties.changed','guild.match.completed','guild.match.assigned')")
	require.Equal(t, d, f.match(t, http.MethodGet, "/current-draft", ""))
}
