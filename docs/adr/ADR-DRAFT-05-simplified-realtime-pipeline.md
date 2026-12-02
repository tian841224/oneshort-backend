# ADR-DRAFT-05：簡化即時管線——outbox → Redis Pub/Sub，通知同步寫入

- 狀態：草稿
- 日期：2026-12-01
- 範圍：platform/outbox、platform/realtime、messaging

## 背景

舊系統一則通知要經過：outbox → relay（lease、fencing、退避）→ 兩階段 projection receipt → Redis Stream → 每台 gateway 一個 consumer group → 每台 gateway 回主庫查 receipt → per-group 去重 key → 3 個死信區 + replay 工具。另有 guide 自製的 Redis outbox、直接 XADD 的 ephemeral 事件。最終保證仍只是 at-least-once，且 WebSocket 緩衝滿時靜默丟棄。gateway 每送一個 frame 都對每個訂閱者回主庫重新授權。通知偏好存了但從未在投影時讀取。

## 決策

1. **通知在指令交易內同步寫入 PostgreSQL**：`messaging.Notify(ctx, tx, …)`，同時套用通知偏好。不再有事後投影與 projection receipt。會員與訪客相同；每則通知建立後保留 7 天（使用者確認，2026-12-01）。
2. **outbox 只負責即時推播**：`platform.outbox_events`（bigint id），交易內 `pg_notify` 喚醒；worker leader 依 id 順序 `PUBLISH rt:events`；發布失敗下輪重試；建立超過 2 分鐘仍未發布的事件（Redis 失敗或派送者停擺）不再個別發布，標記 failed 並改廣播一次 `system.resync` 讓客戶端整體重抓；已發布資料保留 3 天。
3. **WebSocket 是提示，不是資料來源**：frame 帶 ID、`revision`，以及前端不打 REST 就無法即時顯示的最少欄位（例如聊天本文），規則以 design/05 §2.3 為唯一定義；重連或收到 `system.resync` 時客戶端以 REST 重抓。
4. **授權在訂閱時做一次**；資格消失時由擁有模組在同一交易 enqueue `subscription.revoked`，commit 後再直接發布一次（撤銷快速通道，2026-12-02 審查後加入），gateway 依序處理，不再每個 frame 查資料庫。撤銷事件不套用 2 分鐘丟棄規則；Redis 重連或 `system.resync` 時，gateway 先收回本機所有私密房間訂閱並重新解析 session，強制客戶端重新訂閱與重新授權。
5. **緩衝滿就關閉連線**（4429），不再靜默丟訊息。
6. **系統廣播**（在線人數）直接 PUBLISH，不經 outbox。程序間控制（session 撤銷）用 `rt:control`。
7. **聊天快速通道**（使用者確認只用 WebSocket、不做 HTTP 備援，2026-12-01）：聊天只以 WebSocket `chat.send` 發送，HTTP 只提供歷史讀取；斷線期間由前端停用輸入或暫存，重連後以同一 `client_msg_id` 重送。交易只寫 `chat_messages`，commit 後由收到請求的 api 實例直接 `PUBLISH rt:events`，**不經 outbox**。這是「即時事件一律經 outbox」唯一的業務例外；客戶端必帶 `client_msg_id`，伺服器以唯一約束去重。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 維持 Streams + consumer group + receipts | 拒絕：機制過多、維運成本高，保證並沒有更強 |
| B. PostgreSQL LISTEN/NOTIFY 直接推給所有 api | 拒絕：NOTIFY payload 上限 8000 bytes；每個 api 都要一條長連線 LISTEN；Redis 本來就要用於限流 |
| C. 交易內直接 PUBLISH（不用 outbox） | 拒絕：交易內不得有外部 I/O；rollback 時會發出不存在的事件 |
| D. 引入 PostgreSQL 工作佇列套件（如 River）承載 outbox | 暫不採用：無法保證依 id 順序發布；多一個 0.x 依賴。若之後需要更強的工作佇列語意再評估 |
| E. outbox + 單一派送者 + Pub/Sub（本決策） | 採納 |
| 通知 N1. 通知改存 Redis | 拒絕：寫入只快不到 1 毫秒；但只能在 commit 後寫，當機會漏通知、需補償機制；Redis 會變成不能清空，違反 ADR-DRAFT-01 |
| 通知 N2. 會員存 PostgreSQL、訪客只即時推送 | 拒絕：省下的空間很小，通知程式卻要多一條訪客分支 |
| 聊天 F1. 只用 HTTP 發送、事件走 outbox | 拒絕：多一次派送者跳轉與兩次 outbox 寫入；跨站部署時 POST 可能多一次 CORS 預檢 |
| 聊天 F2. WebSocket 發送但事件仍走 outbox | 拒絕：只省掉 HTTP 開銷，主要延遲（派送者一跳）仍在 |
| 聊天 F3. 聊天不存資料庫、只走 Redis | 拒絕：違反 ADR-DRAFT-01（Redis 可清空）；公會聊天需保留 30 天 |
| 聊天 F4. WebSocket 為主＋HTTP 備援＋commit 後直接發布 | 拒絕（使用者決定）：兩條發送路徑要維持行為一致，多一組端點與測試；斷線期間以前端暫存＋重送處理即可 |
| 聊天 F5. 只用 WebSocket＋commit 後直接發布（本決策第 7 點） | 採納：訊息本身已持久化，推播遺失可由歷史補回；只有一條發送路徑 |

## 後果

**好處**
- 刪除 projection receipt、Streams、consumer group、去重 key、3 個死信區、replay 工具、guide outbox、per-frame 授權查詢。
- 通知偏好生效。
- 同一聚合的事件依序送達；資格撤銷不晚於之後的聊天（撤銷與聊天都走 commit 後直接發布），撤銷遺失時以「收回私密訂閱 + 重新授權」兜底。

**代價**
- Pub/Sub 不保留訊息：gateway 與 Redis 斷線期間的事件會遺失，靠 `system.resync` + REST 重抓補齊（與舊系統實際提供的保證相同）。
- 所有 gateway 收到所有事件再本機過濾；規模大到單一頻道成為瓶頸時，改為依房間雜湊分頻道（需 ADR）。
- 單一派送者是吞吐上限（預估每秒數千則以上，遠高於需求）；聊天不經派送者，所以聊天量不會擠壓其他事件。
- 聊天快速通道是一條額外路徑：不同 api 實例發布的聊天可能以毫秒級差距亂序到達，客戶端須以訊息 ID 排序；發布失敗不重試，依賴重連或 resync 後讀歷史補齊。

## 驗證方式

- 整合：交易 rollback 時不發布；同房間依序送達；`subscription.revoked` 之後的事件（含聊天快速通道）不會送到被撤銷的連線；派送者停擺超過 2 分鐘後撤銷仍會送達；Redis 重啟後私密訂閱被收回、客戶端收到 `system.resync`、已撤銷 session 的連線被關閉；緩衝滿關閉連線。
- 聊天：相同 `client_msg_id` 重送（含斷線重連後）只產生一筆；限流與權限失敗回相同錯誤碼；Redis 不可用時發送仍成功、訊息可從歷史讀到。
- 指標：`outbox_oldest_unpublished_seconds` 告警。

## 相關文件

- [design/05-realtime-notification-chat](../design/05-realtime-notification-chat.md)
- [framework/06-events-and-jobs](../framework/06-events-and-jobs.md)
