# 框架 06 — 事件、outbox、WebSocket、排程工作

設計背景見 [design/05](../design/05-realtime-notification-chat.md)。本文是實作規範。

## 1. 三種「事件」不要混用

| 名稱 | 在哪裡 | 用途 | 持久性 |
|---|---|---|---|
| 領域事件（domain event） | 模組內 `domain.go`（或 `events.go`），Go struct | 聚合方法回報「發生了什麼」，供 `events.go` 翻譯 | 不持久，只在記憶體 |
| 即時事件（realtime event） | `platform/realtime.Event`；payload 型別手寫在 `internal/events`（登記在 `events.All`） | 推給 WebSocket 客戶端 | 寫進 outbox，發布後保留 3 天供除錯。**例外**（commit 後直接發布）：系統訊息、聊天快速通道不經 outbox；撤銷快速通道是 outbox 之外的額外發布，見 §2.5 |
| 通知（notification） | `messaging.notifications` | 使用者的個人通知列表 | 存 PostgreSQL，建立後保留 7 天（`messaging.notification-retention` 清除）；使用者可提早刪除，帳號清除時一併刪除 |

翻譯只發生在各模組的 `events.go`：

```go
func (s *Service) publish(ctx context.Context, tx db.Tx, evs []domain.Event) error {
    var rt []realtime.Event
    var notes []messaging.Notification
    for _, e := range evs {
        switch e := e.(type) {
        case domain.MemberJoined:
            rt = append(rt, realtime.ToRoom(realtime.PartyRoom(e.PartyID), "party.member_joined", events.PartyMemberJoined{...}))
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
| `data jsonb` | payload（對應 `internal/events` 的 struct） |
| `created_at`, `published_at`, `failed_at`, `attempts`, `last_error` | 派送狀態 |

索引：
- `outbox_events_pending_idx`：`(id) WHERE published_at IS NULL AND failed_at IS NULL`（派送者拉取未發布批次與計算待派送統計）。
- `outbox_events_finished_idx`：`(COALESCE(published_at, failed_at)) WHERE published_at IS NOT NULL OR failed_at IS NOT NULL`（每日保留清除工作刪除 3 天前已完成事件）。

### 2.2 寫入（`outbox.Writer.Enqueue(ctx, tx, events...)`）

- 只能在交易內呼叫；同一交易執行 `pg_notify('outbox', '')` 喚醒派送者（commit 時才送出）。
- payload 內容規則以 [design/05 §2.3](../design/05-realtime-notification-chat.md#23-訊息格式) 為唯一定義（ID + `revision` + 前端無法不打 REST 就顯示的最少欄位；不放敏感資料）。
- GUILD 範圍的資料只能送到 `guild:*`、`party:*`、`account:*` 房間，不得送 `parties:public`（測試必須涵蓋）。

### 2.3 派送者（只在 worker leader 執行）

1. `LISTEN outbox`；被喚醒或每 1 秒輪詢。
2. **無鎖**讀取一批：`SELECT … WHERE published_at IS NULL AND failed_at IS NULL ORDER BY id LIMIT 500`。只有 leader 執行派送，所以不需要 `FOR UPDATE`；讀取不開讀寫交易。
3. 依 id 順序 `PUBLISH rt:events <json>`（Redis pipeline）。**Redis 呼叫在任何交易之外**，遵守鐵則 1。
4. 以一個短交易更新結果：成功 → `published_at = now()`；失敗 → `attempts++`、`last_error`，下輪重試。leader 在第 3、4 步之間交接時，同一事件可能被新 leader 再發布一次；推播本來就是提示、`subscription.revoked` 是冪等的，所以可以接受。
5. 選出的一般事件中，`created_at` 已超過 2 分鐘的（不論原因是 Redis 失敗或派送者停擺）→ 不個別發布，標記 `failed_at = now()`、計入指標，並在該批結束時 `PUBLISH rt:control system.resync` 一次；gateway 收到後先移除本機私密房間訂閱、再對本機所有連線送 `system.resync`（[design/05 §2.2](../design/05-realtime-notification-chat.md#22-房間)）。**`subscription.revoked` 不套用這條規則**，一律重試到送達。
6. 清除工作每日刪除 3 天前已發布或已失敗的列。

### 2.4 內部控制頻道 `rt:control`

不經 outbox、直接發布，用於程序間協調：`session.revoked {session_id}`、`account.sessions_invalidated {account_id}`、`system.resync {}`。所有 api 實例訂閱。

- 實作在 `platform/realtime/control.go`（`realtime.Control`）：訊息是 JSON `{"type": "...", "session_id": "..."}`；`Run` 訂閱到 ctx 取消為止，Redis 斷線時以 100 毫秒到 5 秒的退避重試，閒置 30 秒送 PING 偵測半開連線。每次訂閱建立（含重連）後呼叫 `ControlHandlers.Reset`，依賴訊息維持的快取要整個清空。
- 目前已有 `session.revoked`、`account.sessions_invalidated` 與 `system.resync`（outbox 派送者跳過過期積壓事件時廣播）。

### 2.5 commit 後的直接發布（`realtime.Publisher.PublishDirect`）

只允許下列三種，新增需 ADR：

| 種類 | 呼叫位置 | 規則 |
|---|---|---|
| 系統訊息（在線人數、線上角色名單變動） | stats 每 10 秒比對，首次取得或變動時直接發布 | 連線數依 Redis 租約。角色名單用 PostgreSQL 重驗工作階段，事件僅提示重讀。兩者都不隨業務寫入發布，漏收後在重連或 `system.resync` 時重讀 |
| 聊天快速通道（`chat.message_created`） | messaging 的 `sendMessage` 用例，**交易 commit 之後** | 只發布已 commit 的訊息；`id` 用聊天訊息 ID；發布失敗只記日誌與指標 `realtime_direct_publish_failed_total`，不重試、不讓發送失敗 |
| 撤銷快速通道（`subscription.revoked`） | 撤銷資格的用例（離隊、踢人、關隊、離會、降職、解散、訪客身分結束），**交易 commit 之後** | 同一事件**仍必須**在交易內寫進 outbox。直接發布只是讓撤銷不晚於聊天快速通道。由 `outbox.Writer`（注入 `outbox.WithDirectPublisher`）在交易內自動透過 `db.AfterCommit` 收集撤銷事件，commit 成功後發布。rollback 或重試時不發布 |

`PublishDirect` 不得在交易 callback 內呼叫（違反交易規則），也不得用於任何其他業務事件。

撤銷事件直接發布時，使用批次寫入當下由 PostgreSQL 回傳的 outbox ID 與事件內容。兩條路徑可能以任一順序抵達。gateway 用同一個 ID 辨識重複投遞，在處理訂閱變更的鎖內忽略重複的撤銷，避免新訂閱被舊事件移除。不同 ID 必須各自處理，不能只保留目前最大的序號。

## 3. WebSocket gateway（`platform/realtime`）

### 3.1 房間授權

```go
type RoomAccess struct {
    Allowed bool
    AfterID int64
}

