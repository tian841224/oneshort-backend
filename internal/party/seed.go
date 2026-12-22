// 用途：為示範環境準備公開快速房和預約團，沿用建隊流程補上沒有開團的範例。

package party

import (
	"context"
	"errors"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/gamecalendar"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
)

type demoParty struct {
	sample    string
	accountID uuid.UUID
	party     *domain.Party
}

// DemoParties 保存單次示範資料寫入用的隊伍，重試交易時沿用所有 ID 與預約時間。
type DemoParties struct {
	candidates []demoParty
	writer     *outbox.Writer
}

// PrepareDemoParties 從固定示範帳號選定隊長，交易外只組合自訂目標與不限條件的席位。
func PrepareDemoParties(clk clock.Clock) (*DemoParties, error) {
	now := clk.Now()
	tomorrow := now.In(gamecalendar.Location).AddDate(0, 0, 1).UTC()
	d := &DemoParties{writer: outbox.NewWriter(clk)}
	for _, account := range identity.DefaultDemoAccounts() {
		for _, ch := range account.Characters {
			in := CreateInput{
				LeaderCharacterID: ch.ID, Scope: domain.ScopePublic, AllowUnlinked: true, Slots: make([]domain.SlotInput, domain.MaxSlots),
			}
			var sample, target string
			if !ch.IsPrimary {
				continue
			}
			switch account.AccountName {
			case identity.DemoLeaderAccountName:
				sample, target = "QUICK", "組隊任務"
				in.Title, in.Kind, in.Type = "示範快速房", domain.KindQuick, domain.TypeGroup
			case identity.DemoMemberAccountName:
				sample, target = "SCHEDULED", "首領討伐"
				in.Title, in.Kind, in.Type = "示範預約團", domain.KindStandard, domain.TypeBoss
				in.ScheduledAt, in.RequiresApproval = &tomorrow, true
			default:
				continue
			}
			in.TargetCustomName = &target
			agg, err := prepareParty(in, now, nil)
			if err != nil {
				return nil, err
			}
			d.candidates = append(d.candidates, demoParty{sample: sample, accountID: account.ID, party: agg})
		}
	}
	return d, nil
}

// SeedDemoParties 使用已鎖定的示範角色歸屬，沿用呼叫端的交易。隱藏或改過設定的隊伍仍然保留。
func (d *DemoParties) SeedDemoParties(ctx context.Context, tx db.Tx, owners map[uuid.UUID]uuid.UUID) (int64, error) {
	q := sqlcgen.New(tx)
	rows, err := q.GetDemoPartiesForUpdate(ctx)
	if err != nil {
		return 0, fmt.Errorf("party: 鎖定示範隊伍失敗: %w", err)
	}
	open := make(map[string]bool, len(rows))
	for _, row := range rows {
		open[row.Sample] = row.Status != string(domain.StatusClosed)
	}
	var created int64
	for _, candidate := range d.candidates {
		s := candidate.party.Snapshot()
		if open[candidate.sample] || owners[s.Leader.CharacterID] != candidate.accountID {
			continue
		}
		policy := candidate.party.Policy()
		if policy.Exclusive() {
			// 自動補隊不能讓正在使用示範帳號的玩家失去席位或待審申請。
			if err := checkActivity(ctx, q, s.ID, candidate.accountID); err != nil {
				if errors.Is(err, ErrActivityConflict) {
					continue
				}
				return 0, err
			}
			pending, err := q.ListOtherPendingImmediateParties(ctx, sqlcgen.ListOtherPendingImmediatePartiesParams{
				PartyID: s.ID, AccountIds: []uuid.UUID{candidate.accountID},
			})
			if err != nil {
				return 0, fmt.Errorf("party: 查詢示範帳號的待審申請失敗: %w", err)
			}
			if len(pending) > 0 {
				continue
			}
		}
		if err := insertNewParty(ctx, tx, d.writer, s, policy, nil); err != nil {
			return 0, err
		}
		if err := q.UpsertDemoParty(ctx, sqlcgen.UpsertDemoPartyParams{Sample: candidate.sample, PartyID: s.ID}); err != nil {
			return 0, fmt.Errorf("party: 記錄示範隊伍失敗: %w", err)
		}
		created++
	}
	return created, nil
}
