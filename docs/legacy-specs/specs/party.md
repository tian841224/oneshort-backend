# Party 模組規格書

**路徑**：`internal/party/`（`domain.go` Party/Slot/Application 實體；`usecase*.go` 核心邏輯；`repository*.go` SQL/Redis 快取與交易；訪客互通：`usecase_guest_party.go` 建隊/申請、`usecase_guest_party_management.go` 隊長管理、`usecase_guest_claim.go` 登入認領、`handler_guest_*.go` HTTP 層；快速隊伍：`usecase_quick.go`）

> 本檔中的 ADR 參照（如 ADR-0015）指向根目錄 `oneshort` repo（`docs/decisions/`）的決策紀錄。
> 完整 endpoint 清單見 [features.md](../features.md)；quick / guest 端點的 request/response 形狀見自動產生的 [swagger.yaml](../swagger.yaml)。本文中的短路徑均相對 `/api/v2`。儲存 / 歷史 / 並行修復細節見 [party-lifecycle.md](../party-lifecycle.md)。

## 隊伍類型

| 類型 | 說明 | 目標參照 |
|------|------|---------|
| `BOSS` | Boss 討伐（即時或預約） | `raid_boss_options` |
| `GROUP` | 一般組隊任務（前端從預設任務清單選擇） | `raid_boss_options` |
| `TRAINING` | 練功地圖（需選擇 GameMap） | `maps` |

- 目標解析：`BOSS` / `GROUP` 優先使用 `target_option_id`，否則以 `target_name` 回查 `raid_boss_options`（回查時把已 sanitize 的 entity 跳脫名稱還原為原文再比對參照表的原文名稱，例如含 `<`、`>` 的地圖名；找不到時才當自訂名稱以跳脫後文字儲存）；`TRAINING` 優先使用 `target_map_id`，否則回查 `maps`。DB 內部把參照 ID 寫入 `parties.target_name`，Response 再解析回顯示名稱。
- 公開隊伍不需公會資格即可建立；公會限定隊伍（`POST /guilds/:id/parties`，`visibility=GUILD`）的成員資格與幹部管理規則見 [guild.md](guild.md)。

## 身份模型

- actor：
  - 帳號層使用 `actor_id`
  - 隊伍、申請與席位操作使用 `character_id`
  - 成員席位寫入 `filled_by`
- 未登入訪客：以 `quick_guest_token` cookie 識別，不建立 Postgres actor / character 帳號（見下方「訪客互通」）。

## 隊伍狀態機

```
RECRUITING
  ├─ 人數達上限 → ACTIVE
  ├─ 閒置 1 小時 → 自動改為 HIDDEN 並發送 party.idle_warning
  ├─ 隊長手動隱藏 → HIDDEN
  └─ 隊長解散 → CLOSED（party.disbanded 事件）

ACTIVE
  ├─ 有空位 → RECRUITING
  ├─ 閒置 1 小時 → 自動改為 HIDDEN 並發送 party.idle_warning
  ├─ 隊長手動隱藏 → HIDDEN
  └─ 隊長解散 → CLOSED（party.disbanded 事件）

HIDDEN
  ├─ 任一現有成員確認仍在（自動隱藏）→ RECRUITING / ACTIVE
  ├─ 隊長重新顯示（手動隱藏）→ RECRUITING / ACTIVE
  ├─ 自動隱藏後 55 分鐘仍無活動 → 發送最後提醒
  ├─ 最後提醒後 5 分鐘仍無活動 → CLOSED
  └─ 隊長解散 → CLOSED（party.disbanded 事件）

CLOSED
  └─ 唯讀查詢，不可再修改或重新顯示
```

`EXPIRED` / `DISBANDED` 仍作為 legacy terminal 狀態相容讀取；目前 repository 的解散 / expire 關閉路徑寫入 `CLOSED`，不可把事件名稱直接當成儲存狀態。`recruit_until` / `active_until` 是生命週期時間欄位，不表示超時後必然寫入同名 EXPIRED 狀態。

**可見性規則**：
- 對外搜尋只顯示 `RECRUITING` / `ACTIVE`；`HIDDEN` / `EXPIRED` / `CLOSED` / `DISBANDED` 均不對外可見。
- 「我的隊伍」保留目前仍為 `HIDDEN` 的隊伍，以及最近 72 小時內的 `CLOSED` / `DISBANDED`（`GET /parties?include_closed=true`）。
- `HIDDEN` 可能來自隊長手動隱藏，或系統在閒置 1 小時後自動隱藏（兩者恢復條件不同，見狀態機）。
- 手動隱藏經由 `PATCH /parties/:id` 的 `is_temporarily_closed` 欄位：`true` → `HIDDEN`（自公開搜尋移除、保留在我的隊伍）；`false` → 恢復 `RECRUITING` / `ACTIVE` 並清除 `last_idle_notified_at` / `last_idle_final_notified_at`。
- `HIDDEN` / `EXPIRED` / `CLOSED` / `DISBANDED` 不會因為 slot 容量變化而被強制改成可見狀態。

## 核心流程

### CreateParty

```
1. sanitizeCreatePartyInput()：XSS 過濾、去除多餘空白
2. 檢查隊伍類型與目標欄位組合是否合法
3. `leader_character_id` 必填，需通過角色所有權驗證（charVerify.VerifyOwnership）
4. 驗證 slots：至少 1 格、最多 6 格；`max_members` 必須等於 len(slots)；
   隊長可預填自己擁有的角色；同一角色不可出現在多個席位
5. 密碼邏輯：join_requires_password=true → join_password 必填；false → 清除 join_password
6. `allow_quick_login_players` 未提供時預設補成 true
7. 時序驗證：recruit_until <= active_until
8. 解析目標參照（見「隊伍類型」）
9. 依 scheduled_at / guild_id 分流建立：
   - scheduled_at = null 且 guild_id = null（公開立即隊伍）→ Redis-authoritative runtime（見「Redis 立即隊伍快取不變量」）
   - scheduled_at != null 或有 guild_id（預約 / 所有公會隊伍）→ DB Transaction：INSERT party + INSERT slots + durable outbox events
   - current_members 由已填席位推導；max_members 為唯讀衍生值（= slot 數）
   - 初始 status 同樣依占用推導：滿員為 ACTIVE，否則 RECRUITING，與 scheduled_at 是否在未來無關；SQL INSERT 明確寫入與 response、cache、party.created 相同的衍生狀態
   - revision = 1
10. party_id 加入 Redis ZSET "party_expiry"（score = recruit_until ms）
11. Bump 版本化快取版本號
```

此初始狀態保證修正新建 SQL-backed 一般隊伍，不回填歷史不一致資料，也不變更 schema default 或讀取修補政策；詳見 [建立狀態決策](../party-create-status-review-2026-10-14.md)。

### CreateQuickParty 的目前角色驗證

`POST /parties/quick` 對已登入且 claims 帶有角色的 caller，先以該明確的 character ID 讀 primary 的 owner、is_active 與完整顯示資料。Usecase 驗證仍屬於 caller 且 active，才把目前 profile 複製到 request-local viewer，建立 HOST、slot 及 response；不修改共用 claims，也不自行改選另一個角色。

- 角色不存在、已轉移或 inactive：回既有 `400 / PARTY_APPLICATION_VALIDATION_FAILED`，中性訊息 `current character is no longer available`。讀取失敗仍回 `500 / PARTY_QUICK_CREATE_FAILED`。兩者都在 repository create、created outbox、runtime、history 與 cache/expiry 更新之前停止。
- 未登入訪客及原本沒有 character claim 的 actor 保留既有 fallback、cookie 與 profile 行為；不把失效的非空角色 claim 降級為新 guest。合法身份仍可建立多間 quick room，不套用一般隊伍的活動排他規則。
- 這是 primary 驗證當下的 snapshot，不持有跨角色變更與 Redis publication 的鎖。驗證後才發生的 merge/deactivation、既有 room 的後續所有權收斂，以及 quick-enter 的 visitor snapshot 不在此保證內。建立的原始證據見 [HOST 決策](../quick-host-identity-review-2026-10-05.md)；新的 quick admission 規則如下。

### Quick Join／審核接受的目前角色驗證

`POST /parties/:id/quick-join` 在既有 MEMBER 重試及密碼檢查之後，對帶有明確角色的 actor 使用相同 primary resolver；OPEN／PASSWORD 的新成員，以及 APPROVAL 的新 PENDING snapshot，都使用目前 owner、active 與 profile。既有 MEMBER 的冪等回應不因角色之後失效而新增查詢或改變。

