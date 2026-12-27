// 用途：判斷大廳與隊伍聊天 tag 的角色是否成立，並在發言交易內通知對方。

package messaging

import (
	"context"
	"fmt"

	"github.com/google/uuid"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/messaging/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

// chatMention 是成立的 tag 對象；nil 代表沒有 tag 或不成立。
type chatMention sqlcgen.FindChatMentionRow

func (c *chatMention) characterID() *uuid.UUID {
	if c == nil {
		return nil
	}
	return &c.ID
}

func (c *chatMention) payload() *events.ChatMention {
	if c == nil {
		return nil
	}
	return &events.ChatMention{ID: c.ID, Name: c.Name}
}

// findMention 查詢可見期間內在同一聊天室發過言的角色。查不到時不說明原因，避免透露角色是否存在。
func (m *Module) findMention(ctx context.Context, tx db.Tx, channel chatChannel, characterID uuid.UUID) (*chatMention, error) {
	row, err := sqlcgen.New(tx).FindChatMention(ctx, sqlcgen.FindChatMentionParams{
		CharacterID: characterID, ChannelType: channel.kind, ChannelID: channel.id,
		Cutoff: m.clock.Now().UTC().Add(-textRetention),
	})
	if db.IsNoRows(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("查詢聊天 tag 對象: %w", err)
	}
	mention := chatMention(row)
	return &mention, nil
}

// lockSenderAndMention 一起鎖定發言者與 tag 對象的帳號，避免兩人同時互相 tag 時各持一把鎖互等。
func (m *Module) lockSenderAndMention(ctx context.Context, tx db.Tx, p principal.Principal, channel chatChannel, characterID *uuid.UUID) (uuid.UUID, *chatMention, error) {
	var mention *chatMention
	var related []uuid.UUID
	if characterID != nil {
		var err error
		if mention, err = m.findMention(ctx, tx, channel, *characterID); err != nil {
			return uuid.Nil, nil, err
		}
	}
	if mention != nil {
		related = append(related, mention.AccountID)
	}
	senderID, err := m.lockChatSender(ctx, tx, p, channel, related...)
	if err != nil || mention == nil {
		return senderID, nil, err
	}
	// 等鎖期間對方的帳號可能已清除，鎖後重查才能保存。
	mention, err = m.findMention(ctx, tx, channel, *characterID)
	return senderID, mention, err
}

// notifyMention 通知 tag 對象的帳號。同帳號、已失效，或隊伍聊天中已不在隊的對象不通知。
func (m *Module) notifyMention(ctx context.Context, tx db.Tx, p principal.Principal, channel chatChannel, senderID uuid.UUID, mention *chatMention) error {
	if mention == nil || mention.AccountID == p.AccountID {
		return nil
	}
	_, active, err := m.sessions.FindDirectPeer(ctx, tx, mention.ID)
	if err != nil || !active {
		return err
	}
	if channel.kind == channelParty {
		inParty, err := m.parties.HasMember(ctx, tx, *channel.id, mention.AccountID, principal.Kind(mention.AccountKind))
		if err != nil || !inParty {
			return err
		}
	}
	return m.Notify(ctx, tx, []Notification{{
		AccountID: mention.AccountID, Type: NotifyChatMentioned,
		Data: map[string]any{"party_id": channel.id}, ActorCharacterID: &senderID,
	}})
}
