// 驗證公會配對批次寫入只接受預約首領隊：批次寫入固定不寫的欄位有值時要拒絕，不能默默丟掉。
package party

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestInsertMatchedParties_RejectsFieldsTheBatchCannotStore(t *testing.T) {
	guildID, raidID, runID := uuid.New(), uuid.New(), uuid.New()
	at := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	mapID := int32(7)
	custom, channel := "自訂目標", "頻道 3"
	otherGuild := uuid.New()
	valid := func() domain.Snapshot {
		return domain.Snapshot{
			Kind: domain.KindStandard, Scope: domain.ScopeGuild, Timing: domain.TimingScheduled,
			GuildID: &guildID, ScheduledAt: &at, TargetRaidID: &raidID, GeneratedByMatchRunID: &runID,
		}
	}
	cases := map[string]func(*domain.Snapshot){
		"沒有預約時間":  func(s *domain.Snapshot) { s.ScheduledAt = nil },
		"沒有首領":    func(s *domain.Snapshot) { s.TargetRaidID = nil },
		"不是配對產生":  func(s *domain.Snapshot) { s.GeneratedByMatchRunID = nil },
		"需要密碼":    func(s *domain.Snapshot) { s.RequiresPassword = true },
		"帶地圖":     func(s *domain.Snapshot) { s.TargetMapID = &mapID },
		"帶自訂目標":   func(s *domain.Snapshot) { s.TargetCustomName = &custom },
		"帶頻道":     func(s *domain.Snapshot) { s.Channel = &channel },
		"公開隊伍帶公會": func(s *domain.Snapshot) { s.Scope = domain.ScopePublic },
		"沒有公會":    func(s *domain.Snapshot) { s.GuildID = nil },
		"屬於其他公會":  func(s *domain.Snapshot) { s.GuildID = &otherGuild },
	}
	// 未改動的快照通過檢查，會進到寫入資料庫（這裡沒有交易而 panic），確認各案例只因被改的欄位而被擋下。
	require.Panics(t, func() {
		_ = insertMatchedParties(context.Background(), nil, nil, guildID, []domain.Snapshot{valid()})
	})
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			s := valid()
			mutate(&s)
			err := insertMatchedParties(context.Background(), nil, nil, guildID, []domain.Snapshot{s})
			require.ErrorIs(t, err, domain.ErrInvalid)
		})
	}
}