`PATCH /parties/:id/quick-applications/:appId` 的 accept 先驗 HOST 權限及 PENDING，再從儲存的 `actor:<uuid>` applicant key 取得原申請人，驗證同一個 application character。目前操作者 HOST 或舊 `Character.UserID` 不可代替 applicant key 授權。角色有效時，新的 member／slot 使用目前 profile；成功佔位後才同步 ACCEPTED application 的 actor profile，供事件使用。Guest 的申請時職業／等級快照保持原行為。

- missing／inactive／foreign character 回既有 `400 / PARTY_APPLICATION_VALIDATION_FAILED`；primary 查詢失敗回既有 quick action `500 / PARTY_INTERNAL_ERROR`。新角色的 canonical 名稱清理後為空也回既有 validation。
- 拒絕發生於會員／slot／application 變更、history、semantic outbox 及 list-cache invalidation 之前。原申請保持 PENDING，不自動刪除、取消或改選另一個角色；HOST 仍可 reject，申請人仍可 cancel。
- Guest、原本沒有角色 claim 的 actor、密碼／審核 gates、同一身份加入多個 quick rooms，以及 standard party 的活動排他規則都不變。沒有新 session revocation、public DTO 或事件欄位。

**Quick party 讀取隊伍失敗的錯誤映射**：quick party usecase（enter／join／leave／申請列表與審核／取消申請／更新／替換／踢人／關閉／讀取）載入隊伍時，只有 repository 回 `ErrPartyNotFound`（隊伍真的不存在）才回 `404 / PARTY_QUICK_NOT_FOUND`；Redis／DB 暫時性故障會包裝後往上傳，由 handler 記 error log 並回 `500 / PARTY_INTERNAL_ERROR`。先前所有 `GetParty` 錯誤都被誤映射為 404，使故障期間前端可能清除本機隊伍狀態。
- 驗證涵蓋 primary read 之前已提交的變更；不宣稱對後續跨 SQL／Redis 角色變更線性一致。quick-enter、既有會員後續管理及歷史身份收斂保持原範圍。完整取捨及 measured HTTP evidence 見 [admission 決策](../quick-admission-identity-review-2026-10-05.md)。

### SQL-backed standard acceptance 的角色資格

`PATCH /parties/:id/applications/:appId` 在既有 reviewer 授權及 PENDING 檢查後，SQL acceptance transaction 對原 application 的 applicant character 另做 primary `SELECT ... FOR SHARE`，重讀 canonical profile 與 `is_active`。相同 locked profile 用於 slot 相容性、成員及事件身份，鎖保留至 slot／application／party／history／outbox transaction commit。

- missing／inactive applicant 回 `400 / PARTY_APPLICATION_VALIDATION_FAILED`，中性訊息 `applicant character is no longer available`；資料庫讀取失敗仍是既有 500。已登入 actor 透過 `/guest-applications/:appId` 呼叫同一 review usecase 時使用相同 validation mapping。
- 拒絕保留原 PENDING、競爭申請、slots、party count/status/revision、history 與 outbox；不執行成功後的 cache invalidation／招募刷新。隊長仍可 reject、申請人仍可 cancel；重新啟用同一角色後可再接受原申請。
- deactivation 先取得不相容 row lock 並 commit：accept 等待後重讀 inactive，拒絕。accept 先鎖定 active 角色：deactivation 等待至 admission commit，之後仍可停用既有成員；不新增停用限制或自動退隊政策。`FOR KEY SHARE` 不足以阻擋一般 non-key `is_active` UPDATE。
- 未來排程仍可多隊並存且不取得 ongoing activity reservation。此段保證屬 SQL-backed acceptance；Redis-only standard immediate 的資格鎖見下節，quick admission 維持其既有邊界。Genuine guest 只適用 immediate public party，沒有 SQL character。

實測基線、方案取捨、兩種 lock winner ordering 與限制見 [standard eligibility 決策](../standard-application-eligibility-review-2026-10-05.md)。

### Redis-only standard immediate acceptance 的角色資格

公開、無 guild／schedule、非 quick 的 Redis standard application，在持有 party lease 前先對原 applicant C 取得 primary `FOR SHARE`。取得 lease 後重讀 mapping／application ID／party ID／ApplicantID／guestness／PENDING，才以同一 locked canonical profile 分配 slot。角色 tx 同時供應 member display、legacy scope、competing fallback 與 history/outbox，避免持有一條 pool connection 又等待第二條。

- missing／inactive C 使用相同 `400 / PARTY_APPLICATION_VALIDATION_FAILED`；保留 raw PENDING、競爭申請、roster/count/status/revision、history/version 與 semantic outbox；失敗 review 所取得的 ongoing reservation 依既有 cleanup 釋放。
- C 先停用並 commit → accept 等待後拒絕；accept 先取得 active row lock → 鎖跨 Redis publication 與 SQL history/outbox commit，之後仍可停用既有成員。SQL 先於 Redis 的鎖序與角色投影一致。
- 成功會移除 Redis PENDING payload／mapping／actor ref，不建立 SQL ACCEPTED row。Genuine guest 保留 inline profile，不查 SQL character。reject／cancel 與重新啟用原 C 後重試均保留。
- 這不是 SQL＋Redis 原子 commit；crash、lease loss、partial Redis failure、ambiguous SQL commit 與 failed compensation 仍有恢復窗口。沒有新增 merge/original-actor ownership policy，也不宣稱所有 application display 都過期。

實測紅燈、方案比較、single-connection／winner tests 與限制見 [immediate eligibility 決策](../immediate-application-eligibility-review-2026-10-05.md)。

### 時間窗口與 Sliding Expiration

| 欄位 | 說明 |
|------|------|
| `scheduled_at` | 活動預計開始時間（null = 立即開始） |
| `recruit_until` | 招募截止；自動設為 now（或 scheduled_at）+ `ACTIVITY_VISIBILITY_DURATION`（預設 1 小時） |
| `active_until` | 隊伍有效期限；自動設為 now（或 scheduled_at）+ 24h |

會延長招募生命週期的成員操作（申請、接受、席位/隊伍內容變更等）→ `recruit_until` 自動延長至 now + `ACTIVITY_VISIBILITY_DURATION`。拒絕申請與申請者自行取消**不**延長，避免無實質活動的隊伍變成殭屍招募。

Redis-only recruitment refresh 使用 WATCH 重讀目前 snapshot，只改 `recruit_until` 並限制於目前 `active_until`；不能用舊整隊 snapshot 蓋掉剛加入的成員、revision 或 CLOSED 狀態。此 metadata-only 路徑不重寫 roster/history，也不重入呼叫者可能已持有的 party lock。Redis/enrichment 讀取錯誤不視為 SQL-backed，不能在零筆 SQL UPDATE 後刪除唯一 runtime snapshot。

### PATCH 部分時間窗口

一般 actor `PATCH /parties/:id`、guest-settings（含 actor alias）及 quick-settings 共用 `recruit_until <= active_until` 不變量。明確提供 `recruit_until` 時，以本次 `active_until`（若有）或儲存層的目前值為上界；超過上界回 `400 / PARTY_APPLICATION_VALIDATION_FAILED`，不套用同次欄位、不增加 revision／history／outbox，也不刷新 expiry 或 list version。兩端相等合法，不把無效明確值悄悄截短。既有讀取的 TTL／索引修補不屬於 requested mutation。

只提供 `active_until` 時仍可縮短或延長期限。若繼承的招募時間超出縮短後期限，於同次 persistence 先截至新 `active_until`，涵蓋 `RECRUITING`、`ACTIVE`、`HIDDEN` 及 hide／reopen。`recruit_until` 的 omission 保留，因此成功後既有 sliding refresh 仍只調整 `RECRUITING`。PATCH response 是 refresh 前已合法的 snapshot；後續 best-effort refresh 可能令儲存的招募時間不同。Expiry ZSET 的既有 heuristic 不保證與招募時間相等。

SQL 明確招募時間在同一 transaction 鎖住目前 deadline 後驗證；active-only 使用同次 UPDATE 的 `LEAST`，不依賴可能過期的 detail cache。Redis 以 mutation 路徑重新讀取的 snapshot 套共用 domain 規則，先驗證才 enqueue／寫入。SQL CHECK 保留；沒有新增跨 SQL／Redis 原子性、lease fencing、排程順序或 24 小時 lifetime 上限保證。 方案取捨、實測及限制見 [PATCH 時間窗口決策](../party-patch-time-window-review-2026-10-14.md)。

### Apply（申請加入）

