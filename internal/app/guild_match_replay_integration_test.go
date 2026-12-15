//go:build integration

// 用途：以相同冪等鍵重送幹部配對請求，驗證權限異動後無法再取得原始回應。

package app_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"
)

func TestGuildMatchReplay_RequiresCurrentOfficerWithoutRepeatingWrites(t *testing.T) {
	f := newMatchingFixture(t)
	officer := f.identityServer.member(t, "RUNOFF", 20)
	f.joinGuildAs(t, officer, f.guild, "{}", "JOINED")
	officerID := f.membershipAccount(t, officer)
	memberPath := f.guild + "/members/" + officerID.String()
	f.membershipRequest(t, f.leader, http.MethodPatch, memberPath, `{"role":"OFFICER"}`, http.StatusNoContent)
	f.preference(t, officer, "[2]")

	type request struct {
		name, method, path, key, body string
		original                      []byte
	}
	var requests []request
	write := func(name, method, suffix, body string) result {
		t.Helper()
		q := request{name: name, method: method, path: f.guild + suffix, key: uuid.NewString(), body: body}
		r := sendIdem(t, f.identityServer, method, q.path, officer.token, q.key, body)
		require.Equal(t, http.StatusOK, r.status, "%s %s", name, r.body)
		require.Empty(t, r.header.Get("Idempotent-Replayed"))
		q.original = r.body
		requests = append(requests, q)
		return r
	}
	write("config", http.MethodPut, "/boss-configs", fmt.Sprintf(
		`{"require_discord":false,"items":[{"raid_target_id":%q,"max_members":2,"min_level":80,"enabled":true}]}`, f.boss))
	var draft matchResponse
	write("draft", http.MethodPost, "/match-runs", `{"dry_run":false}`).decode(t, &draft)
	require.Equal(t, "DRAFT", draft.Status)
	require.Len(t, draft.Skipped, 1)
	require.Equal(t, "NO_ELIGIBLE_BOSS", draft.Skipped[0].Reason)
	var generated matchResponse
	write("generation", http.MethodPost, "/match-runs"+draft.generation(), `{"revision":1}`).decode(t, &generated)
	require.Equal(t, "GENERATED", generated.Status)
	require.Len(t, generated.Parties, 1)
	require.NotNil(t, generated.Parties[0].ID)

	// 會長已另存新設定，重送時只能讀取原回應，不能覆寫會長的變更。
	f.config(t, 2, true, true)
	check := func(role string, status int, code string) {
		t.Helper()
		for _, q := range requests {
			t.Run(role+"/"+q.name, func(t *testing.T) {
				r := sendIdem(t, f.identityServer, q.method, q.path, officer.token, q.key, q.body)
				require.Equal(t, status, r.status)
				if status == http.StatusOK {
					require.Equal(t, "true", r.header.Get("Idempotent-Replayed"))
					require.Equal(t, q.original, r.body)
					return
				}
				require.Empty(t, r.header.Get("Idempotent-Replayed"))
				require.Equal(t, code, problem(t, r).Code)
				for _, secret := range []string{draft.ID.String(), f.leader.characterID.String(), "NO_ELIGIBLE_BOSS", "require_discord"} {
					require.NotContains(t, string(r.body), secret)
				}
			})
		}
		f.requireGuildCount(t, 3, "SELECT count(*) FROM platform.idempotency_keys WHERE account_id=$1 AND response_status=200", officerID)
		f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guilds WHERE id=$1 AND require_discord", f.weeklyGuildID())
		f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_boss_configs WHERE min_level=1")
		f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_runs")
		f.requireGuildCount(t, 1, "SELECT count(*) FROM guild.guild_match_runs WHERE id=$1 AND status='GENERATED' AND revision=2", draft.ID)
		f.requireGuildCount(t, 1, "SELECT count(*) FROM party.parties")
		f.requireGuildCount(t, 1, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.completed'")
		f.requireGuildCount(t, 2, "SELECT count(*) FROM platform.outbox_events WHERE type='guild.match.assigned'")
	}
	check("officer", http.StatusOK, "")
	f.membershipRequest(t, f.leader, http.MethodPatch, memberPath, `{"role":"MEMBER"}`, http.StatusNoContent)
	check("demoted", http.StatusForbidden, "GUILD_FORBIDDEN")
	f.membershipRequest(t, officer, http.MethodDelete, f.guild+"/members/me", "", http.StatusNoContent)
	check("left", http.StatusNotFound, "GUILD_NOT_FOUND")
}
