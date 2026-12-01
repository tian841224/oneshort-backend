# 00 — 設計總覽：為什麼重寫、改成什麼

狀態：設計定稿（2026-12-01）｜適用：新 repo `oneshort-server`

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

- 使用者可見功能與舊系統一致（功能基準見 [README](../../README.md#功能基準相同功能的定義)）。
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
7. **契約優先**：兩份 OpenAPI 檔是唯一契約——`api/openapi.yaml`（HTTP）、`api/events.yaml`（即時事件 payload），程式碼由它們產生。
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

## 5. 待確認事項

由設計推導、尚未經使用者確認的商業規則。**擋住的階段開工前必須確認**（見 [roadmap](../roadmap.md)）；確認後把結論寫進對應設計文件、決策摘要或刻意變更清單，並刪除該列。來源：2026-12-01 的商業規則審查。

| # | 事項 | 目前預設 | 擋住 |
|---|---|---|---|
| Q6 | 訪客合併時，**訪客是隊長**怎麼辦（同隊重複或活動衝突時） | 同隊重複 → 目標角色接任隊長；活動衝突且是隊長 → 關閉隊伍（新增 close_reason `MERGE_CONFLICT`）。「目標帳號沒有角色」= 沒有未刪除的角色 | Phase 1 |
| Q7 | **已登入的會員**再走快速登入或 Discord 登入；以及用代碼登入既有帳號時，目前角色是否同時設為主角色 | 視為切換帳號：撤銷目前 session、登入新帳號，不做合併；目前角色 = 代碼對應的角色，同時設為主角色（design/02 §4.2） | Phase 1 |
| Q8 | 舊系統「Discord 登入時以角色代碼自動綁定快速登入帳號」的分支要不要保留 | 保留（沿用舊規格 `auth.md` 的 callback 順序） | Phase 1 |
| Q9 | **閒置計時**：預約隊伍的起算點、哪些操作刷新計時、手動隱藏是否計時 | 起點 = max(last_activity_at, scheduled_at)；刷新：建立、PATCH／PUT、席位異動、申請、接受、加入、離隊、踢人、liveness；不刷新：拒絕、取消申請、聊天、visitor 進房；手動隱藏不計時，取消隱藏等同確認仍在 | Phase 3 |
| Q10 | `recruit_until`／`active_until`／`timing` 的語意 | `recruit_until` 只影響公開列表（常數 1 小時，滑動）；`active_until` 預設：一般 +24h、配對生成 = scheduled_at +2h，到期關閉（列入刻意變更）；`timing` 建立後不可變更 | Phase 3 |
| Q11 | 接受申請後要取消哪些待審申請；申請時是否預檢排他 | 只有接受進入**排他隊伍**時，才取消該角色在其他排他隊伍的待審；排他預檢只在「免審核、立即接受」時套用 | Phase 3 |
| Q12 | 整包編輯（PUT）的衝突與邊界 | 保留舊系統兩種 409（revision 漂移可重送、`PARTY_SLOT_CONFLICT` 需人工確認）；PUT 把待審者放進席位 = 走接受流程；隊長不能離隊（回 409，要結束隊伍請解散） | Phase 3 |
| Q13 | **快速隊伍參與者狀態**（visitor／member／pending／rejected） | 必須先進房成為 visitor；被拒回到 visitor、可再申請；被踢完全移出；關團或訪客過期時刪除 visitor；`password_verified` 讓之後加入免再輸密碼；「關閉席位」= 刪除空席位 | Phase 3 |
| Q14 | 隊伍房間與聊天的可見範圍 | 聊天改發到 `party:{id}:chat`，只有成員可訂閱；`party:{id}` 給成員、管理者、visitor 接收隊伍更新；不做舊系統的「快速隊伍聊天鏡射到個人房」 | Phase 2 |
| Q15 | 公會成員離會／被踢時，公會隊伍的清理 | 沿用舊規則：由 slot_order 最小的剩餘成員接任隊長（跳過手動佔位），沒人才以 `EMPTY` 關閉；範圍 = 未關閉且 scheduled_at 未到的公會隊伍；已在隊伍的前會員保留成員權限直到自己離隊 | Phase 5 |
| Q16 | 配對生成隊伍的固定屬性 | 初始 RECRUITING（即使滿員）、`allow_unlinked=false`、無密碼、免審核、active_until = scheduled_at +2h（同舊系統） | Phase 5 |
| Q17 | 帳號合併時的公會會員資格；手動配對可覆寫的參數 | 會員資格搬到目標帳號，同公會已有則保留較高職務；週確認改由用例刪除；手動配對參數補齊最低人數、最低等級、席位模板（同舊系統） | Phase 5、7 |
| Q18 | 通知類型與四個偏好欄位的對照 | 寫一張「通知類型 → 偏好欄位」表；偏好只決定要不要寫入通知，房間事件照常送；`discord_dm`、`marketing` 目前沒有對應功能，只儲存 | Phase 2 |
| Q19 | 聊天長度上限 | 隊伍、大廳 2000 字；公會以清洗後可見文字計 10000 字 | Phase 2 |
| Q20 | 在線人數廣播方式；OCR 是否開放訪客 | 在線人數改為每 10 秒廣播（列入刻意變更）；OCR 維持舊規則只限會員 | Phase 6 |
| Q21 | 失去資格時要撤銷哪些房間訂閱 | 支援「依前綴／公會範圍」撤銷；party 每次結束成員資格都送撤銷 | Phase 2 |
| Q22 | 地圖參照資料有一筆地區名稱錯字「路德ers湖」（應為「路德斯湖」），使它自成一個地區、代碼 07001 | 先保持與舊系統一致（代碼不變，方便資料搬遷），切換完成後再以 migration 修正 | Phase 7 |