```
1. `character_id` 必填，需通過 primary 角色所有權及 active 驗證
2. 資格檢查：`allow_quick_login_players=false` 時，
   - linked_providers 僅有 quick_login、未綁 discord 的 actor 不可申請
   - 未登入訪客同樣被擋（語意已擴張為「允許未綁 Discord 的參與者」，ADR-0015）
3. 密碼驗證（若需要）：隊長帳號擁有者免密碼；其他人需提供正確密碼（`partyPasswordMatches`；資料庫 / Redis snapshot 使用 `partypassword` 加密存放，不能描述為明文儲存）
4. 位置與空缺驗證：
   - `target_slot_id` 僅代表偏好位置，不保證最終分配到該格；若有值必須屬於該隊伍
   - 角色必須至少符合一個目前可用 slot（job_class、min_level、max_level 全部符合）
   - 只允許使用「目前已存在且未填滿」的顯式 slot，不可依剩餘容量動態建立 slot
5. join_requires_approval=true → 建立 PENDING 申請等待審核
   join_requires_approval=false → 建立申請 + 立即 AutoAccept（行為同下方 accept）
6. 刷新 recruit_until（Sliding Expiration）；Bump 快取版本
```

`GET /api/v2/applications/me` 聚合目前 actor 的所有 pending applications，每筆附 `party` 摘要（JOIN `parties`；Redis-only 立即隊伍以 party cache fallback 補上相同摘要），供前端列表避免 N+1 party detail 查詢。

### 我的待審申請聚合讀取

`GET /api/v2/applications/me` 與 `GET /api/v2/parties/:id/my-applications` 共用 actor 聚合 reader。SQL pending query、Redis actor refs 的 SMEMBERS 或已納入 scope 的 application list LRANGE 失敗時，回既有 `500 / failed to list my applications`；不將錯誤當成空清單，也不回傳先前已累積的 SQL／Redis 部分結果。repository 保留 error cause，HTTP 不暴露 key、query 或內部錯誤。已登入 actor 的 `DELETE /api/v2/parties/:id/guest-applications/me` 共用此 reader；讀取失敗回既有 `500 / PARTY_APPLICATION_INTERNAL_ERROR / failed to cancel application`，不開始取消。

成功讀取保留 SQL-first 與既有 SQL created_at 排序、Redis set traversal（無全域時間排序保證）、PENDING／app-ID dedup／scope filters、malformed ref／JSON 跳過、既有 guild membership filtering、stored/cache party summary 與 best-effort character hydration。合法空集合仍是 `[]`，沒有新增 provider 限制或儲存層 fallback。其他 party-cache classification／visibility lookup 錯誤政策、quick 專用 reader 與 genuine guest cancellation 均不變。詳見 [聚合讀取決策](../applicant-aggregate-read-error-review-2026-10-14.md)。

### 隊伍待審清單讀取

`GET /api/v2/parties/:id/applications` 與 `/guest-applications`（已登入 actor alias 或符合既有規則的 genuine guest leader）成功時回傳待審 application 原始陣列；沒有待審資料時仍是 `[]`。Redis-authoritative standard party 的 LRANGE command 失敗時，repository 保留 error cause 並回傳錯誤，不把未知結果當成空清單，也不向 SQL fallback。一般 endpoint 使用既有 `500 / internal server error`；guest endpoint 使用既有 `500 / PARTY_APPLICATION_INTERNAL_ERROR / failed to list applications`，不暴露 Redis key 或內部錯誤。

成功讀取仍保留 Redis list 順序、只列 PENDING、跳過單筆 malformed JSON、角色補齊失敗時保留原 application；SQL-backed 清單仍由 primary SQL 依 created_at 排序，即使有 Redis cache 或 scheduled_at 已清空。Quick 清單走獨立 snapshot 路徑，既有空值與 token sanitization 不變。這不修正初始 party/cache classification 失敗、其他忽略的讀取錯誤或資料遺失；成功讀到 missing key 仍依現有模型視為空清單。詳見 [讀取錯誤決策](../party-application-read-error-review-2026-10-14.md)。

### ReviewApplication（審核）／AutoAccept

```
1. 驗證申請存在且屬於此隊伍；確認隊伍非 CLOSED / EXPIRED / DISBANDED
2. 驗證操作者為隊長；公會隊伍（visibility=GUILD）額外允許公會 LEADER/OFFICER 審核
3. action=accept（AutoAccept 同）：
   - 立即進行中活動 → 對 applicant character 套用排他鎖（見「活動排他鎖」）
   - 從「目前所有未填且相容」的 slot 中選出最佳位置：
     1) 明確 job_class 匹配優先於無職業限制
     2) 等級區間較窄優先
     3) is_required=true 優先
     4) slot_order 較小優先
   - 更新實際 slot：is_filled=true、filled_by=character_id
   - 將 party_applications.target_slot_id 改寫成實際分配到的 slot
   - 取消申請者在其他隊伍的所有 PENDING 申請 + 通知
   - 其他原本指向該實際 slot 的 PENDING 申請，依 created_at ASC 重新判斷：
     有其他相容空位 → 保留 PENDING 並改寫 target_slot_id；無 → 自動取消並通知
   - 刷新 recruit_until
4. action=reject：status=REJECTED；不刷新 recruit_until
```

### KickSlotMember／離開隊伍

```
1. 權限：隊長 OR 席位擁有者本人（自願離開）；公會隊伍額外允許公會 LEADER/OFFICER 踢出
   - 隊長只能踢其他成員，不可用此流程移除自己的隊長角色（要結束隊伍改走解散）
   - `filled_by = null` 但 `is_filled = true` 的手動隊員席位，由隊長或有管理權的公會幹部移除
2. 確認隊伍非 CLOSED / EXPIRED / DISBANDED
3. slot.is_filled=false、slot.filled_by=null；釋放排他鎖
4. 重新計算 current_members 與狀態：
   可見隊伍：currentMembers < maxMembers → RECRUITING；>= → ACTIVE；HIDDEN / 終止狀態不被容量重算重新公開
5. 通知：成員移除（踢出或自願離開）一律對隊長個人 room 與隊伍 room 發 party.member_left；
        若為隊長踢出，額外對被踢者個人 room 發 party.member_kicked
        （rooms/recipients 權威見 event_contract.md Event Matrix）
6. Bump 快取版本
```

`POST /parties/:id/slots/:slotId/kick` 與 `POST /parties/:id/guest-slots/:slotId/kick` 共用同一個錯誤映射（`respondKickSlotError`）：席位不存在／未被佔用 → 400 `PARTY_APPLICATION_VALIDATION_FAILED`（ValidationError）；隊伍不存在 404；已關閉／quick 忙碌 409；僅限隊長／不可踢隊長／需公會身分／僅限即時隊伍 403；**其他未知錯誤一律 500 `PARTY_INTERNAL_ERROR` + 固定訊息 `failed to remove slot member`**，原始錯誤只寫入 error log（含 `party_id`、`slot_id`），不回給客戶端。

### 密碼與頻道遮罩

- 可管理該隊伍的隊長 / 公會幹部可取得編輯所需密碼；其他人不回傳 `join_password`。一般非成員查看密碼隊伍時 `GET /parties/:id` 回 403（`ErrPartyPasswordRequired`），可改走 `POST /parties/:id/verify-password` 驗證；驗證密碼本身不授予成員或聊天權限。
- 已存在的 standard guest PENDING 申請是恢復例外：有效 guest session 可取得遮蔽密碼與頻道的詳情，`viewer_capabilities.chat_reason=PENDING_APPROVAL`；仍不具成員、聊天或頻道權限。拒絕 / 取消後失去 pending 狀態，只有實際佔用 guest slot 才升為 member。取消申請在 per-party lock 下重新檢查 PENDING，避免和 acceptance 競爭。
- `channel`（遊戲頻道）欄位對非成員/非隊長遮罩。快速隊伍例外：開放房間可在進入聊天室前查看頻道；尋找大廳卡片在 `show_channel_on_card=true` 時可顯示頻道；密碼房或審核房未公開頻道仍維持遮罩。

### 活動排他鎖

