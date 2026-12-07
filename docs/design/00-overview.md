# 00 — 設計總覽：為什麼重寫、改成什麼

狀態：設計定稿（2026-12-01）｜適用：新 repo `oneshort-backend`（原名 `oneshort-server`）

## 1. 背景與現況診斷

舊後端（Go + Gin + sqlx + PostgreSQL + Redis）功能完整，但複雜度集中在幾個根因上。以下數字取自 2026-12-01 的舊 repo master。

| 指標 | 舊系統 |
|---|---|
| 非測試程式碼／測試程式碼 | 約 55.8k 行／88.6k 行（party 模組 20.2k／35.2k） |
| API operation | 152 個 |
| migration／資料表 | 52 個／40 張 |
| 事件類型 | 34 種 |
| 執行檔 | 9 個（常駐 4 種角色） |
| Redis | 2 個角色，皆必須 noeviction + AOF |
| 單次修補紀錄文件 | 34 份，其中 20 多份在修補隊伍的競態與一致性 |

### 根因（依影響排序）

1. **隊伍有兩個真實來源。** 公開即時／快速／訪客隊伍以 Redis 為準，預約／公會隊伍以 PostgreSQL 為準。結果：13 個 repository 方法內部「先探 Redis、否則走 SQL」；最長的方法 799 行；至少 8 條寫入路徑；Redis 先寫、SQL 失敗再還原快照的補償；Redis 不能當快取；列表要把所有 Redis 隊伍讀進記憶體過濾；為防舊快照回灌又加了 ledger、快照版本表與 trigger。
2. **隊伍種類用路由區分。** `/parties/:id/*`、`quick-*`、`guest-*` 三組路由，12 種操作各寫三份（36 個平行用例），程式內約 280 處種類判斷。
3. **訪客沒有資料庫身分。** 因為沒有外鍵，活動排他要另做 Redis 版、通知要特判、登入認領要掃描全部隊伍、身分型別多達 5 種。
4. **角色資料被複製到 8 個地方**，靠兩階段 projector 回頭修補，其中 3 處沒修。
5. **事件管線疊了 10 層機制**（outbox、relay、兩階段投影收據、Redis Stream、每台 gateway 的 consumer group 與收據查詢、去重 key、3 個死信區、重送工具），保證仍只是 at-least-once。
6. **模組邊界失守。** guild 直接寫 `parties`、admin 重寫公會解散、auth 合併直接改 5 個模組的表，需要全域鎖順序文件避免死鎖。
7. **Session 名為無狀態、實為有狀態。** JWT + middleware 內 rotate + session 世代號 + 撤銷清單，每次驗證仍要查 Redis。
8. **營運面分歧。** 4 份互相矛盾的部署描述；CI 只跑 unit 測試；每個 request 在 handler 前有多次 Redis 往返；WebSocket 每個 frame 都回主庫重新授權。

這些都不是單點失誤；每次修補單獨看都合理。問題在於「Redis 當權威」這個根決策，讓每個功能都得付跨儲存一致性的成本。

## 2. 目標與非目標

**目標**

- 使用者可見功能與舊系統一致（各模組業務規則見對應 design 文件末尾的「附錄：…業務規則」與 [08-intentional-changes-and-migration](08-intentional-changes-and-migration.md)）。
- 每一個寫入操作都是單一 PostgreSQL 交易，沒有跨儲存補償。
- 新人或 AI agent 只看文件就能寫出風格一致的程式碼。
- 以「同時在線數百到數千人」的規模設計，保留水平擴充路徑。

**非目標**

- 不保留舊 API 路徑與格式（前端隨新契約重寫 API 層）。
- 不實作舊系統中未掛載的功能：封鎖清單（blocklist）、ready-check。
- 不在第一版導入讀取副本、分散式快取、訊息佇列中介軟體。

## 3. 設計原則

