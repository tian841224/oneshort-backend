// 用途：分批掃描到期隊伍，依鎖定後的實際活動決定提醒、恢復或關團。

package party

import (
	"context"
	"fmt"
	"time"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging"
	"github.com/tian841224/oneshort-backend/internal/party/domain"
	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

func (m *Module) sweepLifecycle(ctx context.Context, _ time.Time) error {
	now := m.clock.Now()
	params := sqlcgen.ListLifecycleCandidatesParams{
		WarnBefore: now.Add(-domain.IdleWarningAfter), FinalBefore: now.Add(-domain.IdleFinalAfter),
		CloseBefore: now.Add(-domain.IdleGrace), BatchSize: 200,
	}
	q := sqlcgen.New(m.pool)
	var firstErr error
	var succeeded, failed int
	for {
		rows, err := q.ListLifecycleCandidates(ctx, params)
		if err != nil {
			if succeeded > 0 && ctx.Err() == nil {
				return scheduler.Partial(fmt.Errorf("party: 讀取後續閒置候選失敗: %w", err))
			}
			return fmt.Errorf("party: 讀取閒置候選失敗: %w", err)
		}
		for _, row := range rows {
			if err := ctx.Err(); err != nil {
				return err
			}
			done, err := m.sweepOneParty(ctx, row.ID)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				failed++
				m.logger.ErrorContext(ctx, "處理閒置隊伍失敗", "party_id", row.ID.String(), "error", err)
				if firstErr == nil {
					firstErr = fmt.Errorf("party: 處理閒置隊伍 %s 失敗: %w", row.ID, err)
				}
			} else if done {
				succeeded++
			}
		}
		if len(rows) < int(params.BatchSize) {
			break
		}
		last := rows[len(rows)-1]
		params.AfterStatus, params.AfterAt, params.AfterID = last.Status, last.LastActivityAt, last.ID
	}
	if firstErr == nil {
		return nil
	}
	err := fmt.Errorf("party: 閒置掃描成功 %d 隊、失敗 %d 隊: %w", succeeded, failed, firstErr)
	if succeeded > 0 {
		return scheduler.Partial(err)
	}
	return err
}

// 被其他交易鎖住或已恢復活動的隊伍不計入本輪成功處理的數量。
func (m *Module) sweepOneParty(ctx context.Context, id uuid.UUID) (bool, error) {
	done := false
	err := m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {
		done = false
		q := sqlcgen.New(tx)
		initial, err := q.GetPartyForApply(ctx, id)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		before := policyOf(initial.Kind, initial.Scope, initial.Timing)
		if !before.ValidGuildID(initial.GuildID) {
			return nil
		}
		if before.RequiresGuild() {
			// 公會鎖在隊伍鎖之前取得，與職務變更互斥，讓關團取得的幹部撤銷名單維持到提交。
			if _, err := m.guild.LockMemberRole(ctx, tx, *initial.GuildID); err != nil {
				return err
			}
		}
		row, err := q.LockLifecycleParty(ctx, id)
		if db.IsNoRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		policy := policyOf(row.Kind, row.Scope, row.Timing)
		if !policy.ValidGuildID(row.GuildID) || policy.RequiresGuild() != before.RequiresGuild() ||
			(policy.RequiresGuild() && *row.GuildID != *initial.GuildID) {
			return nil
		}
		party := lockedParty{ID: id, Policy: policy, GuildID: row.GuildID, Status: row.Status, HiddenReason: row.HiddenReason}
		state := domain.IdleState{Activity: row.LastActivityAt, ScheduledAt: row.ScheduledAt, UpdatedAt: row.UpdatedAt}
		if row.IdleStage != nil {
			state.Stage = domain.IdleStage(*row.IdleStage)
		}

		// 發言不鎖隊伍。先等正在發言的成員與看房者提交，再用下一道查詢讀取最新訊息。
		if err := lockChatSenders(ctx, q, id); err != nil {
			return err
		}
		var chat *time.Time
		last, err := q.LastPartyChatAt(ctx, &id)
		if err == nil {
			chat = &last
		} else if !db.IsNoRows(err) {
			return err
		}
		now := m.clock.Now()
		action, activity := state.Next(now, chat)
		done = action != domain.IdleKeep
		switch action {
		case domain.IdleRecordChat:
			return q.RecordPartyChatActivity(ctx, sqlcgen.RecordPartyChatActivityParams{ID: id, LastActivityAt: activity})
		case domain.IdleRestore:
			_, err = m.finishPartyChange(ctx, tx, party, nil, activity)
			return err
		case domain.IdleWarn, domain.IdleWarnFinal, domain.IdleClose:
			return m.applyIdleDeadline(ctx, tx, party, action, activity)
		default:
			return nil
		}
	})
	return done && err == nil, err
}

func (m *Module) applyIdleDeadline(ctx context.Context, tx db.Tx, party lockedParty, action domain.IdleAction, activity time.Time) error {
	q := sqlcgen.New(tx)
	var recipients []uuid.UUID
	if action != domain.IdleClose || party.Policy.LeaderOnlyIdle() {
		accounts, err := q.ListIdleRecipients(ctx, sqlcgen.ListIdleRecipientsParams{
			PartyID: party.ID, LeaderOnly: party.Policy.LeaderOnlyIdle(),
		})
		if err != nil {
			return err
		}
		recipients = accounts
	}
	// 房主可能在最後提醒後消失，關團原因會影響其餘成員是否收到通知。
	if party.Policy.LeaderOnlyIdle() && len(recipients) == 0 {
		_, err := m.closeLockedParty(ctx, tx, party, domain.CloseLeaderExpired, principal.Principal{})
		return err
	}
	if action == domain.IdleClose {
		_, err := m.closeLockedParty(ctx, tx, party, domain.CloseIdleTimeout, principal.Principal{})
		return err
	}
	stage := domain.StageWarned
	if action == domain.IdleWarnFinal {
		stage = domain.StageFinalWarned
	}
	notes := make([]messaging.Notification, 0, len(recipients))
	for _, accountID := range recipients {
		notes = append(notes, messaging.Notification{
			AccountID: accountID, Type: messaging.NotifyPartyIdleWarning,
			Data: &messaging.PartyIdleWarningData{PartyRef: messaging.PartyRef{PartyID: party.ID}, Stage: string(stage)},
		})
	}
	// 等通知寫入後才記錄最後提醒的起算時間，避免等鎖吃掉回應時間。
	if err := m.notify(ctx, tx, notes); err != nil {
		return err
	}
	rev, err := q.WarnIdleParty(ctx, sqlcgen.WarnIdlePartyParams{ID: party.ID, Stage: string(stage), LastActivityAt: activity, Now: m.clock.Now()})
	if err != nil {
		return err
	}
	if err := m.announcePartyChange(ctx, tx, party, domain.StatusHidden, rev); err != nil {
		return err
	}
	if party.Policy.LeaderOnlyIdle() {
		return nil
	}
	return m.outbox.Enqueue(ctx, tx, realtime.ToRoom(realtime.PartyRoom(party.ID), events.TypePartyIdleWarning,
		events.PartyIdleWarning{PartyID: party.ID, Revision: rev, Stage: string(stage)}))
}
