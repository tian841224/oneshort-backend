---
description: 即時推播、通知、訂閱撤銷、大廳、隊伍、公會與私訊聊天及訪客訊息保留規則
covers:
  - internal/platform/realtime/
  - internal/platform/outbox/
  - internal/messaging/
  - internal/identity/cleanup.go
  - internal/identity/guest_lifecycle.go
  - internal/party/guest_expiry.go
  - internal/app/
  - internal/events/
  - internal/platform/ratelimit/classes.go
  - db/queries/messaging/
  - db/migrations/20261207113000_messaging_chat.sql
  - db/migrations/20261207141529_global_chat_client_id.sql
  - db/migrations/messaging_integration_test.go
  - db/migrations/20261213140921_party_chat_access.sql
  - db/migrations/party_chat_integration_test.go
  - db/migrations/20261214115207_guild_chat.sql
  - db/migrations/20261227145025_chat_mention.sql
---

# 05 — 即時推播、通知、聊天

業務規則：見本文[附錄](#附錄通知聊天與即時更新業務規則)（通知、聊天、即時更新的對象與權限、事件收件對象；只含業務邏輯）。新管線的設計理由見 [ADR-05](../adr/ADR-DRAFT-05-simplified-realtime-pipeline.md)。

## 1. 事件管線

```text
用例交易內：
  業務資料變更
  messaging.Notify(ctx, tx, ...)   → 依事件收件資格寫 notifications
  outbox.Enqueue(ctx, tx, events)  → 寫 platform.outbox_events，交易內 pg_notify('outbox')
commit

worker（leader）的 outbox 派送者：
  被 LISTEN 'outbox' 喚醒，或每 1 秒輪詢
  無鎖 SELECT 未發布 ORDER BY id LIMIT 500（只有 leader 執行，不開讀寫交易）
  依 id 順序 PUBLISH 到 Redis 頻道 rt:events
  UPDATE published_at
  發布失敗 → attempts++，下輪重試
  事件建立已超過 2 分鐘仍未發布（不論是 Redis 失敗或派送者停擺造成的積壓）
    → 一般事件不再個別發布，標記 failed_at，並對所有 gateway 廣播一次 system.resync
    → 控制事件（subscription.revoked）不套用這條規則，一律重試到送達為止

每個 api 實例的 gateway：
  SUBSCRIBE rt:events → 依 room 找本機訂閱者 → 寫入各連線的送出緩衝
```

| 不採用的傳遞方式 | 原因 |
|---|---|
| 兩階段投影收據、`projection_*` 欄位 | 通知在指令交易內同步寫入，不需要事後投影 |
| Redis Stream、每台 gateway 的 consumer group、收據查詢、去重 key | Pub/Sub 即可；推播本來就只是提示，資料以 REST 為準 |
| 3 個死信區與 `outbox-replay` 工具 | 過期的推播沒有重送價值；失敗留在 outbox 供觀察 |
| guide 自製的 Redis outbox | 所有隊伍都在 PostgreSQL，走同一條 outbox |
| 角色投影事件 `system:character:*` | 不再複製角色資料 |

**commit 後直接發布的即時事件**（只有這三種，新增需 ADR；前兩種不經 outbox，撤銷快速通道是 outbox 之外的額外發布）：

| 種類 | 做法 | 為什麼可以不經 outbox |
|---|---|---|
| 系統訊息（在線人數、線上角色名單變動） | stats 每 10 秒比對，首次取得或變動時直接發布至 `broadcast` | 連線數來自 Redis。名單另查 PostgreSQL 核對有效角色，僅發布重讀提示。重連或收到 `system.resync` 時重讀兩份資料 |
| **聊天快速通道** `chat.message_created` | messaging 的發送用例在交易 commit **之後**，由收到請求的 api 實例直接 PUBLISH 到 `rt:events` | 聊天訊息本身已存在 `chat_messages`；推播遺失時，客戶端在重連或 `system.resync` 後從聊天歷史補回。省掉派送者一跳與 outbox 的兩次寫入，延遲最低 |
| **撤銷快速通道** `subscription.revoked` | 撤銷資格的用例在交易 commit **之後**，由收到請求的 api 實例（或執行排程的 worker）**再直接發布一次**；同一事件仍照常寫進 outbox | 聊天走快速通道、不等派送者，撤銷若只走 outbox 會比之後的聊天晚到。直接發布讓撤銷與聊天走同一條路徑、延遲相同；outbox 那一份保證最終一定送達。gateway 對同一筆撤銷重複收到時不做任何事（冪等） |

快速通道的發布失敗（Redis 不可用）只記錄日誌與指標，不重試、不影響發送結果；撤銷仍由 outbox 那一份補送。

## 2. WebSocket gateway

### 2.1 連線與身分

- `GET /ws`：以同一顆 `oneshort_session` cookie 驗證；沒有 session 也能連線，但只能訂閱公開房間。
- 必須通過 Origin 白名單檢查。
- 心跳：伺服器每 30 秒 ping；收到 pong 時依 `SessionVerifyInterval`（預設 2 分鐘，避免每次 pong 都查 Redis）定期以原 token 呼叫 `principal.Resolver.Resolve` 重驗 session：session 失效或帳號／session ID 改變時以 4401 關閉，暫時性解析失敗則以 1013（`StatusTryAgainLater`）要求重連；有效時更新連線上的角色與權限，再呼叫 `Touch`（identity 實作，節流同 HTTP），**這就是「WebSocket 算活動」的實作點**。不能把 `Touch` 的「未延展」當作 session 仍有效。
- Session 撤銷：收到 `rt:control` 的 `session.revoked` → 關閉該 session 的所有連線，收到 `account.sessions_revoked`（由獨立後台發布）→ 關閉該帳號的所有連線，close code 都是 4401。發起端先從 Redis 刪除 session，再關閉這批 session 的所有本機連線，最後逐筆發布。單筆發布失敗不影響後續發布。
- **漏收撤銷通知**　執行客戶端寫入操作（例如 `chat.send`）與訂閱私密房間前，都以原 token 重新解析 session。已撤銷就以 4401 關閉。暫時連不上 Redis 則只拒絕這次操作，回 `SYSTEM_SESSION_VERIFYING`，保留連線。被動接收的連線最晚在定期重驗時關閉。
- 握手期間的撤銷：gateway 記住最近 10000 個已撤銷的 session ID，連線登記時比對，命中即以 4401 關閉。解析 session 到登記之間發生過 resync 或任何帳號的全部撤銷時，已登入的連線以 1013 要求重連。
- 首次 session 驗證時間取自解析完成後、HTTP upgrade 回覆前，避免握手完成與初始化交錯時延後重驗起點。
- **自動訂閱**：連線建立後，伺服器自動訂閱 `broadcast`；有 session 時再自動訂閱 `account:{accountId}`。客戶端不需要、也不能自己訂閱別人的 `account:` 房間。其他房間由客戶端依頁面需要訂閱，斷線重連後要重送。
- 每帳號連線上限 10（以 Redis 計數，跨實例；Redis 不可用時退回單機計數），超過時 upgrade 直接回 429 `REQUEST_RATE_LIMITED`。
- Redis 租約遺失或降級恢復時，升級與心跳先補登記本機存活連線，再原子檢查上限；無法重新取得名額的既有連線以 4429 關閉。單機計數最多保留 10000 個活躍帳號／IP bucket，滿載時拒絕新增 bucket，不能淘汰仍有連線的計數。
- `/ws` 在解析 session 前以來源 IP 套用獨立的 `ws_connect` 限流（每分鐘 120 次，不與 HTTP `query` 共用 bucket），並經共用的 `principal.SessionParser` 限制同來源每分鐘最多 20 次無效 cookie 解析；普通 GET 與未完成升級的請求也受保護，超過時回 429 與 `Retry-After`，不再查 session。確認無效的 token 在 10 分鐘內再出現（parser 以 SHA-256 記住最多 10,000 個）直接當成匿名，不查詢也不計入這 20 次，同一個過期 cookie 重連不會耗盡額度。同一個 API 執行個體的 HTTP 與 WebSocket 握手共用同一個解析器，包含進行中的查詢、無效 cookie 快取與每分鐘 20 次的來源 IP 額度。有效身分只能共用在該請求抵達後才開始的查詢，避免沿用已撤銷的登入資料。
- **沒有 session 的匿名連線**以 client IP 計數，同一 IP 最多 50 條（限流類別 `ws_anonymous`，[framework/07 §6](../framework/07-security.md#6-限流platformratelimit)；刻意變更 C31）。50 是考慮網咖、學校、公司共用 IP 的情況。
- 單則訊息上限 8 KiB。只有會員對標準公會成員房間 `guild:{id}` 傳送 `chat.send` 時放寬到 128 KiB。上限涵蓋整個 JSON，超過時以 1009 關閉連線。

### 2.2 房間

| 房間 | 訂閱資格（`RoomAuthorizer`，由擁有模組註冊） |
|---|---|
| `account:{accountId}` | 本人（訪客與會員相同） |
| `party:{partyId}` | 未關閉的隊伍狀態。允許在隊者、隊長、所屬公會會長與幹部，以及有資格的公開隊伍看房者。只有待審資格不提供房間訂閱 |
| `party:{partyId}:chat` | 在隊帳號可訂閱，公會隊伍另需現任會員資格。公開一般及快速隊伍的開放房或已通過密碼的房間，主動進房的看房者及主動離隊後自動留在房內的看房者也可訂閱。待審或管理權本身不授予隊聊資格。訂閱沿用本次連續可聊天期間的起點（C73、C156） |
| `parties:public` | 任何人；只會收到 PUBLIC 隊伍的列表變動 |
| `guild:{guildId}` | 有效公會成員 |
| `guild:{guildId}:officers` | 會長、幹部 |
| `lobby` | 任何人 |
| `direct:{roomId}` | 只限仍在聊天室的帳號。對方離開後僅能讀取保留期內的歷史與離開 |
| `broadcast` | 任何人（系統公告、跑馬燈、在線人數、線上名單更新） |

看房者離房、送出待審申請，或因新增、更換密碼而失去資格時，以 `subscription.revoked` 撤銷 `party:{id}`。原本有隊聊資格者，用 `rooms` 同時撤銷 `party:{id}:chat`。改成審核房時只撤銷看房者的隊聊，保留狀態訂閱。隱藏時依下表處理。同帳號仍有成員資格時保留成員訂閱。詳見 [隊伍設計 §14](03-party.md#14-公開隊伍進房與看房資格36)。

**隊伍聊天的房外提示**（已確認 Q14，C34）：前端在使用者是某隊成員期間，即使不在隊伍頁面也持續訂閱該隊的 `party:{id}:chat`；伺服器每則聊天只發布一次。

授權只在**訂閱時**做一次。資格消失時由事件撤銷，不再每個 frame 重新查資料庫：
- 擁有模組在資格消失的同一交易內 enqueue 控制事件 `subscription.revoked`，commit 後再經撤銷快速通道直接發布一次（§1）。
- gateway 收到後，先移除該帳號的相關訂閱，再處理後續事件，所以之後的事件（含聊天快速通道）不會送到已失去資格的連線。
- 直接發布和 outbox 副本共用同一個撤銷 ID。每個 gateway 記住最近 10,000 個已處理的撤銷 ID，重複投遞不再移除訂閱或通知玩家。未帶 ID 的舊版事件、記錄淘汰或 gateway 重啟後無法辨識的事件一律執行撤銷，玩家可重新訂閱。
- 每條連線保留訂閱版本；撤銷與 resync 即使沒有現存私密訂閱也會遞增版本。訂閱授權前擷取版本，加入房間時在同一把鎖內確認未改變；較早開始的授權結果不能恢復已撤銷的訂閱：session 仍在重驗時回 `SYSTEM_SESSION_VERIFYING`，否則回 `ACCESS_FORBIDDEN`，兩者都可重新發起訂閱與授權。
- 私密事件排入送出緩衝時保留房間與該次訂閱版本。每條連線只有一個 writer；它在 `Gateway.mu` 內做最後的版本檢查，作為發送准入點，與撤銷移除訂閱建立一致先後。撤銷先移除訂閱時，舊事件不得寫出；frame 先通過准入時，屬於在途發送。撤銷移除房間索引並使排隊事件失效，再由同一 writer 送出撤銷通知，因此通知之後不會再送出該次舊訂閱的事件，重新訂閱也不能恢復它們。這不是收到 Redis 控制訊息瞬間即可撤回在途 frame 的保證；全域鎖不涵蓋網路寫入。
- **撤銷可能遺失的情況一律收回私密訂閱**：gateway 與 Redis 的連線恢復、或收到 `system.resync` 時，伺服器**先移除本機所有連線的私密房間訂閱**（只保留 `broadcast`、`lobby`、`parties:public` 與自己的 `account:`），並對每條連線重新解析 session（已撤銷或過期的以 4401 關閉），再送 `system.resync`。客戶端重新訂閱時重新授權。這樣即使撤銷在 Redis 斷線期間遺失，或客戶端故意不重新訂閱，也不會繼續收到已失去資格的房間。
- **撤銷範圍**（已確認 Q21）。`subscription.revoked` 可以指定單一房間，或「某公會的所有隊伍房間」這類範圍：

  | 事件 | 撤銷 |
  |---|---|
  | 帳號最後一個在隊角色離隊、被移出，或隊伍關閉 | 主動離隊後若仍在可聊天的房間內看房，保留隊聊與狀態訂閱。否則撤銷兩者，仍有公會管理權時只撤銷隊聊。關團時另撤銷未在隊的公會管理者及看房者的狀態訂閱，並撤銷看房者原有的隊聊訂閱 |
  | 訪客身分結束 | 在隊者依離隊規則撤銷訂閱，看房者撤銷 `party:{id}` 及原有的隊聊訂閱。房間未關閉時，其他帳號的訂閱與密碼驗證不受影響 |
  | 公開隊伍隱藏 | 同帳號沒有角色在隊的看房者撤銷 `party:{id}`，有隊聊資格者一併撤銷聊天並清除起點。仍保留進房紀錄，恢復公開後重新訂閱狀態，聊天需重新進房（C81、C156） |
  | 離開公會、被踢出公會、公會解散 | `guild:{id}`、`guild:{id}:officers`，以及該公會中他已無權觀看的公會隊伍房間 |
  | 降職或主動轉讓會長（改為一般成員） | `guild:{id}:officers`，以及只靠幹部身分才能看的公會隊伍房間 |
  | session 撤銷、帳號清除 | `session.revoked` 直接關閉對應連線。若同時結束訪客身分，仍依隊伍資格變動送出 `subscription.revoked` |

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
| `chat.send` | `{"op":"chat.send","ref":"r3","room":"lobby","client_msg_id":"<uuid>","body":"…"}`；`room` 只能是 `party:{id}:chat`、`guild:{id}`、`direct:{roomId}`、`lobby`；公會房間改送 `body_html`（見 §4）。大廳與隊伍房可選填 `mention_character_id`（uuid）tag 一位發言人，見 [§4.2](#42-tag-發言人)。大廳、隊伍與公會房可選填 `sender_character_id`（uuid）核對發言角色，見 [§4.3](#43-核對發言角色) | `{"op":"ack","ref":"r3","data":{"message_id":"…","created_at":"…"}}` |

- `ref`：客戶端自訂的請求代號，用來對應回覆。
- 已登入者訂閱私密房間時，gateway 在呼叫房間授權前依帳號套用 `ws_subscribe` 限流（每秒 10 次、可突發 30 次，同帳號所有連線共用）；超過時回 `REQUEST_RATE_LIMITED` 與 `retry_after`，不查詢授權。公開房間與匿名訂閱不限流（匿名的授權不查資料庫）。
- 失敗回覆：`{"op":"error","ref":"r3","code":"<ErrorCode>","message":"…"}`，`code` 使用契約中同一份 `ErrorCode`（例如 `REQUEST_RATE_LIMITED`、`ACCESS_SESSION_REQUIRED`）。限流錯誤另帶 `retry_after` 整數秒數。私密房間訂閱等待 session 重驗逾時，或授權完成時 session 正在重驗（含授權期間開始的 resync），回 `SYSTEM_SESSION_VERIFYING`（`retry_after: 1`），連線保留，客戶端稍後重送訂閱，不視為登出。
- `chat.send` 需要 session，是**唯一**的聊天發送方式（沒有 HTTP 發送端點）。
- `id`（伺服器 → 客戶端）在經過 outbox 的事件使用 outbox ID，包含直接發布的 `subscription.revoked`。聊天快速通道使用聊天訊息 ID，系統訊息為空。
- `data` 的內容規則（全系統唯一定義）：識別資料（ID）＋ `revision`，再加上「前端不打 REST 就無法即時顯示」的最少欄位。例如 `chat.message_created` 帶訊息 ID、本文、發送者角色 ID 與發送當下的顯示名稱、時間；`party.member_joined` 只帶 ID 與 revision。**不得**放密碼、token、聯絡方式等敏感資料。
- 事件 payload 型別手寫在 `internal/events`（登記在 `events.All`），為唯一來源；`make contract` 把它們匯出到 `api/openapi.json` 的 `RealtimeEvent`（[ADR-DRAFT-13](../adr/ADR-DRAFT-13-code-first-contract-export.md)，做法見 [ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md)）。

### 2.4 背壓與重新同步

- 每連線送出緩衝 256 則。**緩衝滿時直接關閉連線**（close code 4429），客戶端重連後重抓；不再靜默丟訊息。
- 4429 也表示 Redis 恢復後重新計算的連線數超過上限，客戶端沿用重連處理；連線一旦標記關閉，就停止排入新事件與接受訂閱／操作。
- 關機停止登記新連線，並等待所有已登記連線完成清理；連線登記與等待計數在同一把鎖內完成。resync 的 session 解析最多同時執行 4 筆，服務取消時中止執行中的查詢並停止排隊，不讓重連同步延長關機。
- resync 先同步收回私密訂閱，再由單一受控工作重驗 session；Redis 事件與控制訊息接收迴圈不等待整批驗證。新的 resync 取消舊批次，舊批次退出後才處理最新批次；過時結果不得更新身分或送出重新同步通知。較新的心跳或恢復查詢必須完成驗證，不能只因已開始就視為有效；目前批次取消時，仍待驗證的連線要求重連，不能留下永久等待，也不能清除後繼批次的狀態。關機取消並等待恢復工作結束。
- 兩種情況會送 `{"type":"system.resync"}`：gateway 與 Redis 的連線**恢復後**，對本機所有連線送；派送者跳過過期積壓事件時（§1），對所有 gateway 廣播。送出前伺服器已先移除私密房間訂閱（§2.2）。
- 客戶端規則：重連或收到 `system.resync` → 重新訂閱私密房間，並在隨機延遲 0–5 秒後以 REST 重新讀取目前畫面資料，避免所有連線同一秒重撈。

## 3. 通知

**站內通知全部接收（B-010／OS-34，C160）**。新舊會員與訪客依事件原本的收件資格接收所有應收通知。舊偏好不影響送達，登入或切換裝置都不讀取偏好。前端不提供會員或訪客偏好設定。Discord 私訊與行銷通知不在此範圍。見 [ADR-DRAFT-36](../adr/ADR-DRAFT-36-in-app-notifications.md)。

- 表：
  - `messaging.notifications(id, account_id, type, data jsonb, actor_character_id, read_at, created_at)`：`actor_character_id`（可為 NULL，外鍵 `identity.characters(id) ON DELETE SET NULL`）記錄觸發通知的角色；索引 `(account_id, created_at DESC, id DESC)`、未讀部分索引 `(account_id) WHERE read_at IS NULL`、清理索引 `(created_at)`、`actor_character_id` 部分索引 `WHERE actor_character_id IS NOT NULL`。
  - `messaging.notification_preferences(account_id, party_invites, application_status, discord_dm, marketing, updated_at)` 保留既有資料。站內通知不讀寫這些值。
- `messaging.Notify(ctx, tx, []Notification)` 在呼叫者交易內寫入通知，同交易將 `notification.created` 寫入 outbox，送到 `account:{id}`。帶 `ActorCharacterID` 時批次查詢 `identity.character_profiles_v`。
- 讀取與單筆標記已讀時 `LEFT JOIN identity.character_profiles_v`，回傳最新角色顯示資料 `actor: {id, player_code, name, job_class_id, level} | null`。
- 本人的通知異動（單筆／全部已讀、單筆／已讀通知刪除）均在原交易內透過 `identity.LockSession` 鎖定帳號並重驗帳號狀態，再以最新 Principal 執行 policy；帳號已結束或身分種類不符時拒絕，通知資料維持不變。session 在交易前檢查。
- 哪些事件會成為個人通知：沿用[附錄](#附錄通知聊天與即時更新業務規則) §5 中「留存為通知」的情境，正式類型名統一為單點 `<聚合>.<過去式動作>`。隊伍關閉用 `party.closed` 和 `data.close_reason`，閒置提醒用 `party.idle_warning` 和 `data.stage`。
- 收件對象依事件而定，新增通知類型須登記於 `messaging`（類型與 `NotificationData` 的 `data` 型別）並同步更新附錄 §5。房間即時事件的可見性與個人通知分開判斷。

  | 站內通知 | 收件規則 |
  |---|---|
  | `party.application_accepted`、`party.application_rejected`、`party.application_auto_cancelled`、`guild.join_request_reviewed` | 符合附錄 §5 的申請人。即使過去關閉 `application_status`，仍收到後續審核結果 |
  | `party.application_created`、`party.member_joined`、`party.member_left` | 符合附錄 §5 的隊長。即使過去關閉 `party_invites`，仍收到後續通知 |
  | `party.member_kicked`、`party.member_removed`、`party.closed`、`party.idle_warning` | 沿用原收件人與排除條件。閒置提醒依房間與階段去重，一般隊伍通知符合資格的成員，快速隊伍只通知房主 |

- **`data` 的內容（C191）**：`GET /me/notifications`、`PATCH /me/notifications/{notificationId}` 的回應與 `notification.created` 相同，契約依 `type` 區分型別。名稱以外的欄位一律都有。

  | 站內通知 | `data` |
  |---|---|
  | `party.application_created`、`party.application_accepted`、`party.application_rejected` | `party_id`、`application_id`、`party_title` |
  | `party.application_auto_cancelled` | `party_id`、`application_id`、`party_title`，`reason` 為 `ACCEPTED_ELSEWHERE`、`NO_COMPATIBLE_SLOT`、`REMOVED_BY_EDIT`、`SETTINGS_CHANGED`、`PARTY_CLOSED` 或 `GUILD_LEFT` |
  | `party.member_joined`、`party.member_kicked` | `party_id`、`character_id`、`party_title` |
  | `party.member_left` | `party_id`、`character_ids`、`party_title`，`reason` 為 `LEFT`、`KICKED`、`REMOVED_BY_EDIT`、`GUILD_LEFT` 或 `GUEST_EXPIRED` |
  | `party.member_removed` | `party_id`、`character_ids`、`party_title`，`reason` 固定為 `REMOVED_BY_EDIT` |
  | `party.closed` | `party_id`、`close_reason`、`party_title` |
  | `party.idle_warning` | `party_id`、`stage`、`party_title` |
  | `guild.join_request_reviewed` | `guild_id`、`request_id`、`status`、`reason`（審核者填的文字，沒填為 `null`）、`guild_name` |

- **名稱是事件發生當下的值（C191）**：`party_title` 與 `guild_name` 在鎖定隊伍或公會後讀取，和通知寫在同一筆交易，之後改名不更新。一次影響多支隊伍時，每則通知帶自己那支隊伍的名稱。同一次修改既改名又取消申請時，用改名前的名稱。名稱保留原始純文字。加入這兩個欄位之前寫入的通知沒有該鍵，不回填。
- **儲存位置（已確認）**：會員與訪客的通知全部存 PostgreSQL。評估過改放 Redis：寫入只快不到 1 毫秒，但只能在 commit 後寫（會因當機漏通知、需補償機制），且 Redis 會變成不能清空，違反 ADR-DRAFT-01，因此不採用。
- 訪客登出、過期或登入既有會員時，既有通知仍屬於訪客，依通知期限或隨帳號清除。其他玩家收到的通知仍指向原訪客角色，角色清除後 `actor` 為 `null`，聊天訊息的 `mention` 也變為 `null`。註冊新會員時原地升級，保留原帳號的通知。
- **保留期限（已確認，刻意變更 C30）**：每則通知建立後保留 7 天，不論已讀與否，由 `messaging.notification-retention` 工作每小時分批刪除到期資料。索引 `(created_at)` 支撐刪除。
- API 行為細節：
  - `GET /me/notifications`：keyset 分頁（`platform/page`，`?limit=&cursor=`，預設 20、上限 100）。
  - `GET /me/notifications/unread-count`：回傳 `{"unread_count": <int>}`。
  - `PATCH /me/notifications/{notificationId}`：只接受 `{"read": true}`（`false` 回 400），重複呼叫保留原 `read_at`，回傳更新後的通知物件；找不到或屬他人回 `404 MESSAGING_NOTIFICATION_NOT_FOUND`。
  - `PATCH /me/notifications`：只接受 `{"read": true}`，回傳 `{"updated_count": <int>}`。
  - `DELETE /me/notifications/{notificationId}`：成功回 `204`；找不到或屬他人回 `404 MESSAGING_NOTIFICATION_NOT_FOUND`。
  - `DELETE /me/notifications?status=read`：必帶 `status=read`（缺省回 400 `REQUEST_VALIDATION_FAILED`，非 `read` 回 400 `MESSAGING_NOTIFICATION_STATUS_INVALID`），成功回 `204`。
  - `GET`、`PUT /me/notification-preferences` 已移除。舊客戶端呼叫這兩個操作時會收到 `404 REQUEST_NOT_FOUND`。

## 4. 聊天

全域識別碼的方案與 migration 相容性見 [ADR-DRAFT-16](../adr/ADR-DRAFT-16-global-chat-client-id.md)。

- 表：`messaging.chat_messages(id bigint identity, channel_type, channel_id, sender_character_id, client_msg_id, body, body_html, body_html_sha256, mention_character_id, created_at)`；`channel_type` = `PARTY`／`GUILD`／`LOBBY`／`DIRECT`；`UNIQUE(client_msg_id)`（`chat_messages_client_msg_uq`）在訊息留存期間跨角色、跨頻道去重；另以 `chat_messages_sender_character_id_idx` 支援角色外鍵清除。
- sender 只存角色 ID，外鍵指向 `identity.characters(id) ON DELETE CASCADE`，顯示資料 JOIN `character_profiles_v`。房間歷史索引為 `(channel_type, channel_id, created_at DESC, id DESC)`，清理索引為 `(channel_type, created_at, id)`。大廳的 `channel_id` 為 NULL。
- `mention_character_id` 可為 NULL，外鍵指向 `identity.characters(id) ON DELETE SET NULL`，`chat_messages_mention_ck` 限定只有 `LOBBY` 與 `PARTY` 能有值。部分索引 `chat_messages_mention_character_id_idx`（僅非 NULL）支援角色外鍵清除。
- **發送**（已確認：只用 WebSocket，不做 HTTP 備援）：
  1. 前端只以 WebSocket `chat.send` 發送，必帶 `client_msg_id`（全域唯一 UUID，每則新訊息由客戶端產生）。WebSocket 斷線期間不能發送：前端應停用輸入框或把待送訊息暫存在本機，重連後用**同一個** `client_msg_id` 與原文重送；切換帳號須清除舊身分待送佇列。
  2. gateway 依 `chat_lobby`／`chat_party`／`chat_guild` 類別在交易**之前**限流（限流會呼叫 Redis，不得放進交易），再呼叫 messaging 用例 `sendMessage`：交易內授權 → 插入訊息 → commit。識別碼重複時，只有目前發送角色、房間及原始本文完全一致才回原 ack；其餘回 `MESSAGING_CHAT_CLIENT_ID_CONFLICT`，不回傳既有訊息 ID、時間或內容，不新增訊息或發布事件。公會以 JSON 解碼後、清洗前的 `body_html` UTF-8 位元組計算 SHA-256。即使清洗結果相同，原文不同也不能重用同一識別碼。
  3. 新增成功時，commit 後走**聊天快速通道**直接發布 `chat.message_created`（§1），再回覆 ack。重送回原訊息的 ack。大廳、隊伍與私訊遇到全空白本文時只回 `{op: "ack", ref}`，不計入發言頻率。
  4. 客戶端以訊息 ID 排序顯示；可先樂觀顯示，收到 ack 後以正式 ID 取代。
- 讀取歷史仍走 HTTP `GET /parties/{id}/messages`、`/lobby/messages`、`/guilds/{id}/messages`（重連、resync 後補資料用）。
- 大廳與隊聊發言都須有有效 session，訪客與會員都能使用。發言交易先由 `identity.LockCurrentCharacter` 重驗帳號狀態與目前角色。沒有目前角色時回 `IDENTITY_CURRENT_CHARACTER_REQUIRED`。公會聊天限現任成員，發言及重送均須先重驗目前角色，再以 `guild.LockMemberRole` 鎖定有效公會與成員資格。失去資格後重送也會回 `ACCESS_FORBIDDEN`。
- 一般與快速隊伍發言（含重送）還須透過 `party.LockChatSender` 核對目前角色的在隊資格，或公開隊伍的有效看房隊聊資格（C156）。公會隊伍先鎖公會與成員以核對最新資格，未在隊的會長或幹部不能發言。帳號有讀取權時，切角仍可收訊息，但不能代替其他角色發言。發言或訂閱不符資格時回 `ACCESS_FORBIDDEN`。同帳號每秒可發 1 則隊聊，可突發 5 則，與大廳額度分開。只要指向合法隊聊房間，即使識別碼或本文欄位無效，仍使用隊聊額度。合法的純空白訊息不計次。
- 隊聊歷史在同一份唯讀交易快照中透過 `party.GetChatAfterID` 取得帳號的資格與起點，無資格或已關團回 404 `PARTY_NOT_FOUND`。成員沿用本次連續在隊起點。看房者從本次進房起算，轉為成員或主動離隊後繼續在房內看房且仍可聊天時，沿用有效起點。失去看房隊聊資格後重新進房才重算（C73、C156）。HTTP 與 gateway 均排除編號小於或等於起點的訊息，包含其他實例延遲發布的訊息。
- 保留：隊伍與大廳最近 100 則、最多 24 小時；公會最近 100 則、最多 7 天（C174）。私訊保留 7 天，依發送時間逐則到期，不限總則數。大廳歷史公開讀取。大廳與隊聊皆在可見期間內取最新 100 則，由舊到新回傳 `{items, next_cursor: null}`，不提供游標或自訂筆數。每則包含 `{message_id, body, sender, mention, created_at}`，`message_id` 是十進位字串，`sender` 為 `{id, player_code, name, job_class_id, level}`，`mention` 為 `{id, name}` 或 `null`。`messaging.chat-retention` 每 10 分鐘分批刪除過期訊息。
- 公會歷史與資格查詢共用唯讀快照。非成員、已停用或不存在的公會回 404 `GUILD_NOT_FOUND`。現任成員可讀加入前的訊息，先依 `created_at DESC, id DESC` 取未滿 7 天的最新 100 則，再依 `cursor` 往前翻。每頁 `limit` 預設 20，範圍 1–100，回傳順序由舊到新。訊息欄位與隊聊相同，但本文改用 `body_html`，也沒有 `mention`。沒有更早的訊息時 `next_cursor` 為 null。
- 訪客登出、過期或登入既有會員後，大廳與隊聊訊息仍以原訪客角色顯示，保留原文與發送時間。登入不會重算期限，也不會讓會員取得訪客的隊聊權限。註冊新會員時沿用同一角色（C74、C86）。
- 隊伍關閉時，party 在同一交易內結束成員資格並呼叫 `messaging.DeletePartiesChat` 清除該隊訊息；公會解散的批次關團一次清除所有隊伍的訊息。若關團回滾，訊息也保留。
- 公開 view `messaging.party_chat_activity_v(party_id, created_at, message_id)` 只列隊伍聊天。閒置掃描透過房間歷史索引讀取最新時間，入隊時透過 `chat_messages_party_id_idx`（僅 PARTY，`channel_id, id DESC`）讀取最新訊息編號。發言只讀取並鎖定成員或看房者資格，不寫入隊伍資料。見 [ADR-DRAFT-20](../adr/ADR-DRAFT-20-party-chat-visibility.md)。
- 同帳號的不同 session 和 WebSocket 連線共用同一頻道類型的額度。隊聊與公會聊天分開計算，各可連發 5 則，每秒恢復 1 則。類別與數值見 [framework/07 §6](../framework/07-security.md#6-限流platformratelimit)（大廳 `chat_lobby`、隊伍與私訊共用 `chat_party`、公會 `chat_guild`）。
- 內容（已確認）：
  - **隊伍、大廳、私訊**：純文字，存 `body`，原樣儲存、前端以文字渲染。去除前後空白後最多 2000 個 Unicode 字元。
  - **公會**：允許 HTML，只儲存清洗後的 `body_html` 和原文雜湊 `body_html_sha256`。發言時以 `platform/sanitize` 的公會 HTML 白名單清洗（與公會公告同一份 policy）。JSON 解碼後的原文含零字元（U+0000），或清洗後沒有可見文字，均回 `REQUEST_VALIDATION_FAILED`，不寫入也不推播。前端以 HTML 渲染。
  - **公會長度**（已確認 Q19，C33）：以清洗後**看得到的文字**計，上限 10000 字元；另外清洗後的 HTML 全長上限 20000 字元，防止用大量標籤塞爆。
  - 新增的公會訊息須有 `body_html` 和 32 位元組的 `body_html_sha256`，`body` 為 NULL。舊資料若無原文雜湊，查詢時重新清洗且不可重送。其他頻道的兩個 HTML 相關欄位均為 NULL，純文字 `body` 去除前後 Unicode 空白後須為 1～2000 字元。
  - `chat.send`：隊伍、大廳、私訊房間送 `body`；公會房間送 `body_html`；送錯欄位或混用兩者（含 null）回 `REQUEST_VALIDATION_FAILED`。`chat.message_created` 事件依頻道帶 `body` 或 `body_html`。

### 4.1 一對一私訊

- 每對帳號共用一筆 `messaging.direct_rooms`。主鍵 `id` 是房間 UUID，`low_account_id < high_account_id` 且組合唯一。兩側各存一組 `character_id`、`left`、`read`，未離開的一側必須有帳號和角色。已讀訊息編號從 0 起算，單調遞增。兩側清單索引按帳號、`updated_at DESC, id DESC` 排序。
- `DirectRoutes()` 目前僅在整合測試掛載。前端接入時由 `APIRoutes()` 開放。
- 會員與有效訪客以目前角色和對方的啟用角色開聊，不能跟自己開聊。首次開聊的兩個角色 ID 固定，從 `identity.character_profiles_v` 讀取最新顯示資料。切角、換裝置、離線、停用部分角色都不改署名，也不向對方揭露其他角色。已知取捨：私訊依帳號唯一，曾與某角色私訊過的人，以同帳號的其他角色開聊時會取得同一間房（或已關閉的 409），因此可推知兩個角色同屬一個帳號；此行為已確認接受（2026-12-20 Tian 確認）。 已有對話時，即使目前工作階段未選角，只要帳號仍有啟用角色就能沿用初次署名。
- 建立及新訊息更新 `updated_at`。訊息以 `DIRECT` 和房間 ID 區分，`chat_messages_direct_idx` 支援依房間、訊息編號倒序翻頁。每頁由舊到新。只計算尚未到期且超過本人已讀位置的對方訊息。已讀只接受該房仍可見的訊息編號。對方已離開後仍可標記已讀（只禁止發言），標記後只通知自己（2026-12-20 Tian 確認）。到期即不可見，清理排程只刪本文所在的訊息列。零則訊息的房間仍保留。
- 建立、發言和離開在交易中通知雙方重讀清單，標記已讀只通知自己。已離開的對方不再接收更新。本文只走原房間的聊天快速通道。離開時向本人送出 `subscription.revoked`，所有裝置移除該房和未讀。另一方看到 `peer_left=true`，顯示「對方已離開」。依房間鎖決定發言與離開順序，離開生效後，重送也不能再發言。
- 任一側離開即永久禁止兩個帳號再聊。訪客結束或停用最後一個角色視同離開。訪客原地註冊保留對話。詳見 [私訊房間](../adr/ADR-DRAFT-34-direct-rooms.md)。
- 訪客帳號清除前檢查整間房最後 7 天的訊息。帳號、角色外鍵均為 `ON DELETE SET NULL`，清除後對方仍能從清單離開，`peer` 為 `null`。

### 4.2 tag 發言人

- `chat.send` 選填 `mention_character_id`，一則訊息最多 tag 一個角色，只能用在大廳與隊伍房。公會與私訊房帶了這個欄位，或值為 `null`、不是 UUID，都回 `REQUEST_VALIDATION_FAILED`。`body` 維持使用者輸入的原文，後端不解析文字。
- 該角色 24 小時內在同一聊天室發過言才成立。不成立時（沒發過言、已超過期限、只在別的聊天室發言或角色不存在）訊息照常送出，`mention` 為 `null`，不回錯誤，因此不會透露角色是否存在。
- 成立時只在訊息上記錄對象，不建立站內通知，也不送 `notification.created`，通知清單與未讀數不變（C190）。被 tag 的人由聊天訊息事件與歷史的 `mention` 得知，API 使用端在聊天室顯示數字。
- `mention.name` 在讀取時 JOIN `character_profiles_v`，資料表只存角色 ID。被 tag 的訪客清除後，訊息保留，`mention` 變為 `null`。
- 發言交易先不上鎖查出 tag 對象，再由 `identity.LockCurrentCharacter` 依 ID 升序一起鎖定雙方帳號。鎖住對方帳號，訊息引用的角色在交易結束前不會隨帳號清除，兩人同時互相 tag 也不會互等。取得鎖後重查一次對象，等候期間已清除的帳號視為不成立。
- 以同一 `client_msg_id` 重送時回原 ack。重送只比對原本的發送角色、房間與本文，不比對 `mention_character_id`。只有空白的訊息不儲存。發言頻率不變，也不另外限制 tag 次數。

### 4.3 核對發言角色

- 發言角色一律由後端依 session 目前角色決定。玩家可能在別的分頁切換過角色，或在切換時斷線，畫面仍顯示舊角色。`chat.send` 選填 `sender_character_id`，帶上畫面顯示的角色，只用來核對，不能指定發言角色。
- 適用大廳、隊伍與公會房。私訊固定以開聊時的角色發言（C152），切換角色不影響署名，帶了這個欄位就回 `REQUEST_VALIDATION_FAILED`。值為 `null` 或不是 UUID 也回相同錯誤碼。
- 沒帶，或與實際發言角色相同時照常發送。不同時拒絕，不儲存也不廣播：
  - `client_msg_id` 還沒有訊息：回 `MESSAGING_CHAT_SENDER_MISMATCH`，沒有 `retry_after`。別人的角色與不存在的角色回應相同，不透露角色是否存在。
  - `client_msg_id` 已有訊息：回 `MESSAGING_CHAT_CLIENT_ID_CONFLICT`。先前已送達、之後才切換角色時屬於這種情況，前端移除待送訊息並重讀歷史，不能讓玩家再送一次。
- 核對在發言交易內、鎖定帳號並重驗目前角色與聊天室資格之後進行，核對與儲存使用同一個角色。沒有登入、沒有目前角色、沒有聊天室資格與訊息過長沿用原本的錯誤碼，優先於角色不符。切換後的角色沒有該隊隊聊資格時，重送已送達的訊息同樣回 `ACCESS_FORBIDDEN`。
- 被拒絕的發言仍計入發言頻率。大廳、隊伍只有空白的訊息不核對角色，照原規則忽略。

## 5. 事件命名與清單

- 命名：`<聚合>.<過去式動作>`，snake_case，例如 `party.member_joined`、`party.closed`、`guild.member_left`、`notification.created`、`chat.message_created`。
- 列表失效事件統一為 `parties.changed { party_id, revision }`：PUBLIC 隊伍送 `parties:public`，GUILD 隊伍送 `guild:{id}`。不確定 scope 時不送。
- 即時事件集中定義在 `internal/events`（`events.All`），依 roadmap 階段逐一補齊；不實作角色投影與 ready-check 事件。

目前已定義於 `internal/events` 的事件型別：

| 事件類型 | 房間 | Payload 欄位 |
|---|---|---|
| `system.online_count` | `broadcast` | `{ online_count }`（目前在線連線數） |
| `system.online_characters_changed` | `broadcast` | `{}`，首次比對或線上角色名單、顯示欄位變動時重讀名單 |
| `direct.room_changed` | `account:{id}` | `{room_id}`，重讀私訊清單，重連時也重新查詢 |
| `system.announcements.changed` | `broadcast` | `{}`，重讀公告列表第一頁及最新公告 |
| `system.notice.updated` | `broadcast` | `{}`，重讀跑馬燈 |
| `character.updated` | `account:{id}` | `{ character_id, player_code, name, job_class_id, level, is_active }`（`player_code` 訪客為 `null`；供前端直接更新角色顯示） |
| `notification.created` | `account:{id}` | `{ notification_id, type, data, actor, created_at }`（`actor` 為 `{ id, player_code, name, job_class_id, level } \| null`） |
| `chat.message_created` | `lobby`、`party:{id}:chat`、`direct:{roomId}` 或 `guild:{id}` | `{ message_id, body, sender: {id, player_code, name, job_class_id, level}, mention, created_at }`。`mention` 為 `{id, name}` 或 `null`，公會與私訊固定為 `null`。公會只帶 `body_html`，省略 `body`。角色資料取發送當下的值，僅送到該訊息所屬房間 |
| `parties.changed` | `parties:public` 或 `guild:{id}` | `{ party_id, revision }`，公會隊伍只送所屬公會。用戶端依權限重新查詢列表 |
| `party.application_created`、`party.application_cancelled` | `party:{id}` | `{ party_id, application_id }`（收到申請或申請人自行取消） |
| `party.member_joined`、`party.member_left`、`party.updated` | `party:{id}` | `{ party_id, revision }`（成員異動或隊伍更新，含訪客與離會隊長交接） |
| `party.status_changed` | `party:{id}` | `{ party_id, status, revision }` |
| `party.idle_warning` | `party:{id}` | `{ party_id, revision, stage }`（限一般隊伍） |
| `party.closed` | `party:{id}` | `{ party_id, revision, close_reason }` |
| `guild.created`、`guild.updated` | `guild:{id}` | `{ guild_id }`（公會建立或設定更新） |
| `guild.disbanded` | `guild:{id}` 與各成員 `account:{id}` | `{ guild_id }`（含最後一人離會，撤銷該公會與相關隊伍權限） |
| `guild.member_joined` | `guild:{id}` | `{ guild_id, account_id }` |
| `guild.member_left` | `guild:{id}` 與當事人 `account:{id}` | `{ guild_id, account_id }` |
| `guild.member_role_changed` | `guild:{id}` 與當事人 `account:{id}` | `{ guild_id, account_id, role }`，主動轉讓時兩人各一筆異動 |
| `guild.join_request.created` | `guild:{id}:officers` | `{ guild_id, request_id }`，重送同一筆待審不再發送 |
| `guild.announcement.created`、`guild.announcement.updated`、`guild.announcement.deleted` | `guild:{id}` | `{ guild_id, announcement_id }`，透過 outbox 通知成員重讀公告列表。置頂異動也使用 `guild.announcement.updated` |
| `guild.match.completed` | `guild:{id}` | `{ guild_id, run_id, party_count }`，每批生成隊伍後通知公會重讀配對紀錄。每隊另送 `parties.changed` 至該公會 |
| `guild.match.assigned` | `account:{id}` | `{ guild_id, run_id, party_id, character_ids }`，同帳號同隊合併為一則，只含本人在該隊的角色。僅即時推播，不寫入站內通知（C114） |
| `guild.join_request.reviewed` | 申請人 `account:{id}` | `{ guild_id, request_id, status, reason }`，`status` 為 `ACCEPTED` 或 `REJECTED`，無理由時 `reason` 為 `null` |

## 6. messaging 對其他模組的公開介面（`internal/messaging` 根套件）

| 方法 | 呼叫者 | 說明 |
|---|---|---|
| `Notify(ctx, tx, []Notification)` | 所有業務模組 | 在呼叫者交易內為指定收件人寫入通知並 enqueue `notification.created` |
| `Rooms()` | app | 向 Gateway 登記私訊訂閱授權 |
| `DirectRoutes()` | app | 依工作階段身分處理個人私訊房間與歷史 |
| `LeaveDirectRooms(ctx, tx, accountID)` | identity | 在原交易退出帳號仍在的私訊聊天室 |
| `OnGuestPurging(ctx, tx, accountID) (canPurge bool, err error)` | identity 清除排程 | 在同一交易檢查訪客的大廳與隊伍發言（24 小時）及私訊雙方的訊息（7 天）。仍有未到期的訊息時回傳 `false, nil`，保留帳號與角色，等待下次清除 |
| `Wire(parties, guilds)` | app | 注入隊伍和公會的聊天歷史查詢資格與發言資格檢查 |
| `DeletePartiesChat(ctx, tx, partyIDs)` | party | 隊伍關閉時刪除隊伍聊天；單支關團傳一個 ID，公會解散一次傳入所有隊伍 |

新通知不套用任何一方的偏好（C160）。

messaging 實作 `identity.MessagingLifecycle`，由組裝根呼叫 `identity.Wire(party, messaging)` 注入。`identity.guest-expiry` 清除帳號時先鎖定已過期的訪客，再呼叫 `OnGuestPurging`。允許清除後，identity 仍須確認隊伍資格已清空且符合關團名單的保留期限，詳見 [身分與工作階段 §5.5](02-identity-and-session.md#55-清除) 與 [ADR-DRAFT-23](../adr/ADR-DRAFT-23-guest-lifecycle.md)。

messaging 向 gateway 註冊 `chat.send` 的處理器（介面 `realtime.ClientOpHandler`）。組裝根呼叫 `messaging.Wire(party, guild)` 注入兩個查詢介面。隊聊透過 `partyChat` 呼叫 `GetChatAfterID`、`LockChatSender`。公會聊天透過 `guildChat` 呼叫 `GetMemberRole` 與 `LockMemberRole`。

---

## 附錄：通知、聊天與即時更新業務規則

> 本附錄定義個人通知、聊天（大廳、隊伍、公會、私訊）與即時更新的接收對象及留存規則。傳遞格式與房間命名依本文和 design/08 定義。

### 1. 個人通知

- 通知屬於帳號；列表、未讀數、已讀、刪除都只能操作自己的通知。
- 新通知預設未讀。可標記單則或全部已讀、刪除。
- 隊伍相關通知點擊後導向該隊伍頁面；沒有對應隊伍時不帶連結。
- 哪些事件會留存為通知，見 §5 的「留存」欄。
- 匿名連線沒有個人通知。建立訪客 session 後，訪客與會員一樣能讀取自己帳號的通知。
- 通知建立後保留 7 天，若訪客帳號先被清除，通知隨帳號刪除（C30）。
- 訪客登入既有會員時，前端只依 `guest_ended` 的 `left_party` 與 `cancelled_applications` 提示一次。欄位為 `null` 時不顯示。登入提示不寫入會員通知列表（C84、C86）。
- 站內通知依本文 §3 與附錄 §5 的收件資格送達。C160 取消偏好篩選，不增加收件人，也不把純即時事件改成個人通知。

### 2. 即時更新的對象與權限

- 每個連線自動收到全站廣播與自己的個人更新；不需登入也能連線（匿名）。
- 只能接收自己的個人更新，不能訂閱別人的。
- 公開一般與快速隊伍的狀態更新送給成員與符合資格的看房者。隊聊送給在隊帳號及有隊聊資格的看房者（C34、C156）。公會隊伍只送給在該公會具有對應訂閱資格的現任成員。
- 公會更新只給現任成員；幹部專屬更新（例如有新的加入申請）只給會長與幹部。
- 公開隊伍列表的更新**不包含**公會隊伍；公會隊伍的列表更新只給該公會。
- 離房、被踢、隊伍關閉、離開公會、被降職或公會解散而失去資格後，立即停止收到對應的私密更新與聊天，包括已經排隊但還沒送出的。主動離隊後仍有角色留在可聊天的房間內時，保留聊天權限。離房後重新進房只顯示新起點以後的訊息。
- 權限一律以當下最新資料判斷；查不到或資料矛盾時拒絕。
- 登入、登出、切換身分後要重新連線；舊連線不會自動換成新身分。登入失效、被撤銷時連線會被關閉。
- 即時更新不保證每則都送到：斷線或處理太慢時可能漏掉，重新連線後應重新讀取隊伍、通知與聊天歷史。
- 已登入帳號的同時連線數有上限，超過時拒絕新連線。

### 3. 聊天

| | 大廳 | 隊伍 | 公會 | 私訊 |
|---|---|---|---|---|
| 誰能讀 | 任何人 | 在隊帳號或[有隊聊資格的看房者](03-party.md#143-看房者隊聊c156) | 現任成員 | 未離開的參與帳號 |
| 誰能發 | 有有效 session 且已有目前角色的訪客或會員 | 目前角色在隊或有看房隊聊資格 | 有目前角色的現任成員 | 雙方仍在且有角色的會員或有效訪客 |
| 長度上限 | 2000 字 | 2000 字 | 10000 字（見 [公會業務規則](04-guild.md#附錄公會業務規則) §8） | 2000 字 |
| 歷史 | 最近 100 則、24 小時 | 自本次有效入隊或進房起點之後，最近 100 則、24 小時 | 最近 100 則、7 天，含加入前的訊息 | 最近 7 天 |

- 大廳、隊聊與私訊去除前後空白後計算字數，全空白訊息直接忽略。公會以清洗後的可見文字計算，另限清洗後 HTML 最多 20000 字，沒有可見文字就拒絕。各頻道超過上限均回「訊息過長」。 `chat.send` 的 `body` 和 `body_html` 以契約欄位說明標示處理後的限制，不對原字串套用 `maxLength`。整個 WebSocket 訊息仍受 §2 的大小限制。
- 大廳歷史固定讀取最新 100 則。
- 聊天是即時訊息，不留存為個人通知。大廳與隊伍聊天可 tag 發言人，一則最多一人，對方 24 小時內在同一聊天室發過言才成立（C186、C190）。公會聊天與私訊不能 tag。
- 訪客結束身分後，發言仍以原訪客名字顯示，依上表期限保留（C86）。
- 已關閉隊伍不能聊天，關團時立即清除該隊訊息。
- 隊伍聊天只發布到聊天房一次。房外提示由前端持續訂閱該房間實現（C34）。
- 大廳訊息只能經即時連線發送（[design/07](07-api-surface.md)），上限為 2000 字。
- 大廳、隊伍與公會發言時可附上畫面顯示的角色。和實際發言角色不同就拒絕，不會改用另一個角色發言（C188）。

#### 3.1 大廳發言頻率

- 訪客與會員：同一帳號每 5 秒 1 則。
- 超過時拒絕並告知還要等多久。

#### 3.2 大廳訪客發言（design/08 C19、C50）

- 發言前先建立訪客 session。建立時暱稱、職業、等級必填；發言時以 session 目前角色作為作者。
- 訊息中的訪客資料依角色最新資料顯示，與其他聊天一致（C49）。
- 只讀不發言不受以上限制。
- 登入者的訊息附帶目前角色的職業與等級。

### 4. 在線人數、系統公告與跑馬燈

- 在線人數變動時推送給所有連線（規則見 [在線人數與每日統計業務規則](06-supporting-modules.md#附錄在線人數與每日統計業務規則)）。
- 公告和跑馬燈的事件只送 `{}`，不含作者或內容，收到後重讀公開端點。內容由獨立後台發布（C182），本服務保留兩種事件型別，目前沒有送出的入口。獨立後台上線前公開內容不會變動，前端仍可照契約訂閱。

### 5. 事件與收件對象

下表列出各情境的即時收件對象、個人通知留存方式與列表更新範圍。事件名稱依 `internal/events` 的 `events.All` 登記。

#### 5.1 隊伍

| 情境 | 收件對象 | 留存為通知 | 更新公開／公會列表 |
|---|---|---|---|
| 建立隊伍 | 隊伍、隊長；公會隊伍另含公會 | | ✓ |
| 隊伍內容變更 | 隊伍、隊長（快速隊伍為參與者） | | ✓ |
| 收到申請 | 隊長（快速隊伍為房主）、隊伍 | ✓ | |
| 申請被接受 | 申請人、隊伍 | ✓ | ✓ |
| 申請被拒絕 | 申請人 | ✓ | |
| 申請被自動取消 | 申請人，訪客結束身分而取消的申請除外 | ✓ | |
| 申請人取消申請 | 隊長（快速隊伍為房主） | | |
| 成員加入 | 隊伍、隊長 | ✓ | ✓ |
| 成員離開或被移出 | 隊伍、仍在隊的原隊長。訪客或公會隊長交接時不另發接任通知 | ✓ | ✓ |
| 被踢 | 被踢者 | ✓ | ✓ |
| 狀態變更 | 隊伍房間 | | ✓ |
| 解散 | 隊伍房間。`LEADER_CLOSED` 的個人通知排除操作者，`GUILD_DISBANDED` 與 `ADMIN` 通知所有在隊帳號 | ✓ | ✓ |
| 閒置關閉 | 隊伍房間，個人通知給一般隊伍全隊、快速隊伍房主 | ✓ | 公會隊伍送 `parties.changed` 至所屬 `guild:{id}`，更新關團歷史 |
| 閒置提醒 | 一般隊伍的隊伍房間與全隊帳號，快速隊伍只通知房主。第一次與最後一次提醒都提供確認按鈕 | ✓ | |
| 確認仍在 | 成功後更新隊伍房間，不另送個人通知 | | |
| 攻略小工具狀態更新 | 隊伍 | | |
| 隊伍聊天 | 訂閱 `party:{id}:chat` 的在隊帳號與有隊聊資格的看房者 | | |

閒置通知 `party.idle_warning` 的 `data.stage` 第一次為 `WARNED`，最後一次為 `FINAL_WARNED`。一般隊伍另送同名事件 `{party_id, revision, stage}` 到 `party:{id}`。同帳號只收一則個人通知，手動佔位沒有收件人。快速隊伍只有房主收提醒，其他成員仍可透過聊天恢復閒置隱藏。確認時呼叫 `POST /parties/{partyId}/liveness`，過期回應可靜默處理（C79、C80、C82）。

隱藏、確認及掃描恢復會送 `party.updated {party_id, revision}`。可見狀態有變時另送 `party.status_changed {party_id, revision, status}`。離開或重回所屬列表時送 `parties.changed`，維持隱藏期間不通知列表。隱藏的公會隊伍關閉時會出現在歷史列表，因此通知公會房間。

關團送 `party.closed {party_id, revision, close_reason}` 到隊伍房間，結束在隊資格並撤銷訂閱。個人通知同名，內容見本文 [§3](#3-通知)。隊長解散以隊長角色為操作者，公會管理者代為關團則帶實際操作者目前的角色，無角色時為 `null`。`PARTY_CLOSED` 不逐人送離隊事件。各原因的收件者見 [design/03 §3.2](03-party.md#32-離隊與關閉原因對照事件與收件者)。

撤銷在交易提交後直接發布，可能先於 outbox 內的 `party.closed` 抵達。訂閱已撤銷的連線可能收不到後續房間事件。收到 `subscription.revoked` 涵蓋目前的隊伍房間時，前端要清除對應的本機狀態，重新取得 `GET /parties/{partyId}`，依 `status, close_reason` 顯示結果。回 404 時離開畫面，若要求密碼則回到驗證流程。快速隊伍因閒置關團時，一般隊員也能以此方式取得結果，不依賴個人通知。

申請、審核與取消（3.3）實際送出的事件名稱、payload 與通知對照見 [design/03 §11](03-party.md#11-33-的申請審核與取消契約與決定)。

隊伍設定、席位、離隊與踢人送 `party.updated {party_id, revision}` 到隊伍房間。真實角色離開另送 `party.member_left {party_id, revision}`，同帳號一次離開多個角色只送一次。隊長收到一筆 `party.member_left` 通知（含 `character_ids` 和 `reason`，本人離隊不送），被踢者另收到 `party.member_kicked`。帳號失去最後一個有隊聊資格的角色時撤銷隊聊，保有公會管理權時仍可訂閱狀態。額滿、重開空位的 `party.status_changed` 和設定、席位變動都不留存個人通知。

整隊編輯移出玩家時，沿用上述離隊事件與隊長通知。被移出者收到不可關閉的個人通知 `party.member_removed`，`data.character_ids` 列出該帳號被移出的角色，操作者為隊長角色或代為操作的公會管理者目前角色。同帳號一次只收到一筆，即使仍有其他角色在隊也會通知。操作者移除自己的分身不通知自己。換格與手動佔位的變動都不送離隊事件或個人通知。個人通知沿用 `notification.created` 推播。

訪客登出、過期或登入既有會員時，依 C85、C86 處理。

- 訪客的待審申請以 `GUEST_EXPIRED` 取消，不送自行取消事件或個人通知。訪客與登入的會員都不會因這次身分切換收到 `party.member_removed`。
- 隊伍未關閉時，訪客離隊沿用 `party.updated` 和 `party.member_left`。原隊長仍在隊時，收到 `reason="GUEST_EXPIRED"` 的離隊通知。即使登入的會員恰好是原隊長，也只依隊長身分收到這則通知。
- 訪客隊長離開或補辦舊隊伍缺少的交接時，接任者從隊伍更新得知交接。無人可接時直接送 `party.closed`，`close_reason="LEADER_EXPIRED"`，不送 `party.member_left`。其他待審申請人收到 `party.application_auto_cancelled`，`reason="PARTY_CLOSED"`。

#### 5.2 公會

| 情境 | 收件對象 | 留存為通知 |
|---|---|---|
| 公會建立／更新（`guild.created`／`guild.updated`） | 公會 | |
| 公會解散（`guild.disbanded`） | 公會、所有成員 | |
| 成員加入（`guild.member_joined`） | 公會 | |
| 成員離開或被踢（`guild.member_left`） | 公會、被移出者 | |
| 職務變更（`guild.member_role_changed`） | 公會、當事人 | |
| 新的加入申請（`guild.join_request.created`） | 會長與幹部 | |
| 加入申請審核結果（`guild.join_request.reviewed`） | 申請人 | `guild.join_request_reviewed`（C45、C160） |
| 公告建立、修改（含置頂）或刪除 | 公會成員 | |
| 配對完成（`guild.match.completed`、`guild.match.assigned`） | 公會收到批次摘要，入隊帳號另按隊收到自己的分配結果 | 試算、存草案與未建隊的批次不通知 |
| 公會聊天（`chat.message_created`） | 公會成員 | |

入會審核結果的個人通知比即時事件多帶 `guild_name`，其餘欄位相同。切換加入方式不會結束舊申請。本人直接加入或公會解散而自動取消的待審申請不送審核結果。離會引起的隊伍待審取消則沿用 `party.application_auto_cancelled`，`reason` 為 `GUILD_LEFT`。

#### 5.3 系統

| 情境 | 收件對象 |
|---|---|
| 在線人數（`system.online_count`） | 所有連線 |
| 線上角色名單變動（`system.online_characters_changed`） | 所有連線 |
| 公開公告異動（`system.announcements.changed`） | 所有連線 |
| 跑馬燈更新（`system.notice.updated`） | 所有連線 |
| 角色資料更新（`character.updated`） | 角色擁有者（`account:{id}`） |
| 大廳聊天（`chat.message_created`） | 訂閱 `lobby` 的連線 |

- **公會加入申請的審核結果**（核准或拒絕）留存為申請人的個人通知。其他公會事件只即時推送（已確認 Q25，C45、C160）。