1. **單一真實來源**：所有業務狀態存在 PostgreSQL。Redis 只做 pub/sub、限流、在線狀態，整個清空也不會掉任何業務資料。
2. **一個指令 = 一個交易**：業務變更、通知、outbox 在同一個交易提交。交易內禁止任何外部 I/O。
3. **種類是規則，不是路由**：一種隊伍聚合，屬性組合推導出規則（`PartyPolicy`）。
4. **訪客是拋棄式帳號**：受限的帳號種類，要操作時才建立，過期自動清除。
5. **讀時 join，不複製**：角色顯示資料一律即時查詢。
6. **模組擁有自己的資料**：每個模組一個 PostgreSQL schema；跨模組只能呼叫公開介面或讀取對方公開的 `_v` view。
7. **Go 程式碼為唯一來源**：HTTP 層用 Gin 手寫（[ADR-DRAFT-12](../adr/ADR-DRAFT-12-gin-handwritten-http.md)），開發期不維護手寫 YAML 契約檔，接前端時再由 Go 程式碼（`Routes()`、struct、`internal/events`）自動匯出規格或 TypeScript 型別（[ADR-DRAFT-13](../adr/ADR-DRAFT-13-code-first-contract-export.md)）。
8. **先簡單、量測後再加**：快取、副本、拆服務都要有量測證據。

## 4. 決策摘要

