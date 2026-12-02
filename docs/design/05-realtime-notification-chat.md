# 05 — 即時推播、通知、聊天

舊系統對照：`legacy-specs/websocket-protocol.md`、`legacy-specs/event_contract.md`、`legacy-specs/specs/notify.md`。新管線的設計理由見 [ADR-05](../adr/ADR-DRAFT-05-simplified-realtime-pipeline.md)。

## 1. 事件管線

```text
用例交易內：
  業務資料變更
  messaging.Notify(ctx, tx, ...)   → 寫 notifications（並查通知偏好）
  outbox.Enqueue(ctx, tx, events)  → 寫 platform.outbox_events，交易內 pg_notify('outbox')
commit

worker（leader）的 outbox 派送者：
  被 LISTEN 'outbox' 喚醒，或每 1 秒輪詢
  SELECT 未發布 ORDER BY id LIMIT 500 FOR UPDATE SKIP LOCKED
  依 id 順序 PUBLISH 到 Redis 頻道 rt:events
  UPDATE published_at
  發布失敗 → attempts++，下輪重試
  事件建立已超過 2 分鐘仍未發布（不論是 Redis 失敗或派送者停擺造成的積壓）
    → 不再個別發布，標記 failed_at，並對所有 gateway 廣播一次 system.resync（客戶端重抓）

每個 api 實例的 gateway：
  SUBSCRIBE rt:events → 依 room 找本機訂閱者 → 寫入各連線的送出緩衝
```

| 取消的舊機制 | 原因 |
|---|---|
| 兩階段投影收據、`projection_*` 欄位 | 通知在指令交易內同步寫入，不需要事後投影 |
| Redis Stream、每台 gateway 的 consumer group、收據查詢、去重 key | Pub/Sub 即可；推播本來就只是提示，資料以 REST 為準 |
| 3 個死信區與 `outbox-replay` 工具 | 過期的推播沒有重送價值；失敗留在 outbox 供觀察 |
| guide 自製的 Redis outbox | 所有隊伍都在 PostgreSQL，走同一條 outbox |
| 角色投影事件 `system:character:*` | 不再複製角色資料 |

**不經 outbox 的即時事件**（只有這兩種，新增需 ADR）：

| 種類 | 做法 | 為什麼可以不經 outbox |
|---|---|---|
| 系統訊息（在線人數） | stats 工作直接 PUBLISH 到 `broadcast` | 與資料庫無關 |
| **聊天快速通道** `chat.message_created` | messaging 的發送用例在交易 commit **之後**，由收到請求的 api 實例直接 PUBLISH 到 `rt:events` | 聊天訊息本身已存在 `chat_messages`；推播遺失時，客戶端在重連或 `system.resync` 後從聊天歷史補回。省掉派送者一跳與 outbox 的兩次寫入，延遲最低 |

聊天快速通道的發布失敗（Redis 不可用）只記錄日誌與指標，不重試、不影響發送結果。

## 2. WebSocket gateway

### 2.1 連線與身分

