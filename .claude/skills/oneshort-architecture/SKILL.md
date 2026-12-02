---
name: oneshort-architecture
description: OneShort Server（新後端）的架構與程式框架規範。在本 repo 實作、修改、審查或規劃任何後端程式碼之前都必須載入：新增或修改 API、資料表、SQL 查詢、用例、權限、即時事件、通知、聊天、排程工作、跨模組呼叫，或判斷「這段程式碼該放哪裡」時使用。提供放置位置決策、各類任務的固定步驟、禁止事項與審查清單。
---

# OneShort Server 架構規範（開發前必讀）

本 skill 是 `AGENTS.md` 的操作版。規則細節在 `docs/framework/` 與 `docs/design/`；這裡告訴你**每種任務該怎麼做、放哪裡、檢查什麼**。

## 0. 開工前

1. 照 `AGENTS.md` §2 的工作階段流程：roadmap → progress log 最後 3 筆 → 確認該階段的待確認問題已決定。
2. 讀 `AGENTS.md` 的鐵則（15 條）、`docs/framework/13-conventions.md`（細部慣例）。
3. 在 `docs/framework/14-reference-index.md` 找最接近的參照檔案，**照它的結構與寫法做**。
4. 確認業務行為：對應模組 `docs/design/0X-*.md` 末尾的「附錄：業務規則」 → `docs/design/08-intentional-changes-and-migration.md`（刻意變更清單）→ 同一份 design 文件的本文。三者都沒寫到的行為，**先問使用者**，不要自己發明。
5. 查 `docs/adr/` 是否有相關決策。

## 1. 這段程式碼放哪裡？

依序問自己：

| 問題 | 是 → 放在 |
|---|---|
| 是業務規則、不變量、狀態轉移、權限判斷嗎？ | `internal/<模組>/domain/`（純函式／聚合方法／`policy.go`） |
| 是「載入 → 授權 → 呼叫 domain → 存 → 發事件」的流程嗎？ | `internal/<模組>/app/<用例>.go` |
| 是 SQL 或資料列與 domain 物件的轉換嗎？ | `db/queries/<模組>/*.sql` + `internal/<模組>/store/` |
| 是 app 需要的資料存取介面、讀取模型或查詢條件型別嗎？ | `internal/<模組>/app/ports/` |
| 是 HTTP 路由、請求綁定與驗證、請求／回應型別轉換嗎？ | `internal/<模組>/httpapi/`（Gin handler + `Routes()`） |
| 是即時事件 payload 型別嗎？ | `internal/events/`（登記 `events.All`） |
| 是定時執行的工作嗎？ | `internal/<模組>/jobs/`（`jobs.All(svc)` 回傳清單），本體呼叫 app 方法；`module.Jobs()` 只轉呼叫 |
| 是 platform 元件需要的業務能力嗎（解析 session、房間授權、在線租約）？ | 介面定義在 `internal/platform/…`，由模組實作、組裝根注入；platform 絕不 import 模組 |
| 是其他模組要呼叫的能力嗎？ | 介面與 DTO 放 `internal/<模組>/api.go`，實作在 `internal/<模組>/module/` 委派給 app |
| 是跨模組共用、穩定、無 I/O 的值型別嗎（職業、等級、遊戲週期）？ | `internal/kernel/` |
| 是沒有業務知識的技術元件嗎？ | `internal/platform/` |
| 是跨模組組裝或啟動流程嗎？ | `internal/app/`（組裝根） |
| 是「因隊伍種類而不同」的規則嗎？ | **只能**放 `internal/party/domain/policy.go` 的 `PartyPolicy` |

不確定屬於哪個模組時，以「誰擁有這份資料（哪個 schema）」決定。

## 2. 任務的固定步驟

### 2.1 新增或修改 API

1. 改 `api/openapi.yaml`（或 `api/paths/<模組>.yaml`），這是給前端的文件：`operationId` 與用例同名、`tags`、`x-access`、必要時 `x-rate-limit`、成功回應、`default: Problem`、新錯誤碼加進 `ErrorCode`。
2. app 用例（新檔案）。
3. httpapi：手寫 Gin handler（`func(c *gin.Context) error`）與 request／response struct；用 `httpx.BindURI`／`BindQuery`／`BindJSON` 綁定，規則寫在 `binding` tag（與文件的長度、範圍一致）；PATCH 三態欄位用 `opt.Optional[T]`；把路由加進 `Routes()`，`Access` 與 `x-access` 相同。寫法見 `docs/framework/05-api-conventions.md §1.1`。
4. HTTP 測試用 `testkit.RequireMatchesContract`；`TestRoutesMatchAPIDoc` 會比對路由與文件。
5. 若路徑清單改變，更新 `docs/design/07-api-surface.md`。
6. 回報中標註「影響前端契約」與受影響的 operation。

