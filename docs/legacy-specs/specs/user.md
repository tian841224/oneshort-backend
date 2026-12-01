# User 模組規格書

更新：2026-10-04；依 `internal/user/` 與角色投影實作校正。request/response 詳見 [swagger.yaml](../swagger.yaml)，若覆蓋或註解有差異，以 Handler/DTO 為準。

**路徑**：`internal/user/`
**功能**：使用者遊戲角色（Character）的 CRUD 與職業查表

完整 endpoint 清單見 [features.md](../features.md#4-user)。

---

## 領域實體

### Character（遊戲角色）

```go
type Character struct {
    ID            uuid.UUID
    ActorID       uuid.UUID         // 所屬 actor（非 UserID；沿用 phase2 actor 模型）
    GameName      string            // 遊戲內顯示名稱
    CharacterCode string            // 角色識別碼（系統唯一）
    JobClass      jobclass.JobClass // 職業 ID，型別為 int16 別名，JSON 序列化為純數字
    Level         int16             // 角色等級
    IsActive      bool              // 是否啟用（軟刪除用；停用即代表已刪除）
    IsPrimary     bool              // 是否為目前登入 session 使用的主要角色
    CreatedAt     time.Time
    UpdatedAt     time.Time
}
```

> 沒有 `DeletedAt` 欄位——本模組的軟刪除是把 `is_active` 設為 `false`，不是額外的刪除時間戳記。

### JobClassInfo（職業，`GET /api/v2/job-classes` 回應項目）

```go
type JobClassInfo struct {
    ID   jobclass.JobClass // 職業 ID（int16），對應 job_classes 參考表
    Name string             // 職業名稱（繁體中文）
}
```

`jobclass.JobClass` 是 `int16` 的型別別名（`pkg/jobclass`），不是字串 enum；沒有自訂 JSON marshaling，序列化後就是純數字（如 `113`），前端不會收到 `"WARRIOR"` 這種字串代碼。所有已知職業 ID 與名稱定義在 `pkg/jobclass.Names`（如 `100`＝劍士、`113`＝黑騎士、`202`＝祭司）。

---

## 商業邏輯（UseCase）

### CreateCharacter

```
1. 以 jobclass.Valid(input.JobClass) 驗證 job_class 是否為已知職業 ID
2. 寫入資料庫（actor_id = 當前登入 actor，新建角色一律 is_primary = FALSE）
3. 回傳建立的角色
```

`level` 範圍為 1～200（API binding tag ＋ DB CHECK 雙重把關），見 [field-ranges.md](field-ranges.md)。

### ListCharacters

```
查詢當前 actor 的所有角色：
  WHERE actor_id = $1
  ORDER BY created_at ASC
```

不過濾 `is_active`——停用（軟刪除）的角色仍會出現在列表中，由前端依 `is_active` 決定顯示方式。查詢使用 primary，避免登入／新增角色後立即查詢遇到 replica lag。

### UpdateCharacter

```
0. 若 input.job_class 有帶值，先以 `jobclass.Valid` 驗證，不合法回 ErrInvalidJobClass（400 invalid_job_class，與 CreateCharacter 一致；DB 外鍵 23503 的違規亦映射為同一錯誤）
1. 查詢角色（確認存在；查無列 → ErrCharacterNotFound）
2. 驗證 char.ActorID == 當前 actor ID（防止越權操作；不符 → ErrCharacterNotOwned）
3. 更新欄位（game_name, character_code, job_class, level, is_active，皆為 partial update）
4. 若這是 actor 目前的主要角色（is_primary = TRUE），且本次要把 is_active 改成 FALSE，
   且 actor 尚有其他 is_active = TRUE 的角色 → 拒絕（回 ErrCharacterIsPrimary，須先切換主要角色）
5. 同一 transaction 寫入 internal character.updated outbox，enqueue 失敗則 rollback
6. commit 後額外 best-effort 觸發 CharacterDataSyncer；其失敗只記警告，由持久 outbox 保留後台重試路徑
```

角色所有權鎖與「是否還有其他 active 角色」的檢查在同一個 DB transaction、同一個 UPDATE 陳述式的 WHERE 子句中原子完成（先 `SELECT ... FOR UPDATE` 鎖住該 actor 名下所有角色列，避免同一 actor 的兄弟角色並發變更讓 guard 讀到互不一致的狀態）。

### 角色資料同步（CharacterDataSyncer）

`UpdateCharacter` / `UpdateCurrentCharacter` 在角色更新 transaction 內寫入 internal `character.updated` outbox。Split 與 embedded relay 都注入 source-aware CharacterUpdateProcessor；gateway 不執行角色投影。先以獨立 SQL transaction 保存 retry targets；每次執行／重試再以 `FOR NO KEY UPDATE` 鎖定並讀 primary 的目前 profile，不把舊事件 payload 回灌成最新資料，再刷新：

- `party:data:*` 的隊長 / 成員 slot 快照
- `party:apps:*` 的 `application.character`
- `chat:party:*` 的 sender snapshot
- `notifications.content` 內的角色顯示欄位

並以 source/effect/destination 衍生的固定 outbox IDs，對受影響的個人房間與隊伍房間補發 refresh 事件。SQL notification patch、衍生事件與 source receipt 同 transaction；延遲 notification insert 以排序後的 `FOR SHARE` 鎖讀目前 profile，避免 rename 完成後插入舊快照。角色名稱、職業、等級、角色代碼更新後，相關隊伍詳情、申請、聊天室歷史、通知的顯示欄位由投影逐步更新；這不是同步完成的強一致性保證，也不是永久保留「發送當下的角色快照」（大廳聊天訪客訊息為例外，見 [notify.md](notify.md)）。

Redis-only party 的投影會取得與 accept/kick/close 相同的 mutation lock，再重載目前 snapshot，只 patch profile；不能以早先讀到的 roster 覆寫成員／申請的新狀態。DB-backed party 則在 durable retry plan 提交後失效可重建的快取投影，避免 stale roster 回寫。HTTP best-effort 路徑不再提前破壞 SQL-backed cache discovery；runtime cosmetic patch 仍使用相同角色鎖。Chat sender 更新使用原子欄位修補，保留並發新訊息；read-time enrichment 不得把整份舊 party snapshot 寫回。處理失敗保留 SQL outbox 未完成，不能先提交 receipt 或發布；Redis 部分進度不能被 SQL rollback 撤銷，重試必須安全收斂，見 [事件契約](../event_contract.md)。

投影只修补 reverse index 已發現且原子操作當下仍存在的 party chat entries。Best-effort index 原本已遺失的歷史、以及 sender 在 rename 前已載入卻於投影後才 append 的訊息，不承諾本次修復會補回；缺失／到期 runtime 不復活，TTL 不延長。

一般 Redis-only 申請在建立時即同步維護 party↔applicant reverse indexes；後續角色更新才能發現剛建立且仍存在的 PENDING application。申請 append 續租整份 list 時，也續租所有保留 applicant 的 discovery score；補償只移除自己未被改動的申請，以當下剩餘 TTL 重建 references。這不回補先前已完成但漏列 target 的 journal，也不保證 profile source 早於 Apply 可見時的排序。Guest snapshot 不因此變成 SQL character。修正與尚未執行的驗證範圍見 [pending profile 決策](../pending-application-profile-review-2026-10-06.md)。

### DeleteCharacter（軟刪除）

```
1. 查詢角色（確認存在；查無列 → ErrCharacterNotFound）
2. 驗證 char.ActorID == 當前 actor ID（不符 → ErrCharacterNotOwned）
3. 設定 is_active = FALSE（不寫入 deleted_at，該欄位不存在）
4. 同樣受「主要角色且仍有其他 active 角色」guard 保護（見 UpdateCharacter 第 4 點）；
   沒有其他 active 角色時，現行 SQL 允許停用／刪除該主要角色
5. 不實際刪除資料庫記錄（保留歷史）
```

### ListJobClasses

```
從 job_classes 參考表讀取全部職業，依 id 升冪排序回傳（公開端點，無需登入）。
```

---

## 安全設計

- 所有 CRUD 操作前**必須**驗證 `character.ActorID == 請求 actor ID`
- 防止 actor 操作他人角色（水平越權）
- `PATCH/DELETE /characters/:id` 對「角色不存在」與「角色存在但不屬於呼叫者」一律回**同一個** `404 character_not_found`（相同狀態碼、code、訊息），避免以回應差異探測他人角色 ID 是否存在；兩者在 server 端仍是不同 sentinel，所有權拒絕會記 Warn log
- 刪除使用軟刪除（`is_active = false`），保留完整審計記錄，不使用 `deleted_at`
- Update / Delete 對「主要角色」的保護（見上方 UseCase 說明）以單一原子 SQL 陳述式完成，避免並發競態繞過

---

## 錯誤碼

| HTTP 狀態 | 代碼 | 場景 |
|----------|------|------|
| 400 | `invalid_job_class` | 無效的 job_class ID（`CreateCharacter`、`PATCH /characters/:id`）|
| 404 | `character_not_found` | `PATCH/DELETE /characters/:id`：角色不存在，**或**存在但不屬於呼叫者（兩者刻意不區分；原 403 `character_not_owned` 不再由這兩個端點回傳）|
| 409 | `character_code_taken` | 新增／更新角色時角色代碼已被使用 |
| 409 | `character_is_primary` | 嘗試停用/刪除目前的主要角色，且仍有其他 active 角色；須先切換主要角色 |
| 500 | `user_internal_error` | 其他未被 Handler 映射的錯誤（Handler 會寫 error log） |

---

## 附錄：OCR 截圖輔助（`internal/ocr/`，獨立小模組）

- 目的：使用者上傳遊戲截圖，後端 OCR 掃描識別截圖中的成員（名稱／職業／等級）、BOSS 與頻道資訊，回傳前端協助填寫角色與隊伍資訊。
- 路由註冊於 protected group（端點見 [features.md](../features.md#7-ocr)），`/api/v2/ocr/parse-screenshot` 有獨立的上傳 body size limit。
- 目前 server 仍使用 `ocr.NewDummyScanner()`，其實作已改為回 `503 OCR_SCANNER_UNAVAILABLE`，不產生固定假辨識結果；真實 OCR scanner 尚未接上。Presign 需有效 storage 設定且不代表 OCR 可用，見 [資料流](../data_flow.md)。
