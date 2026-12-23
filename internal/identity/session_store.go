// 用途：登入 session 的唯一儲存，存在 Redis。每個操作是一支 Lua 腳本，單一 session 的建立、撤銷與延展都是原子動作。
// 「查不到 session」回傳未登入；「連不上 Redis」一律回傳 ErrSessionVerifying，兩者不可混用，否則中斷時會誤把人登出。

package identity

import (
	"context"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"time"

	"github.com/google/uuid"
	"github.com/redis/go-redis/v9"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/crypto"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

const (
	// sessionStoreTimeout 限制單次 Redis 操作，中斷時讓請求儘快回 503。
	sessionStoreTimeout = 2 * time.Second
	// sessionBatchSize 是單次腳本查詢的筆數上限，避免長時間占用 Redis。
	sessionBatchSize = 500
)

// 兩種 key：
//   - identity:session:<sessionID>（HASH）是 session 內容。
//   - identity:account-sessions:<accountID>（ZSET）列出帳號的有效 session，分數是到期時間（Unix 微秒）。
//
// 有效與否只看 ZSET，所以刪除 ZSET 一個 key 就能登出整個帳號，殘留的 HASH 由 TTL 清除。
// 獨立後台依賴這個 key 名稱與規則，不可單獨修改。
//
// 時間以字串傳入並原樣保存，避免 Lua 轉換數字時失去精度。到期判斷用注入的時鐘，Redis 的 TTL 只負責回收。
const sessionLua = `
local function session_key(id) return 'identity:session:' .. id end
local function account_key(id) return 'identity:account-sessions:' .. id end

-- 回傳有效 session 的到期時間，無效時回傳 nil。
local function live(account, id, now)
	local exp = redis.call('ZSCORE', account_key(account), id)
	if exp and tonumber(exp) > tonumber(now) then return exp end
	return nil
end

local function extend_ttl(key, ttl)
	if redis.call('PTTL', key) < ttl then redis.call('PEXPIRE', key, ttl) end
end

local function set_expiry(account, id, exp, now)
	local ttl = math.max(1, math.ceil((tonumber(exp) - tonumber(now)) / 1000))
	redis.call('ZADD', account_key(account), exp, id)
	extend_ttl(account_key(account), ttl)
	redis.call('PEXPIRE', session_key(id), ttl)
end

-- id 為空字串時撤銷整個帳號，keep 除外。回傳這次撤銷的 session。
local function revoke(account, id, keep)
	local ids = { id }
	if id == '' then ids = redis.call('ZRANGE', account_key(account), 0, -1) end
	local revoked = {}
	for _, sid in ipairs(ids) do
		if sid ~= keep and redis.call('ZREM', account_key(account), sid) == 1 then
			redis.call('DEL', session_key(sid))
			table.insert(revoked, sid)
		end
	end
	return revoked
end
`

// sessionUpdateLua 用於只更新既有 session 的腳本：記憶體用完時仍要能執行，否則使用中的登入無法延展而到期。
// 建立 session 不使用，讓記憶體不足時只拒絕新登入。
const sessionUpdateLua = "#!lua flags=allow-oom\n" + sessionLua

// ARGV：session、現在時間。
var sessionFindScript = redis.NewScript(sessionLua + `
local s = redis.call('HMGET', session_key(ARGV[1]), 'hash', 'account', 'kind', 'character', 'abs')
if not s[2] then return false end
local exp = live(s[2], ARGV[1], ARGV[2])
if not exp then return false end
s[6] = exp
return s
`)

// ARGV：現在時間、呼叫者帳號、呼叫者 session（空字串為整個帳號）、
// 新 session、新 session 的帳號、到期時間、其餘為 HASH 欄位。呼叫者帳號為空字串時不撤銷任何 session。
// 只有指定 session 時才要求它仍有效。
// 先寫入新的再撤銷舊的：記憶體不足時第一個寫入就會被拒絕，不會只做一半。
var sessionReplaceScript = redis.NewScript(sessionLua + `
local now, caller, old, id, account = ARGV[1], ARGV[2], ARGV[3], ARGV[4], ARGV[5]
-- 連線逾時後自動重送的同一次建立，視為已成功。
if redis.call('ZSCORE', account_key(account), id) then return {} end
if old ~= '' and not live(caller, old, now) then return false end
redis.call('HSET', session_key(id), unpack(ARGV, 7))
set_expiry(account, id, ARGV[6], now)
redis.call('ZREMRANGEBYSCORE', account_key(account), '-inf', now)
if caller == '' then return {} end
return revoke(caller, old, id)
`)

// ARGV：帳號、session（空字串為整個帳號）。
var sessionRevokeScript = redis.NewScript(sessionLua + `
return revoke(ARGV[1], ARGV[2], '')
`)

// ARGV：session、現在時間、訪客與會員的延展門檻、訪客與會員的新到期時間。
var sessionTouchScript = redis.NewScript(sessionUpdateLua + `
local id, now = ARGV[1], ARGV[2]
local s = redis.call('HMGET', session_key(id), 'account', 'kind', 'seen', 'abs')
if not s[1] or not live(s[1], id, now) then return false end
local stale_before, exp = ARGV[4], ARGV[6]
if s[2] == 'GUEST' then stale_before, exp = ARGV[3], ARGV[5] end
if tonumber(s[3]) >= tonumber(stale_before) then return false end
if s[4] ~= '' and tonumber(s[4]) < tonumber(exp) then exp = s[4] end
redis.call('HSET', session_key(id), 'seen', now)
set_expiry(s[1], id, exp, now)
return { s[2], s[4] }
`)

// ARGV：帳號、session、角色、選角時間。選角時間較舊的更新不套用，避免並行切換時後到的舊結果蓋掉新結果。
var sessionSelectScript = redis.NewScript(sessionUpdateLua + `
if not live(ARGV[1], ARGV[2], ARGV[4]) then return 0 end
local key = session_key(ARGV[2])
local selected_at = redis.call('HGET', key, 'character_at')
if not selected_at then return 0 end
if tonumber(selected_at) <= tonumber(ARGV[4]) then
	redis.call('HSET', key, 'character', ARGV[3], 'character_at', ARGV[4])
end
return 1
`)

// ARGV：帳號、角色。
var sessionClearCharacterScript = redis.NewScript(sessionUpdateLua + `
for _, id in ipairs(redis.call('ZRANGE', account_key(ARGV[1]), 0, -1)) do
	if redis.call('HGET', session_key(id), 'character') == ARGV[2] then
		redis.call('HSET', session_key(id), 'character', '')
	end
end
return 1
`)

// ARGV：現在時間、其餘為 session。回傳有效且已選角者的帳號與角色，兩個一組。
var sessionCharactersScript = redis.NewScript(sessionLua + `
local out = {}
for i = 2, #ARGV do
	local s = redis.call('HMGET', session_key(ARGV[i]), 'account', 'character')
	if s[1] and s[2] ~= '' and live(s[1], ARGV[i], ARGV[1]) then
		table.insert(out, s[1])
		table.insert(out, s[2])
	end
end
return out
`)

// ARGV：現在時間、其餘為帳號。回傳仍有任何有效 session 的帳號。
var sessionActiveAccountsScript = redis.NewScript(sessionLua + `
local out = {}
for i = 2, #ARGV do
	if redis.call('ZCOUNT', account_key(ARGV[i]), '(' .. ARGV[1], '+inf') > 0 then table.insert(out, ARGV[i]) end
end
return out
`)

// sessionStore 是 session 在 Redis 的讀寫。
type sessionStore struct {
	rdb redis.Cmdable
}

// sessionRecord 是一筆有效的 session。
type sessionRecord struct {
	principal principal.Principal
	expiresAt time.Time
	// absoluteExpiresAt 是會員的絕對上限，訪客為 nil。
	absoluteExpiresAt *time.Time
}

// newSession 是要建立的 session。userAgent 與 ip 只供稽核。
type newSession struct {
	accountID         uuid.UUID
	kind              principal.Kind
	characterID       uuid.UUID
	tokenHash         []byte
	createdAt         time.Time
	expiresAt         time.Time
	absoluteExpiresAt *time.Time
	userAgent         string
	ip                netip.Addr
}

// sessionIDFromHash 由 token 雜湊推導 session ID，只憑 cookie 就能找到 key，不需另存對照。
func sessionIDFromHash(hash []byte) uuid.UUID {
	var id uuid.UUID
	copy(id[:], hash)
	id[6] = id[6]&0x0f | 0x80 // 版本 8：自訂內容
	id[8] = id[8]&0x3f | 0x80
	return id
}

// ready 在寫入資料庫前確認 Redis 可以建立 session，減少帳號已建立或訪客已結束卻無法登入的情況。
// 以短效寫入檢查，因為記憶體用完時 PING 仍會成功。
func (s *sessionStore) ready(ctx context.Context) error {
	return s.do(ctx, "檢查可否寫入", func(ctx context.Context) error {
		return s.rdb.Set(ctx, "identity:session-ready", 1, time.Second).Err()
	})
}

// findByToken 找出 token 對應的有效 session；格式不合時不查 Redis。
func (s *sessionStore) findByToken(ctx context.Context, token string, now time.Time) (sessionRecord, bool, error) {
	if !crypto.ValidToken(token) {
		return sessionRecord{}, false, nil
	}
	hash := crypto.HashToken(token)
	rec, storedHash, found, err := s.find(ctx, sessionIDFromHash(hash), now)
	if err != nil || !found || subtle.ConstantTimeCompare(storedHash, hash) != 1 {
		return sessionRecord{}, false, err
	}
	return rec, true, nil
}

func (s *sessionStore) find(ctx context.Context, id uuid.UUID, now time.Time) (rec sessionRecord, hash []byte, found bool, err error) {
	err = s.do(ctx, "讀取 session", func(ctx context.Context) error {
		v, err := sessionFindScript.RunRO(ctx, s.rdb, nil, id.String(), micros(now)).StringSlice()
		if errors.Is(err, redis.Nil) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(v) != 6 {
			return fmt.Errorf("session 欄位數不符: %d", len(v))
		}
		if hash, err = hex.DecodeString(v[0]); err != nil {
			return fmt.Errorf("解析 token 雜湊失敗: %w", err)
		}
		rec.principal = principal.Principal{Kind: principal.Kind(v[2]), SessionID: id}
		if rec.principal.AccountID, err = uuid.Parse(v[1]); err != nil {
			return fmt.Errorf("解析帳號失敗: %w", err)
		}
		if v[3] != "" {
			if rec.principal.CharacterID, err = uuid.Parse(v[3]); err != nil {
				return fmt.Errorf("解析目前角色失敗: %w", err)
			}
		}
		if rec.absoluteExpiresAt, err = parseOptionalMicros(v[4]); err != nil {
			return err
		}
		if rec.expiresAt, err = parseMicros(v[5]); err != nil {
			return err
		}
		found = true
		return nil
	})
	if err != nil {
		return sessionRecord{}, nil, false, err
	}
	return rec, hash, found, nil
}

// replace 建立 n 並結束 caller 原本的登入：訪客結束帳號的全部 session，會員只結束這一個。
// 回傳被撤銷的 session。會員的 session 已失效時不建立，回 ErrSessionRequired，避免重複送出的登入各自成功。
// 訪客只能結束或升級一次，已由資料庫交易保證，不看舊 session：重複送出的請求被拒時可能已先撤銷它。
func (s *sessionStore) replace(ctx context.Context, caller principal.Principal, n newSession) ([]uuid.UUID, error) {
	callerAccount, callerSession := "", ""
	if caller.HasSession() {
		callerAccount = caller.AccountID.String()
		if !caller.IsGuest() {
			callerSession = caller.SessionID.String()
		}
	}
	character, abs, ip := "", "", ""
	if n.characterID != uuid.Nil {
		character = n.characterID.String()
	}
	if n.absoluteExpiresAt != nil {
		abs = micros(*n.absoluteExpiresAt)
	}
	if n.ip.IsValid() {
		ip = n.ip.String()
	}
	created := micros(n.createdAt)
	var revoked []uuid.UUID
	replaced := false
	err := s.do(ctx, "建立 session", func(ctx context.Context) error {
		v, err := sessionReplaceScript.Run(ctx, s.rdb, nil,
			created, callerAccount, callerSession,
			sessionIDFromHash(n.tokenHash).String(), n.accountID.String(), micros(n.expiresAt),
			"hash", hex.EncodeToString(n.tokenHash), "account", n.accountID.String(), "kind", string(n.kind),
			"character", character, "character_at", created, "created", created, "seen", created,
			"abs", abs, "user_agent", truncateUserAgent(n.userAgent), "ip", ip,
		).StringSlice()
		if errors.Is(err, redis.Nil) {
			return nil
		}
		if err != nil {
			return err
		}
		replaced = true
		revoked, err = parseUUIDs(v)
		return err
	})
	if err != nil {
		return nil, err
	}
	if !replaced {
		return nil, apperr.ErrSessionRequired
	}
	return revoked, nil
}

// revoke 撤銷帳號的一個 session；sessionID 為零值時撤銷全部。回傳這次撤銷的 session。
func (s *sessionStore) revoke(ctx context.Context, accountID, sessionID uuid.UUID) ([]uuid.UUID, error) {
	id := ""
	if sessionID != uuid.Nil {
		id = sessionID.String()
	}
	var revoked []uuid.UUID
	err := s.do(ctx, "撤銷 session", func(ctx context.Context) error {
		v, err := sessionRevokeScript.Run(ctx, s.rdb, nil, accountID.String(), id).StringSlice()
		if err != nil {
			return err
		}
		revoked, err = parseUUIDs(v)
		return err
	})
	return revoked, err
}

// touch 延展閒置夠久的有效 session。沒有延展時 extended 為 false。
func (s *sessionStore) touch(ctx context.Context, id uuid.UUID, now time.Time) (kind principal.Kind, absoluteExpiresAt *time.Time, extended bool, err error) {
	err = s.do(ctx, "延展 session", func(ctx context.Context) error {
		v, err := sessionTouchScript.Run(ctx, s.rdb, nil, id.String(), micros(now),
			micros(now.Add(-guestTouchInterval)), micros(now.Add(-memberTouchInterval)),
			micros(now.Add(guestSessionWindow)), micros(now.Add(memberSessionWindow)),
		).StringSlice()
		if errors.Is(err, redis.Nil) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(v) != 2 {
			return fmt.Errorf("延展結果欄位數不符: %d", len(v))
		}
		kind, extended = principal.Kind(v[0]), true
		absoluteExpiresAt, err = parseOptionalMicros(v[1])
		return err
	})
	if err != nil {
		return "", nil, false, err
	}
	return kind, absoluteExpiresAt, extended, nil
}

// selectCharacter 設定 session 的目前角色，at 是資料庫選角的時間。session 已失效時回傳 false。
func (s *sessionStore) selectCharacter(ctx context.Context, p principal.Principal, characterID uuid.UUID, at time.Time) (bool, error) {
	selected := false
	err := s.do(ctx, "更新目前角色", func(ctx context.Context) error {
		n, err := sessionSelectScript.Run(ctx, s.rdb, nil,
			p.AccountID.String(), p.SessionID.String(), characterID.String(), micros(at)).Int()
		selected = n == 1
		return err
	})
	return selected && err == nil, err
}

// clearCharacter 讓帳號所有選著 characterID 的 session 變成未選角。
func (s *sessionStore) clearCharacter(ctx context.Context, accountID, characterID uuid.UUID) error {
	return s.do(ctx, "清除目前角色", func(ctx context.Context) error {
		return sessionClearCharacterScript.Run(ctx, s.rdb, nil, accountID.String(), characterID.String()).Err()
	})
}

// listCharacters 回傳有效 session 的帳號與目前角色，兩個切片依相同位置配對；未選角的不列入。
func (s *sessionStore) listCharacters(ctx context.Context, ids []uuid.UUID, now time.Time) (accountIDs, characterIDs []uuid.UUID, err error) {
	pairs, err := s.queryBatches(ctx, "查詢線上角色", sessionCharactersScript, ids, now)
	if err != nil {
		return nil, nil, err
	}
	for i := 0; i+1 < len(pairs); i += 2 {
		accountIDs = append(accountIDs, pairs[i])
		characterIDs = append(characterIDs, pairs[i+1])
	}
	return accountIDs, characterIDs, nil
}

// activeAccounts 回傳仍有任何有效 session 的帳號。任一批查詢失敗就整個失敗，不回傳部分結果。
func (s *sessionStore) activeAccounts(ctx context.Context, accountIDs []uuid.UUID, now time.Time) (map[uuid.UUID]struct{}, error) {
	ids, err := s.queryBatches(ctx, "查詢帳號登入狀態", sessionActiveAccountsScript, accountIDs, now)
	if err != nil {
		return nil, err
	}
	active := make(map[uuid.UUID]struct{}, len(ids))
	for _, id := range ids {
		active[id] = struct{}{}
	}
	return active, nil
}

func (s *sessionStore) queryBatches(ctx context.Context, op string, script *redis.Script, ids []uuid.UUID, now time.Time) ([]uuid.UUID, error) {
	var out []uuid.UUID
	for start := 0; start < len(ids); start += sessionBatchSize {
		batch := ids[start:min(start+sessionBatchSize, len(ids))]
		args := make([]any, 0, len(batch)+1)
		args = append(args, micros(now))
		for _, id := range batch {
			args = append(args, id.String())
		}
		err := s.do(ctx, op, func(ctx context.Context) error {
			v, err := script.RunRO(ctx, s.rdb, nil, args...).StringSlice()
			if err != nil {
				return err
			}
			parsed, err := parseUUIDs(v)
			out = append(out, parsed...)
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

// do 限制操作時間，並把所有 Redis 錯誤轉成可重試的 ErrSessionVerifying。
func (s *sessionStore) do(ctx context.Context, op string, fn func(context.Context) error) error {
	if s.rdb == nil {
		return apperr.ErrSessionVerifying.WithCause(fmt.Errorf("identity: %s失敗: 未設定 Redis", op))
	}
	ctx, cancel := context.WithTimeout(ctx, sessionStoreTimeout)
	defer cancel()
	if err := fn(ctx); err != nil {
		return apperr.ErrSessionVerifying.WithCause(fmt.Errorf("identity: %s失敗: %w", op, err))
	}
	return nil
}

func micros(t time.Time) string { return strconv.FormatInt(t.UnixMicro(), 10) }

// parseMicros 解析 Unix 微秒。Redis 可能以指數格式回傳分數，所以依浮點數解析；目前的時間仍在可精確表示的範圍內。
func parseMicros(v string) (time.Time, error) {
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return time.Time{}, fmt.Errorf("解析時間失敗: %w", err)
	}
	return time.UnixMicro(int64(f)).UTC(), nil
}

func parseOptionalMicros(v string) (*time.Time, error) {
	if v == "" {
		return nil, nil
	}
	t, err := parseMicros(v)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func parseUUIDs(values []string) ([]uuid.UUID, error) {
	ids := make([]uuid.UUID, len(values))
	for i, v := range values {
		id, err := uuid.Parse(v)
		if err != nil {
			return nil, fmt.Errorf("解析 ID 失敗: %w", err)
		}
		ids[i] = id
	}
	return ids, nil
}