- `activity_presence_locks` 表：`character_id` → `activity_id` + `activity_type`；同一 actor 只能有一個「進行中」活動，衝突（activity 模組的 `ErrAlreadyInOngoingActivity`）才映射為 `ErrActivityConflict`（HTTP 409）；DB 逾時、連線錯誤等其他 `JoinActivity` 失敗保留原因往上傳，回 5xx 並被記錄，不偽裝成 409。
- 只對立即進行中的 party 套鎖；預約活動（`scheduled_at` 在未來）加入時不佔鎖，`is_scheduled=true` 標記為預約，不預占即時排他鎖。
- 一律以 `character_id` 寫入；離隊/被踢時釋放。
- 每次成功取得鎖代表本次 operation 擁有失敗清理權。Actor 與 guest 即使重複加入同一隊伍，也不能再次取得尚未到期的 reservation，避免重複請求失敗時釋放已入隊成員的鎖。
- 接受或 auto-accept 後，自動取消該 actor 在其他隊伍的 PENDING 申請，並對每筆送出個人通知（持久化到 `notifications`）。
- 訪客改用 Redis 鎖（見「訪客互通」）；申請/接受/踢人/離隊的鎖分支一律依「申請人／成員自身」是否為訪客（`applicant_is_guest` / `filled_by_is_guest`）決定走 DB 排他鎖或 Redis 訪客鎖，與隊伍由誰建立無關。
- Guest stale takeover 與 placeholder rebind 使用 compare-and-set，release 使用 compare-and-delete；只有權威查詢確認舊隊伍不存在或已關閉才 takeover，暫時儲存錯誤 fail closed。清理使用有 timeout 的獨立 context，不因 HTTP request 取消而留下兩小時 placeholder。

### 快取預熱

- 每日午夜預熱使用 `MIDNIGHT_TIMEZONE` 計算下一次本地午夜，預設 `Asia/Taipei`。
- 到點後執行 `PrewarmScheduledParties` 並傳入該時區，確保查詢視窗與觸發時間對齊，避免預約活動跨日後列表快取仍是冷資料。

### 個人事件路由

- 所有個人事件都走 `actor:{actor_id}`。

## 席位規則（Slots）

- 每個隊伍最多 **6 個席位**（`ErrMaxSlotsReached`）；slot 本身就是容量，`max_members` 為唯讀衍生值（永遠等於 `len(slots)`）。
- `current_members` 由所有 `is_filled=true` 的席位推導；隊長必須永遠佔用其中一格。
- 席位新增/更新/刪除與完整隊伍 snapshot 編輯預設只有隊長可操作；公會隊伍額外允許公會 LEADER/OFFICER 管理。
- 席位可設定 `job_class`、`min_level` / `max_level`、`is_required`；等級範圍固定 1～200，見 [field-ranges.md](field-ranges.md)。
- 席位可預填（建立時 `filled_by` 即指定角色）；隊長可直接把自己擁有的角色指定到空 slot，不必先建立 pending application。
- 空席位可填入的 `filled_by` 值（仍需各變異流程驗證）：隊長自己擁有的角色、已在隊伍中的角色、或對此隊伍有 pending application 的角色；同一角色不可重複出現在多個席位。
- `filled_by` 有值即視為已填入成員；不接受 `filled_by != null` 且 `is_filled = false` 的半完成狀態。
- 席位回應附帶填充者展示資訊（`filled_by_name` / `filled_by_code` / `filled_by_job` / `filled_by_level` enriched 欄位）。
- Slot 讀寫一律綁定 route 的 `party_id` 與 `slot_id`；不能持 A 隊權限操作 B 隊的 slot。已填入 actor / guest 身份的席位不得透過 `UpdateSlot` 直接清空或換人，必須走 kick / leave 清理 activity locks 與 accepted application。無身份的手動 placeholder 仍可編輯。
- 隊長席位不得被清空或替換；席位刪除前必須先移除成員。`CLOSED` / `EXPIRED` / `DISBANDED` 隊伍不可新增、更新、刪除或踢出 slot 成員。
- Slot requirement replacement 保留既有 guest 的身份旗標及暱稱 / 職業 / 等級 snapshot。
- 任何 party / slot / member 狀態變動都必須遞增 `revision`。
- 快速隊伍例外：slot（需求定義）只代表空位開啟/關閉與已佔用狀態，不支援職業/等級/是否必填等**加入條件**；`PUT /parties/:id/quick-settings` 會清除或忽略這些條件，`max_members` 由保留的 slot 數量推導。這與**佔用者顯示快照**（`filled_by_job` / `filled_by_level` / `filled_by_is_guest`）是兩回事：訪客佔位者若在建立/加入/申請時提供完整職業＋等級（`guest_job_class_id` + `guest_level`），會存到該席位供前端比照一般隊伍樣式渲染；缺任一項則只顯示暱稱，兩者都不影響誰能加入。

## 編輯隊伍的版本衝突（`PUT /parties/:id`）

```
ReplaceParty:
1. 前端送出完整 party snapshot + revision
2. 既有 slot 附帶 `base`（使用者開始編輯時看到的 slot 狀態）
3. 刪除既有 slot 改放進 `deleted_slots[]`，讓後端比較刪除前的舊狀態
4. 後端比對目前 server slots 與 client base：
   - 只有版本漂移、沒撞到硬衝突 → 回 party revision conflict
   - 偵測到硬衝突 → 回 PARTY_SLOT_CONFLICT
```

**硬衝突定義**：
- `member_joined_while_editing_slot`：正在改某格 slot，該格同期間被新成員填入
- `member_changed_while_editing_slot`：正在改某格 slot，該格佔位狀態同期間被換人
- `member_joined_while_deleting_slot`：打算刪掉的 slot 在送出前已被新成員佔用

**slot `base` 的文字比較**：判斷「這格是否被使用者本人改過」（`slotInputChangedFromBase`）時，`note` 的兩邊（slot 本身與 `base`）都先經 `SanitizeText` 正規化（HTML 剝除、entity 跳脫、trim）後才比較；`SanitizeText` 冪等，所以原文、已跳脫的 entity 版本、或一邊原文一邊 entity 的組合，只要內容相同就視為未變更。若只正規化 slot 而不正規化 `base`，含 `& < > " '` 的未編輯備註會被誤判為已變更：在「同時有人加入該格」的 stale revision 下，本應回一般 `PARTY_REVISION_CONFLICT`（前端可刷新後自動重送一次）的情況，會變成 `PARTY_SLOT_CONFLICT`（`member_joined_while_editing_slot`／`member_changed_while_editing_slot`，需隊長手動確認、不可自動重送）。revision 相符時不會進入這個比較，因此不影響寫入結果，只影響衝突分類。另外，`<` 後緊接字母的片段（如 `<y`）在 sanitize 時被視為標籤殘片而移除，與 entity 形式 `&lt;y`（保留為文字）並不等價，兩者比較結果為「已變更」。

**處理原則**：一般 stale revision 允許前端刷新最新 detail 後（若 editable snapshot 未變）以新 revision 自動重送一次；硬衝突不可自動覆蓋或重送，前端必須先同步最新 party 再由隊長重新確認衝突格。「某成員離開，slot 變空」這類未與本次結構修改互撞的情況不屬於硬衝突。

**實作補充**：DB-backed repository 以 `SELECT ... FOR UPDATE` 鎖住 party 與現有 slots 後比對 revision；Redis-only 路徑與 slot / membership / close 操作共用 per-party lock，取得鎖後重讀最新 snapshot。成功時重建 slots（已保留 slot 不會因 payload 漏帶 `filled_by` 就遺失既有成員）、刪除未保留的空 slot、重算 `current_members` / `max_members` / `status`、`revision + 1` 並發送一次 `party.updated`。HTTP 回應：一般漂移回 `409 { error: "party revision conflict" }`；硬衝突回 `409` 且 body 帶 `code: "PARTY_SLOT_CONFLICT"`、最新 `party` 快照與 `conflicts[]`，前端應先同步該快照再要求隊長依衝突格重新確認。

標準 PUT（含 `/guest-settings` 的標準隊伍路徑）的 retained-slot JSON occupancy 規則：提供既有 `id` 並省略 `filled_by` 時，除非明確 `is_filled:false`，否則繼承該 slot 的現有身份；`is_filled` 也省略／null 時保留現有佔用狀態。明確 `filled_by:null` 仍使用原本 snapshot replacement 語意，不會被當成省略；明確 UUID 指派及 `is_filled:false` 清空也維持原有行為。新 slot 不繼承其他 slot 的身份。標準 Redis-only 隊伍的既有訪客身份旗標與顯示快照依 occupant UUID 保留；合法跨格移動或交換時跟隨身份，目的 slot 的需求／note／ID／order 不跟著來源搬移。只從權威舊 roster 中已佔用且 guest-marked 的身份繼承，不從 request、缺少 character 資料列或其他隊伍推定訪客；SQL character lookup 不覆寫該訪客快照。涉及繼承的 validation 會繞過可重建的 SQL cache，repository 再於 revision 檢查後依權威 roster 解讀原始輸入，避免舊 cache 製造重複成員。衝突分類只以 client `base` 判斷本次是否修改該格，不把 server 同期加入誤當 client edit。Quick settings 的獨立佔位／host 規則沒有變更。詳細取捨、相容邊界及待修限制見 [occupancy omission 決策](../party-replace-occupancy-review-2026-10-14.md) 與 [guest identity 決策](../party-replace-guest-identity-review-2026-10-14.md)。

