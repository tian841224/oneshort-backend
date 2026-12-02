# 框架 06 — 事件、outbox、WebSocket、排程工作

設計背景見 [design/05](../design/05-realtime-notification-chat.md)。本文是實作規範。

## 1. 三種「事件」不要混用

| 名稱 | 在哪裡 | 用途 | 持久性 |
|---|---|---|---|
| 領域事件（domain event） | `internal/<模組>/domain/events.go`，Go struct | 聚合方法回報「發生了什麼」，供 app 翻譯 | 不持久，只在記憶體 |
| 即時事件（realtime event） | `platform/realtime.Event`；payload 型別由 `api/events.yaml` 產生到 `internal/eventgen` | 推給 WebSocket 客戶端 | 寫進 outbox，發布後保留 3 天供除錯。**唯二例外**（commit 後直接發布、不經 outbox）：系統訊息、聊天快速通道，見 §2.5 |
| 通知（notification） | `messaging.notifications` | 使用者的個人通知列表 | 存 PostgreSQL，建立後保留 7 天（`messaging.notification-retention` 清除）；使用者可提早刪除，帳號清除時一併刪除 |

翻譯只發生在各模組的 `app/events.go`：

```go
func (s *Service) publish(ctx context.Context, tx db.Tx, evs []domain.Event) error {
    var rt []realtime.Event
    var notes []messaging.Notification
    for _, e := range evs {
        switch e := e.(type) {
        case domain.MemberJoined:
            rt = append(rt, realtime.ToRoom(realtime.PartyRoom(e.PartyID), "party.member_joined", eventgen.PartyMemberJoined{...}))
            rt = append(rt, listChanged(e.Scope, e.GuildID, e.PartyID, e.Revision))
            notes = append(notes, messaging.Notification{AccountID: e.LeaderAccountID, Type: "party.member_joined", ...})
        // 每個領域事件都必須有 case；default 回 error，避免漏翻
        }
    }
    if err := s.messaging.Notify(ctx, tx, notes); err != nil { return err }
    return s.outbox.Enqueue(ctx, tx, rt...)
}
```

## 2. Outbox

### 2.1 表 `platform.outbox_events`

| 欄位 | 說明 |
|---|---|
| `id bigint identity` | 全域遞增，也是送給客戶端的 `id` |
| `room text` | 目標房間 |
| `type text` | 事件類型 |
| `data jsonb` | payload（符合 `api/events.yaml` 中的 schema） |
| `created_at`, `published_at`, `failed_at`, `attempts`, `last_error` | 派送狀態 |

索引：`(id) WHERE published_at IS NULL AND failed_at IS NULL`。

### 2.2 寫入（`outbox.Writer.Enqueue(ctx, tx, events...)`）