### 2.2 新增寫入用例

照 `docs/framework/03-module-anatomy.md §2.4` 的八步驟：

1. 無鎖讀取找出要鎖的鍵
2. 依全域順序上鎖（accounts → characters → guilds → guild_members → parties → party 子表）
3. 重讀驗證前提
4. 讀授權事實 → domain policy
5. domain 方法
6. store 存檔
7. `s.publish(ctx, tx, agg.PullEvents())`（通知 + outbox）
8. 組回傳 View

全部在**一個** `s.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {...})` 內，callback 裡一律用 callback 收到的 `ctx`（巢狀交易會回 `db.ErrNestedTx`）。callback 內不呼叫 Redis／HTTP，回傳值最後才賦值（callback 可能被重試）。參照：`internal/catalog/app/seed_catalog.go`。

### 2.3 新增資料表、欄位、索引

1. 新的 goose migration（`db/migrations/<YYYYMMDDHHMMSS>_<描述>.sql`，用 `goose create` 產生，有 Up 與 Down），放在擁有者模組的 schema；不修改已合併的 migration。
2. 列舉用 `text + CHECK`，文字用 `CHECK (char_length(col) <= N)`；每個約束與索引都要具名，後綴 `_pk/_fk/_uq/_ck/_ex/_idx`（archcheck 檢查）。
3. 不變量能用約束就用約束（部分唯一索引、可延遲約束、外鍵）。
4. 列表查詢要有索引，PR 附 `EXPLAIN`。
5. 跨模組要讀這張表？發布 `<名稱>_v` view，並在該模組 design 文件登記欄位。
6. 更新該模組 design 文件的資料表段落。

### 2.4 新增即時事件或通知

1. domain 加領域事件型別，由聚合方法附加。
2. 在 `internal/events` 手寫 payload struct 並登記 `events.All`，同步寫進 `api/events.yaml`（schema 名 = Go 型別名、加 `x-event`、沒有 omitempty 的欄位列在 required；內容規則見 `docs/design/05-realtime-notification-chat.md §2.3`：ID + revision + 前端不打 REST 就無法顯示的最少欄位，不放敏感資料）。`internal/events` 的測試會比對兩邊。
3. `app/events.go` 的 switch 加 case：要送哪些房間、是否要個人通知、是否觸發列表失效（`parties.changed`）。
4. GUILD 範圍資料絕不送 `parties:public`，加測試。
5. 資格會消失的操作（離隊、離會、降職）要同時 enqueue `subscription.revoked`。
6. 一律經 outbox。唯二例外是系統訊息與聊天快速通道（`docs/framework/06-events-and-jobs.md §2.5`），不得自行新增第三種。撤銷資格時，`subscription.revoked` 寫進 outbox 之外，commit 後還要經撤銷快速通道直接發布一次（同一節）。
7. 更新 `docs/design/05-realtime-notification-chat.md`。

### 2.5 新增排程工作

1. `internal/<模組>/jobs/`，名稱 `<模組>.<kebab-case>`；cron 工作用遊戲時區（`gamecalendar.Location`）、決定是否補跑。
2. 冪等、分批、每筆一個交易、`FOR UPDATE SKIP LOCKED`、處理前重驗條件。
3. 加進 `docs/framework/06-events-and-jobs.md §4.3` 工作清單。

### 2.6 跨模組呼叫

1. 在被呼叫模組的 `api.go` 加方法，命名與參數依 `docs/framework/13-conventions.md §3`：
   - 讀取用 `Get`／`Find`／`List`／`Count`／`Has` 開頭，參數 `db.Querier`。「可能不存在」用 `Find…` 回傳 `(值, found, err)`，不要用錯誤表示不存在。
   - 上鎖用 `Lock…`，參數 `db.Tx`。
   - 寫入可用任意動詞，參數 `db.Tx`。
   - 參照：`internal/catalog/api.go`。