| # | 決策 | 詳見 |
|---|---|---|
| D1 | 所有隊伍（含即時、快速、訪客參與）資料統一存 PostgreSQL | [ADR-01](../adr/ADR-DRAFT-01-postgresql-single-source-of-truth.md)、[03-party](03-party.md) |
| D2 | 訪客 = 拋棄式訪客帳號（`kind=GUEST`），操作時才建立 | [ADR-02](../adr/ADR-DRAFT-02-disposable-guest-accounts.md)、[02-identity](02-identity-and-session.md) |
| D3 | 訪客 session 滑動 24 小時；HTTP 與 WebSocket 心跳都算活動 | [ADR-03](../adr/ADR-DRAFT-03-sliding-server-side-sessions.md) |
| D4 | 訪客過期自動移出進行中隊伍；過期訪客是隊長時關閉隊伍 | [ADR-02](../adr/ADR-DRAFT-02-disposable-guest-accounts.md) |
| D5 | 訪客升級成會員時，訪客角色直接成為主角色 | [ADR-02](../adr/ADR-DRAFT-02-disposable-guest-accounts.md) |
| D6 | 會員 session 滑動 30 天、絕對上限 90 天；不透明 token、伺服器端儲存 | [ADR-03](../adr/ADR-DRAFT-03-sliding-server-side-sessions.md) |
| D7 | 模組化單體，單一 binary 兩種角色（`api`／`worker`） | [ADR-04](../adr/ADR-DRAFT-04-modular-monolith-single-binary.md) |
| D8 | 即時管線：outbox → 單一派送者 → Redis Pub/Sub → gateway；通知在指令交易內同步寫入 | [ADR-05](../adr/ADR-DRAFT-05-simplified-realtime-pipeline.md) |
| D9 | OpenAPI 契約優先、problem+json 錯誤格式 | [ADR-06](../adr/ADR-DRAFT-06-contract-first-openapi.md) |
| D10 | 不複製角色資料；純文字原樣儲存、輸出時由前端跳脫 | [ADR-07](../adr/ADR-DRAFT-07-read-time-join-and-raw-text.md) |
| D11 | 聊天只以 WebSocket 發送（不做 HTTP 備援）；聊天事件 commit 後直接發布（聊天快速通道，不經 outbox）；歷史以 HTTP 讀取 | [ADR-05](../adr/ADR-DRAFT-05-simplified-realtime-pipeline.md)、[05 §4](05-realtime-notification-chat.md#4-聊天) |
| D12 | 通知（會員與訪客）全部存 PostgreSQL，與業務變更同一交易寫入；每則通知建立後保留 7 天 | [ADR-05](../adr/ADR-DRAFT-05-simplified-realtime-pipeline.md)、[05 §3](05-realtime-notification-chat.md#3-通知) |
| D13 | 訪客登入既有帳號時合併：目標帳號沒有角色 → 收養訪客角色為主角色；目標角色已在另一個進行中的排他隊伍 → 把訪客移出那隊並在 `guest_merge` 回報 | [ADR-02](../adr/ADR-DRAFT-02-disposable-guest-accounts.md)、[02 §5.3](02-identity-and-session.md#53-訪客登入既有帳號合併) |
| D14 | 公會聊天保留 HTML（白名單清洗，欄位 `body_html`，同舊系統）；隊伍與大廳聊天是純文字 | [ADR-07](../adr/ADR-DRAFT-07-read-time-join-and-raw-text.md)、[05 §4](05-realtime-notification-chat.md#4-聊天) |
| D15 | 訪客合併時訪客是隊長：同隊重複 → 目標角色接任；活動衝突 → 交給席位最前的其他成員，沒人才關隊。已登入會員再登入 = 切換帳號；代碼登入的目前角色 = 代碼的角色，主角色不變。不做 Discord 以角色代碼自動綁定 | [02 §4.2–§5.3](02-identity-and-session.md#42-快速登入post-apiv3authquick-login角色代碼--pin) |
| D16 | 通知偏好生效（對照表）；公會聊天以可見文字計 10000 字；資格消失時依範圍撤銷房間訂閱；隊伍聊天另開 `party:{id}:chat` 只給成員，狀態房開放給 visitor，不做聊天鏡射 | [05 §2.2–§4](05-realtime-notification-chat.md#3-通知) |
| D17 | 隊伍：聊天也算閒置活動（掃描時讀聊天時間，不加寫入）；移除 `recruit_until`，`active_until` 只做列表篩選；只有即時隊伍（一般與快速）互相排他，預約隊伍不受限；整包編輯不能加入新的人；快速隊伍同一帳號被踢 3 次後不能再進 | [03 §1.1、§3、§4](03-party.md#3-聚合與狀態機) |
| D18 | 被踢 3 次上限適用所有隊伍；離會從所有未關閉的公會隊伍移出；配對生成隊伍滿員即 ACTIVE；帳號合併時公會會員資格搬到目標帳號；在線人數每 10 秒推播；移除 OCR；地圖錯字現在修正；匿名 WebSocket 同 IP 50 條 | [08 C38–C44](08-intentional-changes-and-migration.md#1-刻意行為變更清單) |
| D19 | 預約隊伍可改成「現在」開始，即時改預約仍不行（Q23，沿用舊行為）；公會加入申請審核結果留存為個人通知（Q25）；訪客佔用不設 2 小時期限（Q24）；Telegram 回覆完整顯示聯絡方式（Q26） | [03 §3](03-party.md#3-聚合與狀態機)、[08 C45–C47](08-intentional-changes-and-migration.md#1-刻意行為變更清單) |
| D20 | 2026-12-02 設計審查後的決定：Demo 與正式都用自訂網域、前後端同站（`SameSite=Lax`）；PIN 錯誤改依來源 IP 與全站失敗次數節流、不鎖本人（C48）；密碼隊伍驗證成功後給 24 小時檢視授權；大廳訪客訊息改顯示最新資料（C49）；Demo 可跑 `seed` 示範資料；撤銷訂閱加上快速通道與 resync 時收回私密訂閱 | [framework/10 §5](../framework/10-deployment-environments.md#5-網域與-cookie)、[02 §4.2](02-identity-and-session.md#42-快速登入post-apiv3authquick-login角色代碼--pin)、[03 §9](03-party.md#9-密碼)、[05 §2.2](05-realtime-notification-chat.md#22-房間)、[08 C48–C49](08-intentional-changes-and-migration.md#1-刻意行為變更清單) |

## 5. 待確認事項

由設計推導、尚未經使用者確認的商業規則。**擋住的階段開工前必須確認**（見 [roadmap](../roadmap.md)）；確認後把結論寫進對應設計文件、決策摘要或刻意變更清單，並刪除該列。

2026-12-01 審查出的 Q6–Q22 已在 2026-12-02 全部確認，結論見上方決策摘要 D15–D18 與 [design/08 刻意變更清單](08-intentional-changes-and-migration.md#1-刻意行為變更清單)。Q23–Q26 來自舊系統規格中標「⚠ 待確認」的條目（2026-12-02 併入 design 文件附錄時整理）；已在同一天全部確認（D19）。**目前沒有待確認事項。**之後發現新的未定規則時，照下表格式新增：

| # | 事項 | 目前預設 | 擋住 |
|---|---|---|---|