SQL-backed 標準 PUT 的每個 retained slot ID 在完整快照中只能出現一次；在 SQL transaction 鎖定舊 roster、確認 ownership 並為新格產生獨立 ID 後，寫入前會再檢查這個條件。重複 ID（即使都為空格或內容相同）以既有 invalid-request HTTP400 回應，不能把同一格當成按順序執行的多個指令。多個未提供 ID 的新格仍各自產生 ID；此檢查不改變 Redis／quick 路徑。取捨與回歸證據見 [SQL slot-ID guard 決策](../party-replace-sql-slot-id-review-2026-10-14.md)。

SQL-backed 標準 PUT 在保留所有 occupied source slot ID、明確維持各 slot_order 並通過原有最終 roster 驗證時，既有 character 可跨格移動／交換，結果不受 request array 寫入順序影響。leader identity 必須仍在 roster，但不要求留在原格；這不是轉移隊長權限。存留角色的 ACCEPTED row（含原 target_slot_id／updated_at）、reservation 與原 history joined_at 保留；真正離隊仍走既有同 transaction cleanup。原 character-move 決策的範圍與驗證見 [SQL move 決策](../party-replace-sql-move-review-2026-10-14.md)；null+true placeholder 仍另案處理。


SQL-backed 標準 PUT 的有效最終 slot_order mapping（含保留格、合法新增／刪除空格及角色移動組合）不受 request array 寫入順序影響。正數明確 order 仍屬於該 slot；省略／非正數沿用原本 request-position fallback，不改接受範圍。通過既有 ID／occupancy guards 後、任何寫入前，依鎖定舊 roster 完整規劃 temporary orders；只暫移仍存留且舊 order 被另一最終 slot 需要的 blocker，包含空格。刪除未保留空格後、character identity staging 前，以 party／ID／舊 order 條件及單列 affected count 執行 order-only staging，再寫最終 slots。失敗與 roster/history/outbox 同 transaction rollback；只有最終排序資料才發布到 response/cache。重複最終 orders 維持原 SQL uniqueness 拒絕，不被重排或新接受；重複 ID 仍是寫入前400。ACCEPTED provenance／reservation／原 joined_at 不變，PENDING assignment 可依最終空格順序重算。詳見 [SQL order 決策](../party-replace-sql-order-review-2026-10-14.md)。

SQL-backed 標準 PUT 會依鎖定的舊 roster 與解析後的完整新 roster 計算真正離隊的 character；同一身份仍留在任一格時不算離隊。離隊角色在本隊的 ACCEPTED／PENDING 申請與符合 character + party 的活動 reservation，與 roster、history triggers、既有 `party.updated` outbox 一起 commit／rollback；REJECTED／CANCELLED、其他隊伍資料及仍存在的角色不受此 cleanup 影響。同一 actor 的其他 character 仍保留時，actor history 維持參與中。此保證限 SQL authority，不包含 Redis actor／guest reservation。詳見 [SQL departure 決策](../party-replace-sql-departure-review-2026-10-14.md)。

## 閒置警告與自動關閉（Worker）

```
1. 第一階段提醒（閒置 1 小時）：
   - status in (RECRUITING, ACTIVE)
   - immediate 隊伍：updated_at 超過 1 小時未更新
   - scheduled 隊伍：scheduled_at 與 updated_at 都超過 1 小時未更新
   - 排程每輪補掃 DB-backed immediate parties 與 Redis immediate index，
     避免舊資料或 Redis snapshot / index 缺失時漏掉未關閉隊伍
   → status = HIDDEN；last_idle_notified_at = now
   → 一般隊伍發送 party.idle_warning 給隊長、成員與隊伍房間；
     隊長個人通知查詢失敗時仍發送成員與隊伍房間通知並標記已提醒，避免同批資料每輪重複卡住
   → 快速隊伍只提醒建立者（QuickParticipant HOST）的 personal room，payload 帶 is_quick=true；
     找不到建立者 personal room（host 不存在或 token 無效）→ 不送提醒，以 MISSING_CREATOR 原因直接 CLOSED 並發送 party.expired

2. 確認仍活躍：
   - 任一現有成員 POST /parties/:id/liveness；快速隊伍建立者用 POST /parties/:id/quick-liveness
   - 閒置自動隱藏的 HIDDEN → 恢復 RECRUITING / ACTIVE；隊長手動隱藏的 HIDDEN → 維持 HIDDEN
   → 清除 last_idle_notified_at / last_idle_final_notified_at，重置 updated_at，重新計時

3. 最後提醒：
   - status = HIDDEN 且 last_idle_notified_at 超過 55 分鐘、last_idle_final_notified_at 未設定
   - 排程從 DB hidden scheduled/immediate rows 與 Redis immediate cache 補掃候選
   → 再送一次 party.idle_warning（payload.warning_stage="final"、close_in_minutes=5）
   → 記錄 last_idle_final_notified_at
   → 快速隊伍最後提醒仍只送建立者；此時建立者已找不到 → 直接 CLOSED

4. 最終關閉：
   - status = HIDDEN 且 last_idle_final_notified_at 超過 5 分鐘
   → status = CLOSED；發送 party.expired
```

**預設時間**：worker 每分鐘檢查；第一次提醒並自動隱藏 = 閒置 1 小時；最後提醒 = 閒置 1 小時 55 分；自動關閉 = 總閒置 2 小時。關閉時再次驗證當下狀態，過期的 worker selection 不可關掉剛完成 liveness 的隊伍。`POST /parties/:id/reopen` 只透過 UpdateParty 清除暫時隱藏旗標，不會復活 terminal 隊伍。

**閒置提醒按鈕的過期操作**（別人已先解散/離開/確認）視為 stale/no-op，不是使用者可見錯誤：
- 後端回 `PARTY_IDLE_ACTION_NOT_FOUND` / `PARTY_IDLE_ACTION_ALREADY_CLOSED` / `PARTY_IDLE_ACTION_NOT_PARTICIPANT`。
- 只有真實的「隊伍不存在 / 已關閉 / 呼叫者不再是成員」才回上述 code；repository/DB 讀取失敗仍視為 500。
- 前端收到這些 code 應靜默完成 UI 收尾；只有非 allowlist 的失敗才算真正異常。

## 訪客（未登入）互通（ADR-0015）

**適用範圍**：只有「一般即時公開隊伍」（`scheduled_at IS NULL`、`guild_id IS NULL`、`is_quick=false`）開放訪客參與；排程隊伍、公會隊伍不開放（訪客 session 24h TTL 與未來時間承諾矛盾；公會功能本就要求登入）。

**訪客身分**：以 `quick_guest_token` cookie（24h HttpOnly）識別，不建立 Postgres actor / character 帳號；訪客 runtime profile（暱稱、職業、等級）存在 Redis `quick:guest:{sha256(token)}` hash 與該隊伍的 Redis snapshot（`leader_guest_*`、`filled_by_is_guest`、`applicant_is_guest` / `guest_applicant` 欄位）。訪客識別 ID（guestID）由 token hash 決定性導出（`quickGuestIdentityID(tokenHash)`）。可見事件 payload 仍可能經 durable outbox 傳輸，不能將 Redis profile 儲存誤解為所有訪客相關事件都不經 SQL。

**索引與通知路由細節**：
- 訪客建隊時，`syncCharacterPartyRefs` 會把 guestID 收進 `character:member_party_refs:{guestID}`（供登入認領反查）；一般申請建立時，同一 Redis transaction 寫入 `party:apps:{partyID}`、application mapping、`actor:app_refs:{actorID/guestID}`，以及 `party:app_char_refs:{partyID}` / `character:app_party_refs:{applicantID}`。訪客的 applicantID 為 guestID，仍不需要 SQL character；登入認領沿用 `actor:app_refs`，不改為依賴 cosmetic discovery index。
- 訪客的個人通知走 `personalRoomID(&guestID)`——`actor:{guestID}` 房間格式與真實 actor 通知共用同一 room-id scheme，通知 hub 不需要另外辨識訪客。
- accept 訪客申請時，`loadApplicantProfile` 依 `applicant_is_guest` 從 `guest_applicant` 快照合成 profile（不查 `characters` 表），`assignFilledSlot` 設 `filled_by_is_guest=true`。
- `join_requires_approval=true` 的訪客申請只建立 PENDING、不取 Redis 訪客鎖（鎖只在 accept 時才需要）。
- 隊長端 `guest-*` 系列端點共用 actor 版本的核心變異邏輯（`reviewApplicationCore`、`KickSlotMember` 的 Redis 分支等），差異只在權限判定（`isGuestLeader` 比對 `party.LeaderGuestID`，`isActorLeader` 走 DB 驗證）。