type RoomAuthorizer interface {
    Prefix() string                                                        // "party"、"guild"…
    Authorize(ctx context.Context, p principal.Principal, roomID string) (RoomAccess, error)
}
```

- 每個房間前綴由擁有模組註冊一個 authorizer（`module.Rooms()`）；`account:`、`lobby`、`broadcast`、`parties:public` 由 platform 內建。
- `Allowed` 決定可否訂閱。`AfterID` 為 0 時不設訊息下界。大於 0 時，gateway 只轉送 ID 能解析為十進位整數且大於該值的事件。隊聊借此排除其他實例遲送的入隊前訊息。重複訂閱只允許提高下界，同時更換訂閱版本，使原本排隊中的訊息失效。
- 授權只在 subscribe 時執行。之後資格改變靠 `subscription.revoked` 控制事件（由擁有模組在同一交易 enqueue 到 `account:{id}` 房間，commit 後再經撤銷快速通道直接發布一次；gateway 看到後移除該帳號在 `data.room` 的訂閱，**不轉送給客戶端以外的人**；重複收到時不做任何事）。
- Redis 重新連上、或收到 `system.resync` 時，gateway 先移除本機所有連線的私密房間訂閱、清 session 快取並重新解析每條連線的 session（已撤銷的以 4401 關閉，補上 Redis 斷線期間遺失的 `session.revoked`），再送 `system.resync`，讓客戶端重新訂閱、重新授權（見 [design/05 §2.2](../design/05-realtime-notification-chat.md#22-房間)）。

### 3.1.1 客戶端寫入操作（`ClientOpHandler`）

```go
type ClientOpHandler interface {
    Op() string                                                                                  // 例如 "chat.send"
    RateLimitClass(req json.RawMessage) ratelimit.Class                                          // 依請求內容回傳限流類別（例如 "chat_party"）；空字串表示略過限流
    Handle(ctx context.Context, p principal.Principal, req json.RawMessage) (json.RawMessage, error) // 回傳 ack 的 data；error 為 apperr
    Contract() (request, ack any)                                                                // 請求（ClientFrame 之外的欄位）與 ack data 的型別零值，供 make contract 匯出
}
```

- 目前只有 messaging 註冊 `chat.send`。新增客戶端寫入操作需 ADR（預設所有寫入走 HTTP）。操作要加進組裝根的 `clientOps()`，請求 struct 的必填欄位標 `binding:"required"`（只供契約標示，不經 Gin 驗證），完成後執行 `make contract`。
- `direct:{roomId}` 由 messaging 授權，`chat.send` 的本文只送原房間。`direct.room_changed` 經 outbox 發到當事人的帳號房，離開另送 `subscription.revoked` 並使用撤銷快速通道。
- gateway 流程：解析 → 需要 session 則檢查 → 依 `RateLimitClass` 限流 → `Handle` → 回 `ack`／`error`（`code` 使用契約中同一份 `ErrorCode`）。
- `Handle` 只做轉換，業務邏輯在用例（例如 `sendMessage`）；與 HTTP handler 一樣不得含業務判斷。

### 3.2 連線規則

| 項目 | 值 |
|---|---|
| ping 間隔 | 30 秒；pong 逾時 60 秒 |
| pong 時 | 呼叫 `principal.Resolver.Touch`（identity 實作，節流 10 分鐘）＋ `realtime.PresenceTracker.Renew`（stats 實作，連線 ID 與 session ID 一起續租。匿名連線只有連線 ID） |
| 讀取上限 | 會員對 `guild:{id}` 的 `chat.send` 每則 128 KiB，其餘每則 8 KiB。超過上限以 1009 關閉連線，本文長度另依聊天規則以字元數檢查 |
| 每連線送出緩衝 | 256；滿了以 close code 4429 關閉 |
| 每帳號連線上限 | 10（Redis 計數，Redis 不可用時退回單機計數） |
| session 撤銷 | close code 4401 |
| 伺服器關機 | close code 1001，客戶端應重連到其他實例 |
| Redis 重新連上 | 先移除本機私密房間訂閱、清 session 快取、重新解析每條連線的 session（已撤銷的關閉），再對本機全部連線送 `system.resync` |

### 3.3 客戶端協定

見 [design/05 §2.3](../design/05-realtime-notification-chat.md#23-訊息格式)。新增事件類型、房間種類或控制訊息 = 改 `internal/events` 並更新 design/05。

## 4. 排程工作（`platform/scheduler`）

### 4.1 Leader 選舉

- worker 程序用一條獨立連線取 `pg_try_advisory_lock(<固定常數>)`；取得者為 leader，執行所有工作與 outbox 派送。
- 連線中斷即視為失去 leadership，立刻停止所有工作；其他 worker 每 5 秒嘗試接手。
- 因此 worker 可以跑 2 個實例做熱備，不需要 Redis 鎖。

### 4.2 工作定義

```go
type Job struct {
    Name       string          // "<模組>.<kebab-case>"，scheduler.New 會檢查格式
    Every      time.Duration   // interval 工作；與 Cron、Continuous 三擇一
    Cron       string          // cron 工作，標準 5 欄位，例如 "0 8 * * 4"
    CronSecond int             // cron 工作的固定秒數 0 至 59，預設為 0
    Location   *time.Location  // cron 工作必填；一律傳 gamecalendar.Location（Asia/Taipei 常數）
    CatchUp    func(now, missed time.Time) bool // cron 工作錯過的時點要不要補跑；nil = 不補跑
    Continuous bool            // 常駐工作：成為 leader 後持續執行直到失去 leader 或 ctx 取消，異常返回時自動重啟
    Run        func(ctx context.Context, scheduledFor time.Time) error
}
```

規則：
- **cron 工作**寫入 `platform.job_runs(job, scheduled_for, started_at, finished_at, status, error, attempts)`，`UNIQUE(job, scheduled_for)` 保證同一時點不會同時跑兩次；worker 啟動時依 `CatchUp` 判斷是否補跑錯過的時點。
- `status`：`RUNNING`、`SUCCEEDED`、`PARTIAL`（部分項目失敗）、`FAILED`。`SUCCEEDED` 的時點不再執行；`FAILED`、`PARTIAL`，以及 leader 中斷後殘留超過 10 分鐘的 `RUNNING`，在 `CatchUp` 仍回 true 的期間每 10 分鐘重試一次（`attempts` 加 1，最多重試 5 次，也就是 `attempts` 最多 6）。因為工作本體冪等，重試只會補做沒完成的項目。`CatchUp` 為 nil 的工作不補跑也不重試。
- 工作本體回傳 `scheduler.Partial(err)` 代表部分項目失敗（記為 `PARTIAL`），回傳其他錯誤記為 `FAILED`。
- `FAILED`、`PARTIAL` 計入 `job_runs_total{status}`，觸發「排程工作失敗」告警（[11 §6](11-observability.md#6-告警規則grafana-alerting--telegram)）。
- **interval 工作**不寫 `job_runs`，只記指標（次數、耗時、失敗）。
- 工作本體必須**冪等**：重跑同一個 `scheduledFor` 不會造成重複效果。
- 工作分批處理，每批或每筆一個交易。使用 `FOR UPDATE SKIP LOCKED` 略過鎖定列，訪客過期時則以 [`FOR NO KEY UPDATE SKIP LOCKED`](04-data-and-transactions.md#53-聚合根鎖) 鎖帳號。取得鎖後重新驗證條件。
- 單一項目失敗記錄錯誤後繼續處理下一項；整批失敗回傳 error（記指標，下輪再試）。
- 工作 context 會在關機時取消；收到取消時完成目前這筆後退出。

### 4.3 工作清單（新增工作要更新此表）

| 名稱 | 排程 | 模組 |
|---|---|---|
| `party.lifecycle-sweep` | 取得 leader 後立即執行，之後每分鐘。每批讀 200 支公開或公會候選隊伍，每隊獨立交易。閒置 60 分鐘隱藏、115 分鐘最後提醒，至少再留 5 分鐘。見 [隊伍生命週期](../design/03-party.md#3-聚合與狀態機) | party |
| `party.password-grant-retention` | 每 1 小時（刪除過期的密碼檢視授權） | party |
| `identity.guest-expiry` | 每 5 分鐘。訪客已無有效 session 時，沿用登出的離隊、交接、取消申請及清除本人看房資格流程。已標記過期卻仍有隊伍資格者也補處理。每個帳號在交易提交後廣播本次撤銷的 session。單筆交易逾時記為該筆失敗，不影響後續帳號。另以每批 500 筆清除過期的 Discord 升級授權，授權期限在確認時即時檢查 | identity |
| `identity.guest-purge` | 每小時。僅清除已過期且無隊伍資格的訪客。若仍有未滿 24 小時的大廳或隊聊訊息，延後清除。曾入隊者還須等所有參與過的隊伍關閉超過 72 小時 | identity |
| `identity.session-purge` | 每日 04:00（遊戲時區） | identity |
| `guild.weekly-match` | 每週四 08:00（Asia/Taipei）配對下週場次。補跑及重試以原排程時點為準，到目標週一 00:00 即停止。每批按 ID 升序讀取最多 100 個公會，每個公會獨立交易。處理與重試規則見下方 | guild |
| `messaging.chat-retention` | 每 10 分鐘 | messaging 依頻道種類分批清理。大廳與隊伍保留 24 小時，私訊與公會保留 7 天。每批最多刪除 500 則，略過已鎖定的資料 |
| `messaging.notification-retention` | 每 1 小時（刪除建立超過 7 天的通知） | messaging |
| `stats.daily-snapshot` | 每日 00:00:30（遊戲時區），當日可補跑。讀取前一日活動與峰值，沒有任何活動紀錄時跳過，已保存的日期不覆寫（C142–C144） | stats |
| `stats.online-broadcast` | 每 10 秒 | stats 分別比較連線數與線上角色公開欄位摘要。首次取得或變動時各送 `system.online_count`、`system.online_characters_changed` |
| `platform.outbox-dispatch` | 持續（`Continuous: true`，LISTEN + 1 秒輪詢） | platform |
| `platform.outbox-retention` | 每日 04:15（遊戲時區），24 小時內可補跑 | platform |
| `platform.idempotency-retention` | 每 1 小時 | platform |
| `party.closed-retention` | 每日 04:45（台北時間），24 小時內可補跑。每批最多 100 支，每批一個交易：`FOR UPDATE SKIP LOCKED` 鎖住關團滿 7 天的隊伍，先刪公會配對對照再整隊刪除。部分批次失敗記為 `PARTIAL`（C174） | party |
| `guild.match-run-retention` | 每日 05:00（台北時間），24 小時內可補跑。每批最多 500 筆，刪除沒有隊伍指向的已生成紀錄，以及週期結束滿 7 天的草案與取消紀錄，在隊伍清理之後執行（C174） | guild |
| `identity.ban-retention` | 每日 05:15（台北時間），24 小時內可補跑。每批最多 500 筆，刪除解除或到期滿 7 天的封禁，永久與仍有效者不刪（C174） | identity |
| `platform.job-runs-retention` | 每日 05:30（台北時間），24 小時內可補跑。每批最多 500 筆，刪除已結束且滿 7 天的 `platform.job_runs`，`RUNNING` 不刪（C174） | platform（`scheduler.RetentionJobs`） |
| `moderation.telegram-update-retention` | 每日 04:30（台北時間），24 小時內可補跑。每批最多 500 筆，刪除收件已超過七天的更新編號。停用機器人仍執行 | moderation |

**每週公會配對（C113）**

- 只掃描原排程時點已建立、目前仍有效且目標週期沒有 `SCHEDULED` 紀錄的公會。以每批最後一個公會 ID 接續查詢，遇到單一公會失敗仍繼續處理後面的公會。
- [鎖住公會](04-data-and-transactions.md#53-聚合根鎖)後重查狀態。有隊伍生成時寫入 `SCHEDULED`／`GENERATED`。若該週期已有草案或生成紀錄，或此次配不成隊，寫入 `SCHEDULED`／`CANCELLED` 表示排程已處理，不列入生成歷史，也不發通知。重試時即使有人新加入，這些公會也不重算。
- 公會仍有效但鎖不到，或交易失敗，均不留下處理紀錄。部分公會失敗記為 `PARTIAL`，全部失敗記為 `FAILED`，依 §4.2 重試。週一 00:00 後，幹部仍可針對本週尚未開始的場次手動補配或確認草案。
