// 用途：從未過期的連線租約批次查詢線上角色，並在名單內容變動時通知大廳重新取得。

package stats

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/events"
	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/kernel/level"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/page"
	"github.com/tian841224/oneshort-backend/internal/platform/realtime"
)

// 工作階段 ID 隨租約一起移除。匿名連線仍參與計數，不參與角色查詢。
func leaseMember(connID, sessionID uuid.UUID) string {
	if sessionID == uuid.Nil {
		return connID.String()
	}
	return connID.String() + ":" + sessionID.String()
}

var onlineSessionsScript = redis.NewScript(presenceLua + `
local sessions = {}
local seen = {}
for _, member in ipairs(redis.call('ZRANGEBYSCORE', leases, '(' .. now, '+inf')) do
	local session = string.match(member, ':(.+)$')
	if session and not seen[session] then
		seen[session] = true
		table.insert(sessions, session)
	end
end
return sessions
`)

func (m *Module) onlineCharacters(ctx context.Context, f identity.OnlineCharacterFilter) ([]identity.OnlineCharacter, error) {
	if m.rdb == nil || m.identity == nil || m.pool == nil {
		return nil, errPresenceUnavailable
	}
	rctx, cancel := context.WithTimeout(ctx, redisOpTimeout)
	keys := []string{m.presenceKey, m.presenceKey + ":observed"}
	raw, err := onlineSessionsScript.RunRO(rctx, m.rdb, keys, m.clock.Now().UnixMilli()).StringSlice()
	cancel()
	if err != nil {
		return nil, errPresenceUnavailable.WithCause(err)
	}
	if len(raw) == 0 {
		return []identity.OnlineCharacter{}, nil
	}
	sessions := make([]uuid.UUID, len(raw))
	for i, s := range raw {
		sessions[i], err = uuid.Parse(s)
		if err != nil {
			return nil, errPresenceUnavailable.WithCause(err)
		}
	}
	chars, err := m.identity.ListOnlineCharacters(ctx, m.pool, sessions, f)
	if err != nil {
		return nil, errPresenceUnavailable.WithCause(err)
	}
	return chars, nil
}

type onlineCursor struct {
	ID uuid.UUID `json:"id"`
}

func (c onlineCursor) Valid() bool { return c.ID != uuid.Nil }

func (m *Module) listOnlineCharacters(ctx context.Context, f identity.OnlineCharacterFilter, req page.Request[onlineCursor]) (page.Page[identity.OnlineCharacter], error) {
	if f.Name != nil && (!utf8.ValidString(*f.Name) || strings.ContainsRune(*f.Name, 0)) ||
		f.JobClassID != nil && *f.JobClassID < 0 ||
		f.MinLevel != nil && !level.Valid(int(*f.MinLevel)) ||
		f.MaxLevel != nil && !level.Valid(int(*f.MaxLevel)) ||
		f.MinLevel != nil && f.MaxLevel != nil && *f.MinLevel > *f.MaxLevel {
		return page.Page[identity.OnlineCharacter]{}, apperr.ErrValidation
	}
	if req.After != nil {
		f.AfterID = &req.After.ID
	}
	limit := int32(req.Limit + 1) //nolint:gosec // page.NewRequest 限制每頁最多 100 筆。
	f.Limit = &limit
	items, err := m.onlineCharacters(ctx, f)
	if err != nil {
		return page.Page[identity.OnlineCharacter]{}, err
	}
	return page.Build(items, req.Limit, func(c identity.OnlineCharacter) onlineCursor { return onlineCursor{ID: c.ID} })
}

func (m *Module) broadcastOnlineCharacters(ctx context.Context) error {
	if m.publisher == nil {
		return nil
	}
	items, err := m.onlineCharacters(ctx, identity.OnlineCharacterFilter{})
	if err != nil {
		return err
	}
	// 相同人數仍可能換人或切角。查詢結果按角色 ID 排序，只保留固定長度摘要。
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	sum := sha256.Sum256(raw)
	m.broadcastMu.Lock()
	defer m.broadcastMu.Unlock()
	if m.lastCharacters == sum {
		return nil
	}
	m.publisher.PublishDirect(ctx, realtime.DirectEvent{
		Room: realtime.RoomBroadcast, Type: events.TypeSystemOnlineCharactersChanged,
		Data: events.SystemOnlineCharactersChanged{}, TS: m.clock.Now().UTC(),
	})
	m.lastCharacters = sum
	return nil
}
