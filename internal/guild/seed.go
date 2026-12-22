// 用途：在示範帳號交易內建立公會及初始成員，重跑時保留玩家的入會、離會與解散結果。

package guild

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/guild/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/platform/clock"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/outbox"
)

// DemoGuild 只負責示範資料的初次建會與入會。
type DemoGuild struct {
	now    time.Time
	writer *outbox.Writer
}

// PrepareDemoGuild 為同一次示範資料寫入準備共用的建立時間與事件寫入器。
func PrepareDemoGuild(clk clock.Clock) *DemoGuild {
	return &DemoGuild{now: clk.Now().UTC(), writer: outbox.NewWriter(clk)}
}

// SeedDemoGuild 只使用呼叫端已鎖定且歸屬符合預設值的啟用角色。
func (d *DemoGuild) SeedDemoGuild(ctx context.Context, tx db.Tx, owners map[uuid.UUID]uuid.UUID) (int64, error) {
	var leader, member uuid.UUID
	for _, acc := range identity.DefaultDemoAccounts() {
		for _, ch := range acc.Characters {
			if owners[ch.ID] != acc.ID {
				continue
			}
			if !ch.IsPrimary {
				continue
			}
			switch acc.AccountName {
			case identity.DemoLeaderAccountName:
				leader = acc.ID
			case identity.DemoMemberAccountName:
				member = acc.ID
			}
		}
	}
	if leader == uuid.Nil || member == uuid.Nil {
		return 0, nil
	}

	// 固定 ID 可識別已改名或解散的示範公會，也不會誤用玩家建立的同名公會。
	id := uuid.MustParse("01900000-0000-7000-8000-000000000301")
	q := sqlcgen.New(tx)
	if _, err := q.GetGuildForUpdate(ctx, id); err == nil {
		return 0, nil
	} else if !db.IsNoRows(err) {
		return 0, fmt.Errorf("guild: 查詢示範公會失敗: %w", err)
	}

	agg, err := domain.NewGuild(domain.NewInput{
		ID: id, Name: "示範公會", JoinMode: domain.JoinModeOpen, CreatorID: leader, Now: d.now,
	})
	if err != nil {
		return 0, err
	}
	if _, err := agg.RequestJoin(member, uuid.Nil, false, 1); err != nil {
		return 0, err
	}
	if err := insertNewGuild(ctx, q, agg.Snapshot()); err != nil {
		return 0, err
	}
	if err := insertMember(ctx, q, id, member, d.now); err != nil {
		return 0, err
	}
	events, notifications, err := guildEvents(agg.PullEvents(), nil)
	if err != nil {
		return 0, err
	}
	if len(notifications) != 0 {
		return 0, errors.New("guild: 示範公會的建立與直接入會不應產生個人通知")
	}
	if err := d.writer.Enqueue(ctx, tx, events...); err != nil {
		return 0, err
	}
	return 1, nil
}