**訪客可執行的操作**（皆有對應 `guest-*` 端點；已登入使用者呼叫同一端點會直接委派給一般流程）：
- 建立一般即時公開隊伍並自動擔任隊長。
- 申請/加入一般即時公開隊伍——雙向皆可：訪客可申請 actor 建立的隊伍，actor 也可申請訪客建立的隊伍。
- 隊長身分下的所有管理操作：審核/接受/拒絕申請、踢除成員、關團、閒置確認、修改安全欄位（`PATCH` / `PUT guest-settings`；不含排程與「新增非既有成員」以外的成員異動）。
- 在其參與的隊伍中收發聊天。

**訪客排他鎖**：訪客沒有 `characters` 資料列，無法使用 `activity_presence_locks`（`character_id` 有 FK 約束）。改用 Redis 鎖 `quick:guest:activity:{guestID}`（`SET NX`，TTL 2 小時，語意對應 `activity_presence_locks.expires_at` 預設值）：值為目前佔用的 party ID；鎖衝突時檢查所持有的隊伍是否仍開啟，已關閉/不存在則視為過期並接管。

**登入自動認領**：訪客登入（quick-login 或 Discord OAuth）成功後，前端呼叫 `POST /parties/guest-claim`（需登入態，伺服器端讀取 `quick_guest_token` cookie），把訪客名下的一般即時隊伍與 quick party 身分改寫為登入帳號：
- 訪客為隊長 → 通過 `activity_presence_locks` 檢查後，`leader_id` / `leader_user_id` 改為登入角色，清空 `leader_guest_*`。
- 訪客為一般成員 → 同上檢查後改寫該 slot；若角色不符 slot 的職業/等級限制，**不逐出**，只在回應中標記 `SLOT_REQUIREMENT_MISMATCH` 警告。
- 訪客有待審申請 → 直接改寫申請人身分，不需重新申請。
- 每個隊伍各自獨立判定（per-party best-effort）：單一隊伍認領失敗（`NO_CHARACTER` / `ACTIVITY_CONFLICT` / `PARTY_CLOSED` / `LOCK_BUSY` / `SAVE_FAILED`）不影響其他隊伍；整個操作冪等，可安全重試。`ACTIVITY_CONFLICT` 僅代表真正的活動衝突，加入活動鎖時的 DB／連線等非衝突錯誤會記錄並回報為 `SAVE_FAILED`。

**掃描與認領機制**：
- 無 `quick_guest_token` cookie 時直接回 `204`。
- 一般即時隊伍以既有索引反查：`character:member_party_refs:{guestID}`（隊長/成員）∪ `actor:app_refs:{guestID}`（待審申請，解析 `partyID:appID` 取 partyID），無訪客專屬索引。
- quick party 無反查索引可用（QuickParticipants / QuickApplications 從未寫入 `character:member_party_refs`），改為 `ZRANGE party:list:immediate` 取得所有開啟中的即時隊伍 ID、批次 MGET 後逐一比對 TokenHash。
- 認領隊長/成員時先 `lockQuickParty(partyID)`；持久化成功後，若 `quick:guest:activity:{guestID}` 鎖仍指向本隊伍才釋放。待審申請認領直接改寫申請人身分並把 `actor:app_refs` 從 guestID 搬到登入者 actorID（pending 申請本就未持鎖）。
- quick party 認領改寫 QuickParticipants / QuickApplications 的 TokenHash 為 `actor:{actorID}`；若登入者已以自己身分存在於同一 party，去重時保留登入者身分、捨棄訪客重複項目。
- **冪等原理**：已認領的隊伍其 Redis 反查索引 / TokenHash 不再指向該訪客身分，重複呼叫掃描不到，安全重試。
- 回傳 `{ claimed[], skipped[], warnings[] }`。存在 `LOCK_BUSY` / `SAVE_FAILED` / `ACTIVITY_CONFLICT` / `NO_CHARACTER` 可重試結果時保留 guest cookie；只有無可重試結果的 terminal claim 才先撤銷 Redis guest session，再清除 cookie。Discovery 失敗回錯誤，不能偽裝成沒有可認領隊伍。
- 成功改寫隊伍增加 `revision`。Cookie 設定 / 清除回應帶 `X-Oneshort-Guest-Session: changed`（不含 token）；客戶端需重連 WS，且不可用舊 claim 回應清掉請求期間新建立的 guest session。
- Guest 驗證只讀既有 hash 與正 TTL，不續租、不復活已撤銷 / 過期 token；再建立 profile 時會發新 token。

## 列表與搜尋

- `GET /api/v2/parties` 的一般 `status=RECRUITING` / `ACTIVE` 比對在 Redis 與 SQL 均忽略大小寫及前後空白，結果與 canonical 大寫相同。既有 CLOSED／HIDDEN 等分支、未帶 status、公開 scope、排序及分頁不變。未知或只有空白的非空 status 保留既有 sanitized `500 / PARTY_LIST_FAILED`，不是新增的 400 驗證政策。原始 status spelling 仍參與既有快取簽名，沒有共用 cache key 或 DTO 變更；詳見 [狀態比對決策](../party-list-status-review-2026-10-14.md)。

- `ListParties` 在 `type` / `quick` 參數皆未帶入時回傳所有房間類型（`repository_party_read.go`）。
- 客戶端需要跨類型房間名稱搜尋時，可不帶 `type` / `quick` 呼叫 `GET /api/v2/parties`；不要用單一類型 tab 的過濾條件限制全域搜尋。
- **`time_scope=NOW`** 只回傳真正仍在進行中的活動：immediate 隊伍為 `scheduled_at IS NULL` 且未關閉；指定時間隊伍為 `scheduled_at <= NOW()` 且 `active_until > NOW()`。公開搜尋不可混入 `HIDDEN` / `CLOSED` / `DISBANDED` 的非公開或唯讀快照，也不以前端 `updated_at` 1 小時過濾。
- `include_closed=true`（我的隊伍）回傳 `RECRUITING` / `ACTIVE` / `HIDDEN` 與最近 72 小時內的 `CLOSED` / `DISBANDED`；immediate `CLOSED` 快照從 `party:list:immediate:closed` 讀取，不留在公開搜尋索引。
- `target_name` 篩選永遠對解析後的**顯示名稱**比對，不直接比對 DB 內儲存的參照 ID；清單與詳情回應中的 `target_name` 也一律是顯示名稱。
- 清單與詳情會依 viewer 管理權遮蔽 `join_password`；公開清單排除 GUILD scope（含快取命中），不能把缺失 / 矛盾的 guild metadata 當成公開隊伍。
- Repository `ListParties` 入口一律設定 Primary Read，涵蓋 DB-backed scheduled／hidden／closed 隊伍及其後續 SQL 讀取，避免 replica lag 讓剛建立／更新的隊伍在「尋找隊伍／我的隊伍」看不到。這個既有政策不依賴 force-primary marker 是否存在；已命中的版本化清單快取仍直接回傳。移除重複 marker GET 的取捨與驗證範圍見 [primary-read 決策](../party-list-primary-read-review-2026-10-15.md)。

### 版本化清單快取

- 清單查詢以 viewer user ID ＋ filter 的 SHA-256 簽名（`buildPartyListCacheSignature`）與當前版本號（Redis `party:list:v1:version`）組成 key `party:list:v1:data:{version}:{signature}`；命中回傳，未命中查詢後寫入。`partyListCacheTTL` 依序使用：leader／participant 8 秒、target_name 12 秒、job_class／min_level 20 秒、type／status 30 秒，其餘 45 秒；不是分鐘級 TTL。
- 任何會影響清單的寫入操作（建立/更新/申請/審核/踢人/liveness 等）都必須 `bumpListCacheVersion`；既有寫入協定仍寫入 `party:list:v1:force-primary`（5 秒），保留各 wrapper 的 best-effort／錯誤處理。現行 `ListParties` 已無條件使用 primary，不再為重設相同 context flag 讀取該 marker；marker writers 與其他快取政策不變。
- 服務內 usecase 與 repository lifecycle 的版本遞增共用單一 key 原子操作：版本 key 不存在時直接建立 2，超過讀取端既有的 effective 1；既有 key 仍由 Redis 原生 INCR 遞增一次。這涵蓋「先快取空清單、再首次建立隊伍」的順序，不重寫舊 payload／TTL，不改 raw filter signature、redaction 或各呼叫端既有 best-effort／force-primary 錯誤處理。手動 seed/clear 工具、既有快取的追溯清除、混合版本部署與 cache-loss recovery 不在此保證內；詳見 [初次快取失效決策](../party-list-cache-bootstrap-review-2026-10-14.md)。
- 詳情快取需一併保存 `last_idle_notified_at` / `last_idle_final_notified_at`，否則 `POST /parties/:id/liveness` 無法判斷 cached `HIDDEN` 隊伍是否屬於「閒置自動隱藏」。
- `current_members` 會依所有已填／手動已填席位重新校正；若 DB 計數落後，會背景自我修正。

