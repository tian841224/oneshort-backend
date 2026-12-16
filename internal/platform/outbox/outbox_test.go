// 用途：outbox 的單元測試（不需要資料庫或 Redis），驗證過期批次分類、錯誤訊息截斷、
// 事件資料序列化與排程工作定義。

package outbox

import (
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

func TestClassifyBatch_SkipsStaleNormalEventsButKeepsRevocations(t *testing.T) {
	now := time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)
	rows := []sqlcgen.ListPendingOutboxEventsRow{
		{ID: 1, Room: "party:1", Type: "party.updated", CreatedAt: now.Add(-3 * time.Minute)},
		{ID: 2, Room: "account:1", Type: realtime.EventSubscriptionRevoked, CreatedAt: now.Add(-5 * time.Minute)},
		{ID: 3, Room: "party:2", Type: "party.updated", CreatedAt: now.Add(-2 * time.Minute)}, // 剛好等於門檻，不視為過期
		{ID: 4, Room: "party:3", Type: "party.updated", CreatedAt: now.Add(-30 * time.Second)},
		{ID: 5, Room: "lobby", Type: "system.notice", CreatedAt: now.Add(-2*time.Minute - time.Millisecond)},
	}

	expiredIDs, toPublish := classifyBatch(rows, now, StaleThreshold)

	require.Equal(t, []int64{1, 5}, expiredIDs)
	require.Len(t, toPublish, 3)
	require.Equal(t, int64(2), toPublish[0].ID)
	require.Equal(t, int64(3), toPublish[1].ID)
	require.Equal(t, int64(4), toPublish[2].ID)
}

func TestTruncateError_PreservesValidUTF8(t *testing.T) {
	require.Equal(t, "連線失敗", truncateError("連線失敗"))

	long := ""
	for range maxErrorLen + 25 {
		long += "錯"
	}
	got := truncateError(long)
	require.True(t, utf8.ValidString(got))
	require.Equal(t, maxErrorLen, utf8.RuneCountInString(got))
}

func TestMarshalEventData(t *testing.T) {
	b, err := marshalEventData(nil)
	require.NoError(t, err)
	require.Equal(t, "{}", string(b))

	b, err = marshalEventData(map[string]int{"revision": 3})
	require.NoError(t, err)
	require.JSONEq(t, `{"revision":3}`, string(b))

	_, err = marshalEventData(make(chan int))
	require.Error(t, err)
}

func TestDispatcher_JobsAreValidForScheduler(t *testing.T) {
	d := &Dispatcher{}
	jobs := d.Jobs()
	require.Len(t, jobs, 2)

	_, err := scheduler.New(nil, nil, nil, nil, jobs)
	require.NoError(t, err)

	require.Equal(t, JobDispatch, jobs[0].Name)
	require.True(t, jobs[0].Continuous)

	require.Equal(t, JobRetention, jobs[1].Name)
	require.Equal(t, retentionCron, jobs[1].Cron)
	require.Equal(t, gamecalendar.Location, jobs[1].Location)
	require.NotNil(t, jobs[1].CatchUp)

	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	require.True(t, jobs[1].CatchUp(now, now.Add(-24*time.Hour)))
	require.False(t, jobs[1].CatchUp(now, now.Add(-24*time.Hour-time.Second)))
}