- `GET /ws`：以同一顆 `oneshort_session` cookie 驗證；沒有 session 也能連線，但只能訂閱公開房間。
- 必須通過 Origin 白名單檢查。
- 心跳：伺服器每 30 秒 ping；收到 pong 時呼叫 `principal.Resolver.Touch`（identity 實作，節流同 HTTP），**這就是「WebSocket 算活動」的實作點**。
- Session 撤銷：收到 `rt:control` 的 `session.revoked` → 關閉該 session 的所有連線（close code 4401）。
- **自動訂閱**（沿用舊行為）：連線建立後，伺服器自動訂閱 `broadcast`；有 session 時再自動訂閱 `account:{accountId}`。客戶端不需要、也不能自己訂閱別人的 `account:` 房間。其他房間由客戶端依頁面需要訂閱，斷線重連後要重送。
- 每帳號連線上限 10（以 Redis 計數，跨實例；Redis 不可用時退回單機計數），超過時 upgrade 直接回 429 `REQUEST_RATE_LIMITED`。
- **沒有 session 的匿名連線**以 client IP 計數，同一 IP 最多 50 條（限流類別 `ws_anonymous`，[framework/07 §6](../framework/07-security.md#6-限流platformratelimit)；刻意變更 C31）。50 是考慮網咖、學校、公司共用 IP 的情況。
- 單一 frame 上限 8 KiB（沿用舊系統）。

### 2.2 房間

| 房間 | 訂閱資格（`RoomAuthorizer`，由擁有模組註冊） |
|---|---|
| `account:{accountId}` | 本人（取代舊 `actor:{id}`，訪客與會員相同） |
| `party:{partyId}` | 隊伍狀態（不含聊天）。`party.GetMemberCapabilities`：成員、管理者（公會隊伍含會長、幹部）、QUICK visitor；有待審申請者只能收自己的個人事件，不能訂隊伍房間（沿用舊規則） |
| `party:{partyId}:chat` | 隊伍聊天。只有成員（隊長與已加入的隊員）；visitor、待審者、只因幹部身分能管理的公會幹部都不行（沿用舊規則：能看隊伍更新不代表能讀聊天） |
| `parties:public` | 任何人（取代舊 `parties:global`）；只會收到 PUBLIC 隊伍的列表變動 |
| `guild:{guildId}` | 有效公會成員 |
| `guild:{guildId}:officers` | 會長、幹部 |
| `lobby` | 任何人 |
| `broadcast` | 任何人（系統公告、跑馬燈、在線人數） |

**隊伍聊天的房外提示**（已確認 Q14，刻意變更 C34）：不做舊系統「快速隊伍聊天複製到成員個人房」的鏡射。前端在使用者是某隊成員期間，即使不在隊伍頁面也持續訂閱該隊的 `party:{id}:chat`，就能做房外提示；伺服器每則聊天只發布一次。

授權只在**訂閱時**做一次。資格消失時由事件撤銷，不再每個 frame 重新查資料庫：
- 擁有模組在資格消失的同一交易內 enqueue 控制事件 `subscription.revoked`。
- gateway 收到後，先移除該帳號的相關訂閱，再處理後續事件，所以同一順序之後的事件不會送到已失去資格的連線。
- **撤銷範圍**（已確認 Q21）。`subscription.revoked` 可以指定單一房間，或「某公會的所有隊伍房間」這類範圍：

  | 事件 | 撤銷 |
  |---|---|
  | 離隊、被踢、隊伍關閉（含合併、過期造成的移出） | 該隊的隊伍房間與聊天房間 |
  | 離開公會、被踢出公會、公會解散 | `guild:{id}`、`guild:{id}:officers`，以及該公會中他已無權觀看的公會隊伍房間 |
  | 降職（幹部 → 一般成員） | `guild:{id}:officers`，以及只靠幹部身分才能看的公會隊伍房間 |
  | session 撤銷、帳號清除 | 由 `session.revoked` 直接關閉連線，不另外送 |

### 2.3 訊息格式

伺服器 → 客戶端：

```json
{ "id": "184467", "room": "party:0193…", "type": "party.member_joined", "data": { "party_id": "0193…", "revision": 12 }, "ts": "2026-12-01T08:00:00Z" }
```

客戶端 → 伺服器：

| op | 內容 | 成功回覆 |
|---|---|---|
| `subscribe` | `{"op":"subscribe","ref":"r1","room":"party:…"}` | `{"op":"ack","ref":"r1"}` |
| `unsubscribe` | `{"op":"unsubscribe","ref":"r2","room":"party:…"}` | `{"op":"ack","ref":"r2"}` |
| `chat.send` | `{"op":"chat.send","ref":"r3","room":"party:…","client_msg_id":"<uuid>","body":"…"}`；`room` 只能是 `party:{id}:chat`、`guild:{id}`、`lobby`；公會房間改送 `body_html`（見 §4） | `{"op":"ack","ref":"r3","data":{"message_id":"…","created_at":"…"}}` |

- `ref`：客戶端自訂的請求代號，用來對應回覆。
- 失敗回覆：`{"op":"error","ref":"r3","code":"<ErrorCode>","message":"…"}`，`code` 使用契約中同一份 `ErrorCode`（例如 `REQUEST_RATE_LIMITED`、`ACCESS_SESSION_REQUIRED`）。
- `chat.send` 需要 session，是**唯一**的聊天發送方式（沒有 HTTP 發送端點）。
- `id`（伺服器 → 客戶端）：經 outbox 的事件是 outbox id（全域遞增）；聊天快速通道的事件是聊天訊息 ID；系統訊息為空。
- `data` 的內容規則（全系統唯一定義）：識別資料（ID）＋ `revision`，再加上「前端不打 REST 就無法即時顯示」的最少欄位。例如 `chat.message_created` 帶訊息 ID、本文、發送者角色 ID 與發送當下的顯示名稱、時間；`party.member_joined` 只帶 ID 與 revision。**不得**放密碼、token、聯絡方式等敏感資料。
- 事件 payload 的 schema 定義在 `api/events.yaml`，前端與後端（`internal/eventgen`）型別都由它產生。

### 2.4 背壓與重新同步

- 每連線送出緩衝 256 則。**緩衝滿時直接關閉連線**（close code 4429），客戶端重連後重抓；不再靜默丟訊息。
- 兩種情況會送 `{"type":"system.resync"}`：gateway 與 Redis 的連線**恢復後**，對本機所有連線送；派送者跳過過期積壓事件時（§1），對所有 gateway 廣播。
- 客戶端規則：重連或收到 `system.resync` → 重新訂閱並以 REST 重新讀取目前畫面資料。

## 3. 通知

- 表：`messaging.notifications(id, account_id, type, data jsonb, read_at, created_at)`、`messaging.notification_preferences(account_id, party_invites, application_status, discord_dm, marketing)`。
- `messaging.Notify(ctx, tx, []Notification)`：在呼叫者交易內**先查偏好再寫入**（舊系統偏好存了但從未生效，刻意變更 C9）。寫入後同交易 enqueue `notification.created` 到 `account:{id}`。
- 哪些事件會成為個人通知：沿用舊 `event_contract.md` 中標記為 `durable-notification-event` 的類型。
- **通知類型與偏好的對照**（已確認 Q18）。偏好只決定「要不要寫入通知列表」，隊伍房間的即時事件照常送：

  | 偏好欄位 | 控制的通知（收件者） |
  |---|---|
  | `application_status` | 我的申請被接受、被拒絕、被自動取消（申請者） |
  | `party_invites` | 我的隊伍有新申請、有人加入、有人離隊（隊長） |
  | 不可關閉 | 被踢出、隊伍解散、隊伍過期、閒置自動關閉、閒置提醒、隊伍狀態變更（滿員開打等） |
  | `discord_dm`、`marketing` | 目前沒有對應功能，只儲存 |

  兩個可關閉的偏好預設都是開啟（沿用舊系統預設）。新增通知類型時要在這張表登記屬於哪一列。
- **儲存位置（已確認）**：會員與訪客的通知全部存 PostgreSQL。評估過改放 Redis：寫入只快不到 1 毫秒，但只能在 commit 後寫（會因當機漏通知、需補償機制），且 Redis 會變成不能清空，違反 ADR-DRAFT-01，因此不採用。
- 訪客的通知隨訪客帳號清除一起刪除。
- **保留期限（已確認，刻意變更 C30）**：每則通知建立後保留 7 天，不論已讀與否，由 `messaging.notification-retention` 工作每小時刪除到期資料。索引 `(created_at)` 支撐刪除。
- 列表 keyset 分頁；未讀數（部分索引 `(account_id) WHERE read_at IS NULL`）、標記已讀、全部已讀、刪除、刪除所有已讀，行為同舊系統。

## 4. 聊天

- 表：`messaging.chat_messages(id bigint identity, channel_type, channel_id, sender_character_id, client_msg_id, body, body_html, created_at)`；`channel_type` = `PARTY`／`GUILD`／`LOBBY`；`UNIQUE(sender_character_id, client_msg_id)` 讓重送不會重複貼文。
- sender 只存角色 ID，顯示資料 JOIN `character_profiles_v`。
- **發送**（已確認：只用 WebSocket，不做 HTTP 備援）：
  1. 前端只以 WebSocket `chat.send` 發送，必帶 `client_msg_id`（UUID，由客戶端產生）。WebSocket 斷線期間不能發送：前端應停用輸入框或把待送訊息暫存在本機，重連後用**同一個** `client_msg_id` 重送（伺服器去重，不會重複貼文）。
  2. gateway 依 `chat_lobby`／`chat_party`／`chat_guild` 類別在交易**之前**限流（限流會呼叫 Redis，不得放進交易），再呼叫 messaging 用例 `SendChatMessage`：交易內授權 → 插入訊息（`client_msg_id` 重複時回傳既有訊息，視為成功）→ commit。
  3. commit 後走**聊天快速通道**直接發布 `chat.message_created`（§1），再回覆 ack。
  4. 客戶端以訊息 ID 排序顯示；可先樂觀顯示，收到 ack 後以正式 ID 取代。
- 讀取歷史仍走 HTTP `GET /parties/{id}/messages`、`/lobby/messages`、`/guilds/{id}/messages`（重連、resync 後補資料用）。
- 權限：隊伍聊天 → `party.GetMemberCapabilities`；公會聊天 → 公會會員；大廳 → 任何有 session 的人（訪客必須先建立訪客 session）。
- 保留：隊伍與大廳最近 100 則、最多 24 小時；公會最近 100 則、最多 30 天。查詢以條件取最近 100 則；`messaging.chat-retention` 工作每 10 分鐘刪除過期訊息。
- 隊伍關閉時，party 在同一交易內呼叫 `messaging.DeletePartyChat`（沿用舊行為）。
- 公開 view `messaging.party_chat_activity_v(party_id, created_at)`：隊伍聊天訊息的時間，給 party 的閒置掃描判斷「聊天也算活動」（design/03 §3）。由索引 `(channel_type, channel_id, created_at DESC)` 支撐，這個索引本來就用於讀取最近 100 則。發聊天時不呼叫 party、不寫隊伍資料。
- 限流：每帳號每頻道類型，類別與數值見 [framework/07 §6](../framework/07-security.md#6-限流platformratelimit)（大廳 `chat_lobby`、隊伍 `chat_party`、公會 `chat_guild`）。
- 內容（已確認）：
  - **隊伍、大廳**：純文字，存 `body`，原樣儲存、前端以文字渲染；上限 2000 字元（沿用舊系統，以 Unicode 字元計）。
  - **公會**：允許 HTML，存 `body_html`；寫入時以 `platform/sanitize` 的公會 HTML 白名單清洗（與公會公告同一份 policy），清洗後沒有可見文字視為驗證失敗。前端以 HTML 渲染。
  - **公會長度**（已確認 Q19，刻意變更 C33）：以清洗後**看得到的文字**計，上限 10000 字元；另外清洗後的 HTML 全長上限 20000 字元，防止用大量標籤塞爆。舊系統是用 HTML 全長計 10000，標籤也算字數。
  - 資料庫約束：`channel_type='GUILD'` 時 `body_html` 必填、`body` 為空；其他頻道相反。
  - `chat.send`：隊伍、大廳房間送 `body`；公會房間送 `body_html`；送錯欄位回 `REQUEST_VALIDATION_FAILED`。`chat.message_created` 事件依頻道帶 `body` 或 `body_html`。

## 5. 事件命名與清單

- 命名：`<聚合>.<過去式動作>`，snake_case，例如 `party.member_joined`、`party.closed`、`guild.member_left`、`notification.created`、`chat.message_created`。
- 列表失效事件統一為 `parties.changed { party_id, revision }`：PUBLIC 隊伍送 `parties:public`，GUILD 隊伍送 `guild:{id}`。不確定 scope 時不送。
- 完整事件清單以舊系統 34 種事件為基準，在 `api/events.yaml` 逐一定義；取消的只有角色投影與 ready-check 相關事件。

## 6. messaging 對其他模組的公開介面（`internal/messaging` 根套件）

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `Notify(ctx, tx, []Notification)` | 所有業務模組 | 在呼叫者交易內依偏好寫入通知並 enqueue `notification.created` |
| `DeletePartyChat(ctx, tx, partyID)` | party | 隊伍關閉時刪除隊伍聊天 |

messaging 也實作 `identity.MergeParticipant`（通知依帳號搬移、聊天 sender 改角色），並向 gateway 註冊 `chat.send` 的處理器（介面 `realtime.ClientOpHandler`，定義在 platform、由 messaging 實作）。聊天權限判斷呼叫 `party.GetMemberCapabilities` 與 `guild.GetMemberRole`。