- 只能在交易內呼叫；同一交易執行 `pg_notify('outbox', '')` 喚醒派送者（commit 時才送出）。
- payload 內容規則以 [design/05 §2.3](../design/05-realtime-notification-chat.md#23-訊息格式) 為唯一定義（ID + `revision` + 前端無法不打 REST 就顯示的最少欄位；不放敏感資料）。
- GUILD 範圍的資料只能送到 `guild:*`、`party:*`、`account:*` 房間，不得送 `parties:public`（測試必須涵蓋）。

### 2.3 派送者（只在 worker leader 執行）

1. `LISTEN outbox`；被喚醒或每 1 秒輪詢。
2. 交易內 `SELECT … WHERE published_at IS NULL AND failed_at IS NULL ORDER BY id LIMIT 500 FOR UPDATE SKIP LOCKED`。
3. 依 id 順序 `PUBLISH rt:events <json>`（Redis pipeline）。
4. 成功 → `published_at = now()`；失敗 → `attempts++`、`last_error`，下輪重試。
5. 選出的事件中，`created_at` 已超過 2 分鐘的（不論原因是 Redis 失敗或派送者停擺）→ 不個別發布，標記 `failed_at = now()`、計入指標，並在該批結束時 `PUBLISH rt:control system.resync` 一次；gateway 收到後對本機所有連線送 `system.resync`。
6. 清除工作每日刪除 3 天前已發布或已失敗的列。

### 2.4 內部控制頻道 `rt:control`

不經 outbox、直接發布，用於程序間協調：`session.revoked {session_id}`、`account.sessions_invalidated {account_id}`、`system.resync {}`。所有 api 實例訂閱。

### 2.5 不經 outbox 的直接發布（`realtime.Publisher.PublishDirect`）

只允許下列兩種，新增需 ADR：

| 種類 | 呼叫位置 | 規則 |
|---|---|---|
| 系統訊息（在線人數） | stats 排程工作 | 與資料庫無關 |
| 聊天快速通道（`chat.message_created`） | messaging 的 `SendChatMessage` 用例，**交易 commit 之後** | 只發布已 commit 的訊息；`id` 用聊天訊息 ID；發布失敗只記日誌與指標 `realtime_direct_publish_failed_total`，不重試、不讓發送失敗 |

`PublishDirect` 不得在交易 callback 內呼叫（違反交易規則），也不得用於任何其他業務事件。

## 3. WebSocket gateway（`platform/realtime`）

### 3.1 房間授權

```go
type RoomAuthorizer interface {
    Prefix() string                                                        // "party"、"guild"…
    Authorize(ctx context.Context, p principal.Principal, roomID string) (bool, error)
}
```

- 每個房間前綴由擁有模組註冊一個 authorizer（`module.Rooms()`）；`account:`、`lobby`、`broadcast`、`parties:public` 由 platform 內建。
- 授權只在 subscribe 時執行。之後資格改變靠 `subscription.revoked` 控制事件（由擁有模組在同一交易 enqueue 到 `account:{id}` 房間，gateway 看到後移除該帳號在 `data.room` 的訂閱，**不轉送給客戶端以外的人**）。

### 3.1.1 客戶端寫入操作（`ClientOpHandler`）

```go
type ClientOpHandler interface {
    Op() string                                              // 例如 "chat.send"
    RateLimitClass() string                                  // 例如依房間回傳 "chat_party"；gateway 先限流再呼叫
    Handle(ctx context.Context, p principal.Principal, req json.RawMessage) (json.RawMessage, error) // 回傳 ack 的 data；error 為 apperr
}
```

- 目前只有 messaging 註冊 `chat.send`。新增客戶端寫入操作需 ADR（預設所有寫入走 HTTP）。
- gateway 流程：解析 → 需要 session 則檢查 → 依 `RateLimitClass` 限流 → `Handle` → 回 `ack`／`error`（`code` 使用契約中同一份 `ErrorCode`）。
- `Handle` 只做轉換，業務邏輯在 app 用例（例如 `SendChatMessage`）；與 httpapi 一樣不得含業務判斷。

### 3.2 連線規則

| 項目 | 值 |
|---|---|
| ping 間隔 | 30 秒；pong 逾時 60 秒 |
| pong 時 | 呼叫 `principal.Resolver.Touch`（identity 實作，節流 10 分鐘）＋ `realtime.PresenceTracker.Renew`（stats 實作，在線租約） |
| 讀取上限 | 8 KB／訊息（`chat.send` 的本文長度另依聊天規則以字元數檢查） |
| 每連線送出緩衝 | 256；滿了以 close code 4429 關閉 |
| 每帳號連線上限 | 10（Redis 計數，Redis 不可用時退回單機計數） |
| session 撤銷 | close code 4401 |
| 伺服器關機 | close code 1001，客戶端應重連到其他實例 |
| Redis 重新連上 | 對本機全部連線送 `system.resync` |

### 3.3 客戶端協定

見 [design/05 §2.3](../design/05-realtime-notification-chat.md#23-訊息格式)。新增事件類型、房間種類或控制訊息 = 改 `api/events.yaml` 並更新 design/05。

## 4. 排程工作（`platform/scheduler`）

### 4.1 Leader 選舉

- worker 程序用一條獨立連線取 `pg_try_advisory_lock(<固定常數>)`；取得者為 leader，執行所有工作與 outbox 派送。
- 連線中斷即視為失去 leadership，立刻停止所有工作；其他 worker 每 5 秒嘗試接手。
- 因此 worker 可以跑 2 個實例做熱備，不需要 Redis 鎖。

### 4.2 工作定義

```go
type Job struct {
    Name     string          // "<模組>.<kebab-case>"，scheduler.New 會檢查格式
    Every    time.Duration   // interval 工作；與 Cron 二擇一
    Cron     string          // cron 工作，標準 5 欄位，例如 "0 8 * * 4"
    Location *time.Location  // cron 工作必填；一律傳 config 的 GameLocation()（GAME_TIMEZONE）
    CatchUp  func(now, missed time.Time) bool // cron 工作錯過的時點要不要補跑；nil = 不補跑
    Run      func(ctx context.Context, scheduledFor time.Time) error
}
```

規則：
- **cron 工作**寫入 `platform.job_runs(job, scheduled_for, started_at, finished_at, status, error)`，`UNIQUE(job, scheduled_for)` 保證同一時點只跑一次；worker 啟動時依 `CatchUp` 判斷是否補跑錯過的時點。
- **interval 工作**不寫 `job_runs`，只記指標（次數、耗時、失敗）。
- 工作本體必須**冪等**：重跑同一個 `scheduledFor` 不會造成重複效果。
- 工作分批處理：每批（或每筆）一個交易，使用 `FOR UPDATE SKIP LOCKED`；處理前重新驗證條件。
- 單一項目失敗記錄錯誤後繼續處理下一項；整批失敗回傳 error（記指標，下輪再試）。
- 工作 context 會在關機時取消；收到取消時完成目前這筆後退出。

### 4.3 工作清單（新增工作要更新此表）

| 名稱 | 排程 | 模組 |
|---|---|---|
| `party.lifecycle-sweep` | 每 1 分鐘 | party |
| `identity.guest-expiry` | 每 5 分鐘 | identity |
| `identity.guest-purge` | 每 1 小時 | identity |
| `identity.session-purge` | 每日 04:00（`GAME_TIMEZONE`） | identity |
| `guild.weekly-match` | 週四 08:00（`GAME_TIMEZONE`），週期開始前可補跑 | guild |
| `messaging.chat-retention` | 每 10 分鐘 | messaging |
| `messaging.notification-retention` | 每 1 小時（刪除建立超過 7 天的通知） | messaging |
| `stats.daily-snapshot` | 每日 00:00:30（`GAME_TIMEZONE`），當日可補跑 | stats |
| `stats.online-broadcast` | 每 10 秒（數字沒變不送） | stats |
| `platform.outbox-dispatch` | 持續（LISTEN + 1 秒輪詢）。Phase 0 的 scheduler 只有 interval 與 cron 兩種；常駐工作類型在 Phase 2 項目 2.1 加入 | platform |
| `platform.outbox-retention` | 每日 | platform |
| `platform.idempotency-retention` | 每 1 小時 | platform |
| `moderation.telegram-update-retention` | 每日 | moderation |