2. 在 `module/api_impl.go` 委派給 app。
3. 呼叫方在 `module.Peers` 加依賴，組裝根 `Wire` 注入。
4. 更新被呼叫模組 design 文件的公開介面表與 `docs/design/01-system-architecture.md §4` 相依表。
5. 被呼叫方**不得**自己開交易；會上鎖的話要符合全域鎖順序。

### 2.7 權限

- 粗粒度：路由的 `httpx.Route.Access`（文件 `x-access` 要相同）。
- 細粒度：`domain/policy.go` 的 `Can<動作>`，在 app 交易內以最新資料呼叫。
- 子資源一律同時用父資源 ID 篩選。
- 「存在但無權得知」回 404。
- 表格測試涵蓋：匿名、訪客、會員、隊長、公會幹部、管理員。

## 3. 禁止事項（舊系統踩過的坑）

| 不要 | 要 |
|---|---|
| 把業務狀態放 Redis、用 Redis 鎖保護業務不變量 | PostgreSQL 交易 + 列鎖 + 約束 |
| 寫兩個儲存再寫補償還原 | 單一交易 |
| 依種類複製路由與用例（`quick-*`、`guest-*`） | 一組端點 + `PartyPolicy` |
| 把角色名稱、職業、等級複製到其他表 | 存 `character_id`，JOIN `character_profiles_v` |
| 寫入時做 HTML 跳脫 | 純文字原樣存；只有 `_html` 欄位清洗 |
| 一個模組 `INSERT` 另一個模組的表 | 呼叫對方公開介面 |
| 先在交易外檢查權限、交易內再查一次 | 只在交易內查一次 |
| GET 請求順便修資料或回寫快取 | GET 沒有副作用 |
| 每個 WebSocket frame 重查資料庫授權 | 訂閱時授權 + `subscription.revoked` |
| 讀取副本、列表快取、強制讀主庫標記 | 單一主庫；要加快取先寫 ADR 附量測 |
| `time.Now()`、寫死 `Asia/Taipei` | 注入的 clock、`kernel/gamecalendar` |
| 回傳 `err.Error()` 給客戶端 | `apperr` + 日誌記 cause |
| 用 sqlmock／miniredis／redismock 測試 | 業務分支：介面層手寫 fake 的單元測試；鎖、約束、並發：真資料庫整合測試（`testkit.NewDB(t)`，`ONESHORT_TEST_POSTGRES_URL`） |
| 為了一個情境加特例旗標 | 回到 domain 模型或 policy 找正確抽象，必要時寫 ADR |
| 每次修補寫一份 review 文件放 repo | 決策寫 ADR，驗證紀錄放 PR |

## 4. 送出前審查清單（先跑 `make check`）

收工流程、commit、開 PR、文件同步、ADR 的步驟分別見 skill `finish-task`、`git-commit`、`open-pr`、`doc-sync`、`write-adr`；本清單只列程式碼審查要確認的項目。

- [ ] 行為有依據（design 文件的業務規則附錄或刻意變更清單），沒有自行發明
- [ ] 檔案放在正確的模組與層；沒有違反相依表（`make lint` 通過）
- [ ] 寫入用例只有一個交易；callback 內沒有外部 I/O；鎖順序正確
- [ ] 授權在交易內、透過 policy；子資源綁定父資源 ID
- [ ] `api/*.yaml` 文件與程式碼同步（比對測試通過）；新錯誤碼已登記；request struct 每個欄位都有 `binding` 規則
- [ ] 新不變量有資料庫約束；新列表查詢有索引
- [ ] 事件、通知、列表失效、訂閱撤銷已在 `app/events.go` 處理；GUILD 資料沒外洩到公開房間
- [ ] 測試：domain 單元 + app 單元（fake；授權失敗、驗證失敗）+ app 整合（成功、並發）
- [ ] design 文件、工作清單、相依表已同步；有取捨就有 ADR
- [ ] 回報中標註是否影響前端契約
- [ ] roadmap 已勾選、progress log 已追加、新慣例與參照已寫進 framework/13、14
- [ ] **開 PR 前**已跑 `/security-review`、處理完發現，並在 PR 描述的 `## Security review` 區段記錄結果（`AGENTS.md` §10）
