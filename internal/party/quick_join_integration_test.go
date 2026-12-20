//go:build integration

// 用途：驗證快速加入的候選查詢只回傳排名最前的 20 支隊伍，第 21 名以後不會被嘗試。

package party_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestListQuickJoinCandidates_ReturnsTopTwentyInRankOrder(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	q := sqlcgen.New(pool)
	base := testkit.NewClock().Now()
	name := "快速加入"
	// 每支隊伍都只有一個不限職業與等級的空位，排名只由建立時間決定。
	want := make([]uuid.UUID, 0, 25)
	for i := range 25 {
		created := base.Add(time.Duration(i) * time.Minute)
		partyID := uuid.Must(uuid.NewV7())
		require.NoError(t, q.InsertParty(ctx, sqlcgen.InsertPartyParams{
			ID: partyID, Kind: "QUICK", Scope: "PUBLIC", Timing: "IMMEDIATE", Type: "BOSS", TargetCustomName: &name, Title: "候選",
			AllowUnlinked: true, Status: "RECRUITING", LastActivityAt: created, ActiveUntil: created.Add(24 * time.Hour), Revision: 1, CreatedAt: created,
		}))
		require.NoError(t, q.InsertSlot(ctx, sqlcgen.InsertSlotParams{
			ID: uuid.Must(uuid.NewV7()), PartyID: partyID, SlotOrder: 1, JobClassIds: []int16{}, IsOpen: true,
		}))
		want = append(want, partyID)
	}

	got, err := q.ListQuickJoinCandidates(ctx, sqlcgen.ListQuickJoinCandidatesParams{
		CharacterJob: 100, CharacterLevel: 50, Linked: true, AccountID: uuid.New(), KickLimit: 3,
	})
	require.NoError(t, err)
	require.Equal(t, want[:20], got)
}