### Redis 立即隊伍快取不變量

公開 immediate runtime（建立時 `scheduled_at IS NULL` 且無 guild_id）以 Redis 為權威（`party:data:*`）。Guild 隊伍始終 DB-backed；既有 durable 隊伍改成「現在」仍維持 DB-backed。儲存分類獨立於 `scheduled_at`，不能只看該欄位判斷。公開 Redis-only 隊伍不可改為排程隊伍，PATCH / replace 會拒絕，應另建預約隊伍。

必須維持以下不變量：

- immediate 索引拆兩份：`party:list:immediate`（仍可搜尋）與 `party:list:immediate:closed`（最近 72 小時唯讀已關閉快照）；讀取 / worker 修補只套用到仍為目前版本的 snapshot。Legacy envelope 的 compare-and-set 升級保留 TTL；後續 metadata refresh 對開啟隊伍沿用既有 sliding TTL，對已關閉隊伍保留剩餘 TTL，不可復活已關閉隊伍或延長 closed retention。Legacy list fallback 不再回存讀取時的整隊 snapshot，改在 WATCH 內重讀最新狀態修補索引與成員 refs；並行 join / close / delete 的結果仍為權威，清單回應本身不承諾線性一致。正常熱路徑透過索引批次讀取，避免每輪掃描全 keyspace。
- 申請寫入 `party:apps:*`、`application:party:*`、`actor:app_refs:*`，且 `party:data:*` 與 application list 都必須維持 TTL：建立 application 時同步刷新 `party:data:*` TTL；append / accept / reject / cancel / editor 續租 list 時，完整保留 rows 的 mapping 與 actor refs 也必須涵蓋該 lifetime。共享 actor set 與 mapping 的較長或 persistent lifetime 不可縮短；一般 list 預設仍為 24h。正常 replacement 在 WATCH 內比對 caller 原始 list bytes/order，過期或被改寫即失敗，不回灌 stale rows。claim 與 acceptance compensation 沿用同一 lookup retention 邊界，完整取捨及未執行的測試見 [lookup retention 決策](../application-lookup-retention-review-2026-10-06.md)。
- 一般申請 append 在 WATCH 保護下讀目前 list 與 party applicant set，連同 mapping、actor refs 和雙向 applicant refs 一起寫入；續租 list 時同步續租所有保留 applicant 的 score。失敗補償只 LREM 原始 owned payload，保留其他 rows/order 與剩餘 TTL；owned row 改變、重複或 JSON 無法確認時回報 cleanup conflict，不盲刪 metadata。Redis EXEC 的 command error 不會撤銷其他 commands，補償失敗會與原錯誤一起回報。member/application 共用 reverse-key expiry 以 Redis 7 NX/GT 保留較長的既有 finite lifetime，不能被較短隊伍縮短。這不是 SQL/Redis 原子交易或既有缺失索引回補；詳見 [pending profile 決策](../pending-application-profile-review-2026-10-06.md)。
- cancel、delete party、idle auto-expire 會同步刪除對應 `application:party:*`，並從 `actor:app_refs:*` 移除 `partyID:applicationID`。
- 快取 slot 必須保留 `filled_by_user_id`，否則踢人流程無法找出被踢者的 `actor:{id}` 房間送出 `party.member_kicked`。
- 閒置檢查 worker 透過 immediate index 批次讀取 `party:data:*`，避免每輪全 keyspace `SCAN`。

## SQL 交易鎖順序與死鎖處理

PostgreSQL 在兩個交易互等列鎖時會中止其中一個（SQLSTATE `40P01` deadlock_detected），使用者端表現為 500。所有碰到隊伍資料的 SQL 交易（含 guild／admin／activity 模組）因此遵守單一全域鎖順序；跨模組權威說明在 `pkg/database/lock_order.go` 的文件註解（含 `database.LockPartiesByID`），`internal/party/repository_lock_order.go` 保留 party 內部細節，本節與兩者同步：

0. `guilds`：公會列（`FOR NO KEY UPDATE`）。
1. `guild_members`：成員列，依 `user_id` 升序；持有者一律已先持有公會列，公會列即「每公會互斥鎖」。
2. `parties`：被修改的隊伍列。同一交易要鎖多個隊伍時依 `id` 升序、**同一個語句**鎖定（`SELECT id ... ORDER BY id FOR UPDATE`，或 `database.LockPartiesByID`）。
3. `party_slots`：該隊所有席位（整隊鎖定時 `ORDER BY slot_order`）。
4. `party_applications`：該隊的申請（鎖多列時 `ORDER BY created_at, id`）。
5. `characters`：`FOR SHARE` / `FOR NO KEY UPDATE` 的角色資料鎖。
6. `activity_presence_locks`、`outbox_events`、`party_participation_history` 等 leaf 表。

無循環論證：

- `parties` 列是「每隊互斥鎖」。除單列例外外，沒有交易會在未持有隊伍 P 的列鎖時寫入或鎖定 P 的 slot／application；而多隊伍一律依 id 升序在單一語句鎖定，所以等待隊伍 Q 的交易只會持有 id 比 Q 小的隊伍，第 2 層不會形成循環。同一隊內第 3、4 層的相對順序不影響結果，因為隊伍列已把任何可能同時碰兩者的交易序列化。
- 會碰到**其他隊伍**資料的流程（公會解散關閉所有公會隊伍、`AcceptApplication` 與 `activity.CancelPendingRequests` 自動取消同一 applicant 在別隊的申請、公會成員離開／被踢時清除各招募中公會隊伍的席位）都先以無鎖讀取算出受影響的隊伍集合，在單一 `ORDER BY id` 語句鎖定整個集合，之後只寫入集合內隊伍的列。被接受的隊伍 id 不是最小者也沒問題，因為它與其他隊伍在同一個語句內依 id 排序鎖定，而不是「先鎖自己、再鎖別人」。無鎖讀取之後才出現的申請／席位不在集合內，這次不會被碰（自動取消由 usecase 的 post-commit `CancelPendingRequests` 補上）。
- 公會層（0、1）永遠在隊伍層之前取得；隊伍交易不會等待 `guilds`／`guild_members` 的鎖。唯一在隊伍鎖之後寫 `guild_members` 的是公會成員離開（清除席位後晉升下一任會長），它安全是因為所有成員列的鎖定者都已先持有公會列，而本交易已擁有公會列。
- 單列例外：`RejectApplication`／`CancelApplication` 只鎖單一 application 列且持鎖期間不再等待其他鎖；新建的列（INSERT party／slot／application）在 commit 前不會被別人等待，不會形成循環。
- 規則：呼叫端沒有 party id 時先無鎖讀出 party id 再鎖隊伍（`lockPartiesForAcceptTx`）；不要對 `party_slots`／`party_applications` JOIN `parties` 使用不帶 `OF` 的 `FOR UPDATE`，也不要用 `UPDATE ... WHERE guild_id = ...` 這類由掃描順序決定鎖順序的多列更新（先鎖隊伍再更新）；錯誤優先順序維持原樣（例如先回 slot 不存在，再回 `ErrPartyClosed`）。

| 交易 | 取得列鎖的順序 |
|---|---|
| `CreateApplication` | parties → party_slots（`FOR UPDATE`）→ INSERT party_applications |
| `AcceptApplication` | parties（先無鎖解析被接受申請所屬隊伍與同 applicant 其他 PENDING 申請所屬隊伍，整組依 id 升序一次鎖定）→ party_applications → characters（`FOR SHARE`）→ party_slots → UPDATE parties → UPDATE 自動取消的其他申請（僅限已鎖定的隊伍）→ UPDATE 同隊競爭申請 |
| `activity.CancelPendingRequests` | parties（無鎖算出受影響隊伍後依 id 升序一次鎖定）→ party_applications（僅限已鎖定的隊伍） |
| `AddSlot` | parties → INSERT party_slots → UPDATE parties |
| `UpdateSlot` | parties → party_slots（JOIN）→ UPDATE party_applications → UPDATE parties |
| `DeleteSlot` | parties → party_slots → DELETE party_slots → UPDATE parties |
| `KickSlotMember` | parties → party_slots → UPDATE party_slots → UPDATE parties → DELETE party_applications |
| `UpdateParty`（含 `recruit_until`） | parties |
| `ReplaceParty` | parties → party_slots → party_applications（pending）→ activity_presence_locks |
| `DeleteParty` | parties → UPDATE party_applications → DELETE activity_presence_locks |
| `ExpireParties`（worker） | parties（`ORDER BY id`，一次鎖整批）→ UPDATE party_applications → DELETE activity_presence_locks |
| `guild.RemoveMember`／`RemoveMemberAuthorized`（離會、踢人） | guilds → guild_members → parties（該成員仍占席的招募中公會隊伍，`ORDER BY id`）→ party_slots（僅限已鎖定的隊伍）→ UPDATE parties → guild_members（晉升下一任會長）→ outbox |
| `guild.DisbandGuild`／`admin.ForceDisbandGuild` | guilds → guild_members → parties（`visibility = GUILD` 且未關閉者，`ORDER BY id`）→ UPDATE parties（僅限已鎖定的列）|
| `guild` 生成隊伍過期（`expirePastGeneratedPartiesTx`、`ExpirePastGeneratedParties`） | guilds（交易內版本由呼叫端持有）→ parties（`ORDER BY id`）→ UPDATE parties（僅限已鎖定的列） |
| `RejectApplication`／`CancelApplication` | 只鎖單一 application 列，持鎖期間不再等待其他鎖，不受順序約束 |

已修正的違反點：`KickSlotMember`、`DeleteSlot`（原為 slot → party）、`UpdateSlot`（JOIN 鎖順序不定）、`AcceptApplication`（原為 application → party，會與 Kick／Apply 互鎖；其 AUTO_CANCEL 原本在未持有他隊鎖時更新他隊申請，兩個同時被接受的申請可能跨隊循環等待）、`ExpireParties`（批次 UPDATE 的鎖順序不定）、`activity.CancelPendingRequests`（同上的跨隊申請更新）、`guild` 成員離開／被踢（原為單一 `FOR UPDATE OF ps, p`，slot／party 鎖順序由 planner 決定且未排序）、`guild` 解散與生成隊伍過期、`admin.ForceDisbandGuild`（原為無排序的 `UPDATE parties WHERE guild_id = ...`，且未先鎖公會列）。方法對外行為、成功路徑與錯誤對應不變。

**仍然存在的限制**：(1) 無鎖讀取與鎖定之間才出現的資料不會被這次交易處理（見上，自動取消由 post-commit 補上；成員離開時若同時有一筆已 commit 的接受把他放進尚未鎖定的公會隊伍，該席位不會被這次離開清掉，與先前單一語句快照的行為同級）；(2) `guild.ReviewJoinRequest` 先鎖加入申請列再鎖公會列，與其他 guild 交易（公會列優先）順序不同，但不涉及隊伍資料，未在本次範圍；(3) 刪除 `characters`／`actors` 時的 FK 檢查或連帶動作會鎖到 `party_slots`／`party_applications` 列，這條路徑（目前僅 seed／測試清理使用）沒有納入此順序。

### 死鎖重試（`WithTxRetry`）

`database.DB.WithTx` 不重試。`WithTxRetry(ctx, fn, opts...)` 是 opt-in：遇到 `40P01`／`40001` 時在新交易中重跑 callback，預設最多 3 次（上限 10）、20ms 起指數退避（上限 250ms，區間內隨機抖動）、context 取消即停止，用盡時原樣回傳最後一個錯誤。只有 callback 可安全重跑時才能使用（交易內無 Redis 寫入或其他非 DB 副作用；捕獲的外部變數在重試時會被完整覆寫）。目前使用於 `CreateApplication`、`AcceptApplication`、`AddSlot`、`UpdateSlot`、`DeleteSlot`、`KickSlotMember`，以及跨模組的 `activity.CancelPendingRequests`、`guild.RemoveMember`／`RemoveMemberAuthorized`、`guild.DisbandGuild`、`guild.ExpirePastGeneratedParties`、`admin.ForceDisbandGuild`（各 callback 都只經由 tx 讀寫資料庫、事件走 outbox、Redis 失效在交易外，且在 callback 開頭重置捕獲的變數）。`guild` 的配對 run 交易（`GenerateMatchRun`、`PersistGeneratedMatchRun`）雖呼叫了已改為先鎖隊伍的 `expirePastGeneratedPartiesTx`，但整體 callback 較大且未逐項審視，維持 `WithTx`。`SyncCharacterData`（交易內寫 Redis）與 `UpdateParty`（捕獲並設定 `updatedRedisOnly`）等不安全，維持 `WithTx`。重試是第二道防線，不能取代上述鎖順序。

## Durable 歷史與事件一致性

- `GET /api/v2/actors/me/party-history?limit=20&offset=0` 回傳 `data` / `total`，預設 20、最多 100；依 `joined_at DESC, party_id DESC` 穩定排序，空頁仍回正確 total。
- Migration `0048` 的 actor / party participation ledger 保留最近 30 天內仍有參與的隊伍；同 actor 多角色合為一筆，leader 優先。離隊 / 被踢保留已結束紀錄，後續別人的活動不延長已離隊 actor 的查詢窗口。
- 歷史不依賴仍為 ACCEPTED 的 application 或 72 小時 Redis detail cache；application / character / party 刪除或 Redis loss 後仍可查，actor 刪除才移除其歷史。只存摘要，不存 guest token / join password，也不能由 ledger 還原完整 live roster。
- DB party / slot triggers 記錄 durable 參與；production `SaveImmediateParty` 先寫 Redis snapshot，再以同一個 SQL transaction 提交 actor history 與 semantic snapshot-delta outbox events。SQL 失敗補償恢復前一個 Redis snapshot並回錯；同 snapshot / event / room 的 event ID 固定，重試具冪等性。Production 已抑制舊 usecase best-effort emitter。
- DB-backed slot mutation 的 `party.updated` 與 mutation 在同一 transaction。Immediate application / slot / editor / close 共用鎖，application 建立在取鎖後重讀 roster，避免 lost update。
- Immediate application 的既有 list 讀取 / decode、Redis list/ref batch 寫入均需成功才繼續；任一步、party refresh 或 outbox 失敗都回錯並以有界 cleanup 移除本次新增的 application/ref。Redis pipeline 不提供執行錯誤回滾或跨 SQL 原子性；cleanup 失敗一併回報，不能回 201 偽裝持久化成功。
- Close 先讀權威 snapshot，再清除 actor locks、pending application references、招募 expiry index；guest lock 只有仍指向本隊伍才釋放；發送 lifecycle / personal events 並保留終止歷史與短期 detail snapshot。
- Redis 與 PostgreSQL 無原子跨 store commit；已處理回報的 SQL 失敗，但 process crash 仍有恢復窗口。Standard immediate create 保留 outbox-first / bounded retry 流程，最終 Redis 寫入失敗時可能已有 durable event。Outbox relay 只能重試已插入的 event，不能挽救從未 enqueue 的訊息。
- 歷史 snapshot 以每隊版本 timestamp 序列化，拒絕舊 whole-party actor set 覆寫新資料；actor merge 在同一 DB transaction 合併 ledger。30 天是查詢窗口，並非自動刪除 ledger / ordering markers 的 retention job。
- 角色顯示的 read enrichment 不回寫舊整隊 snapshot；projector 在共用鎖下重讀 immediate state，durable cache 則失效後由 SQL 重建。Legacy cache metadata upgrade 用 compare-and-set 保留 TTL，授權不靠 replica 延遲資料。

無法重建部署前已永久刪除的歷史 Redis snapshot / application；live Redis 資料在讀取升級或變異時補寫可恢復歷史。詳細證據與限制見 [party-lifecycle.md](../party-lifecycle.md) 及 [event_contract.md](../event_contract.md)。

## 聊天

`GET /api/v2/parties/:id/chat?limit=...`（預設 / 最大最近 100 筆，最久保留 24 小時）；`POST /api/v2/parties/:id/chat`（成員透過 HTTP 寫入聊天，回傳已存入有界 Redis 歷史的訊息並發布即時事件）。

## 已移除與保留

- `raid` 模組已於 quick-login parity phase4 從前後端與文件移除；`raid_boss_options` 仍保留，僅作為 `BOSS` / `GROUP` 隊伍的目標選項資料來源。
- 舊 guest token 認證 / request context 已退場；現行的未登入訪客互通（`quick_guest_token`，ADR-0015）為正式功能，見上方「訪客互通」。
- `guild` 模組已重新導入為現行功能（公會限定隊伍規則見 [guild.md](guild.md)），公開隊伍的建立不需公會資格。

- Blocklist / ready-check handler 雖有實作，未掛載為現行 API；不能依舊草案或測試輔助函式推論端點已提供。
