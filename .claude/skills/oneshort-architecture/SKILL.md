---
name: oneshort-architecture
description: OneShort Server 的架構與程式框架規範。在本 repo 實作、修改、審查或規劃任何後端程式碼之前都必須載入：新增或修改 API、資料表、SQL 查詢、用例、權限、即時事件、通知、聊天、排程工作、跨模組呼叫，或判斷「這段程式碼該放哪裡」時使用。提供放置位置決策、各類任務的固定步驟、禁止事項與審查清單。
---

# OneShort Server 架構規範（開發前必讀）

本 skill 是 `AGENTS.md` 的操作版。規則細節在 `docs/framework/` 與 `docs/design/`；這裡告訴你**每種任務該怎麼做、放哪裡、檢查什麼**。

## 0. 開工前

1. 照 `AGENTS.md` §2 的工作階段流程：roadmap → progress log 最後 3 筆 → 確認該階段的待確認問題已決定。
2. 讀 `AGENTS.md` 的鐵則（17 條）、`docs/framework/13-conventions.md`（細部慣例）。
3. 在 `docs/framework/14-reference-index.md` 找最接近的參照檔案，**照它的結構與寫法做**。
4. 確認業務行為：對應模組 `docs/design/0X-*.md` 末尾的「附錄：業務規則」 → `docs/design/08-confirmed-decisions.md`（已確認決策）→ 同一份 design 文件的本文。三者都沒寫到的行為，**先問使用者**，不要自己發明。
5. 查 `docs/adr/` 是否有相關決策。

涉及業務模組時，載入 [module-boundaries](../module-boundaries/SKILL.md)，在設計與送出前檢查職責。

## 1. 這段程式碼放哪裡？

依序問自己：

| 問題 | 是 → 放在 |
|---|---|
| 是業務規則、不變量、狀態轉移、權限判斷嗎？ | `internal/<模組>/domain.go`、`policy.go`（需要強制封裝時必須拆成 `internal/<模組>/domain/`） |
| 是「鎖 → 讀 → 授權 → 領域運算 → 存 → 發事件」的寫入用例嗎？ | `internal/<模組>/<功能群組>.go`（例如 `application.go`、`seed.go`） |
| 是唯讀查詢（列表／詳情／跨模組讀取）嗎？ | `internal/<模組>/query.go` 或 `<模組>.go`（直接走 `sqlcgen` 轉回應，不繞聚合） |
| 是 SQL 或聚合重建／約束錯誤轉換嗎？ | `db/queries/<模組>/*.sql`（產生到 `internal/<模組>/sqlcgen/`）+ `internal/<模組>/store.go` |
| 是 HTTP 路由、請求綁定與驗證、回應輸出嗎？ | `internal/<模組>/http.go`（Gin handler + `Routes()`；超過約 300 行可拆 `http_<資源>.go`） |
| 是即時事件 payload 型別嗎？ | `internal/events/`（登記 `events.All`） |
| 是定時執行的工作嗎？ | `internal/<模組>/jobs.go`（`Jobs()` 回傳清單），本體呼叫用例方法 |
| 是 platform 元件需要的業務能力嗎（解析 session、房間授權、在線租約）？ | 介面定義在 `internal/platform/…`，由模組實作、組裝根注入；platform 絕不 import 模組 |
| 是其他模組要呼叫的能力嗎？ | 匯出方法與型別放 `internal/<模組>/<模組>.go`；雙向依賴由消費端在自己套件內定義小介面，組裝根注入 |
| 是跨模組共用、穩定、無 I/O 的值型別嗎（職業、等級、遊戲週期）？ | `internal/kernel/` |
| 是沒有業務知識的技術元件嗎？ | `internal/platform/` |
| 是跨模組組裝或啟動流程嗎？ | `internal/app/`（組裝根） |
| 是「因隊伍種類而不同」的規則嗎？ | **只能**放 `internal/party/policy.go` 的 `PartyPolicy` |

不確定屬於哪個模組時，以「誰擁有這份資料（哪個 schema）」決定。

## 2. 任務的固定步驟

### 2.1 新增或修改 API

1. 寫入用例放對應功能群組檔（查詢直接放 `query.go`／`<模組>.go`）。
2. HTTP（`http.go`）手寫 Gin handler（`func(c *gin.Context) error`）與 request／response struct。用 `httpx.BindURI`／`BindQuery`／`BindJSON` 綁定。問題回報等需要精確欄位的寫入使用 `BindStrictJSON`，拒絕重複、未知欄位及多份 JSON。`binding` tag 只驗傳輸格式（必填、UUID、長度上限），業務列舉在 `http.go` 邊界呼叫領域型別的 `Parse*` 轉成強型別後傳入模組方法，模組方法收領域型別並在入口以 `.Valid()` 驗證。PATCH 三態欄位用 `opt.Optional[T]`。把路由加進 `Routes()`，填寫 `Access` 與型別宣告（`Request`／`Query`／`URI`／`Response`，非 200 填 `Status`），再執行 `make contract` 更新 `api/openapi.json`。寫法見 `docs/framework/05-api-conventions.md §1.1`。
3. HTTP 整合測試驗證狀態碼、header、回應 JSON 與錯誤碼（`problem+json`）。
4. 若路徑清單改變，更新 `docs/design/07-api-surface.md`。
5. 回報中標註「影響前端契約」與受影響的路由／欄位。

### 2.2 新增寫入用例

照 `docs/framework/03-module-anatomy.md §2.4` 的八步驟：

1. 無鎖讀取找出要鎖的鍵
2. 依全域順序上鎖（accounts → characters → guilds → guild_members → parties → party 子表）
3. 重讀驗證前提
4. 讀授權事實 → domain policy
5. domain 方法
6. `store.go`／`sqlcgen` 存檔
7. `m.publish(ctx, tx, agg.pullEvents())`（通知 + outbox）
8. 組回傳結果

全部在**一個** `m.tx.Run(ctx, func(ctx context.Context, tx db.Tx) error {...})` 內，callback 裡一律用 callback 收到的 `ctx`（巢狀交易會回 `db.ErrNestedTx`）。callback 內不呼叫 Redis／HTTP，每次 callback 最後整份覆寫暫存結果。Run 成功才回傳結果，失敗回傳零值與錯誤。

### 2.3 新增資料表、欄位、索引

1. 新的 goose migration（`db/migrations/<YYYYMMDDHHMMSS>_<描述>.sql`，用 `goose create` 產生，有 Up 與 Down），放在擁有者模組的 schema；不修改已合併的 migration。
2. 列舉用 `text + CHECK`，文字用 `CHECK (char_length(col) <= N)`；每個約束與索引都要具名，後綴 `_pk/_fk/_uq/_ck/_ex/_idx`（archcheck 檢查）。
3. 不變量能用約束就用約束（部分唯一索引、可延遲約束、外鍵）。
4. 列表查詢、`ON DELETE CASCADE` 外鍵欄位與定期清理條件要有索引，列表查詢 PR 附 `EXPLAIN`。
5. 跨模組要讀這張表？發布 `<名稱>_v` view，並在該模組 design 文件登記欄位。
6. 更新該模組 design 文件的資料表段落。

### 2.4 新增即時事件或通知

1. domain 加領域事件型別，由聚合方法附加。
2. 在 `internal/events` 手寫 payload struct 並登記 `events.All`（欄位用 `snake_case` `json` tag；內容規則見 `docs/design/05-realtime-notification-chat.md §2.3`：ID + revision + 前端不打 REST 就無法顯示的最少欄位，不放敏感資料）。
3. `events.go` 的 switch 加 case：要送哪些房間、是否要個人通知、是否觸發列表失效（`parties.changed`）。
4. GUILD 範圍資料絕不送 `parties:public`，加測試。
5. 資格會消失的操作（離隊、離會、降職）要同時 enqueue `subscription.revoked`。
6. 一律經 outbox。唯二例外是系統訊息與聊天快速通道（`docs/framework/06-events-and-jobs.md §2.5`），不得自行新增第三種。撤銷資格時，`subscription.revoked` 寫進 outbox 之外，commit 後還要經撤銷快速通道直接發布一次（同一節）。
7. 更新 `docs/design/05-realtime-notification-chat.md`。
8. 執行 `make contract` 更新 `api/openapi.json` 的 `RealtimeEvent`。

### 2.5 新增排程工作

1. `internal/<模組>/jobs.go`，名稱 `<模組>.<kebab-case>`；cron 工作用遊戲時區（`gamecalendar.Location`）、決定是否補跑。
2. 冪等、分批、每筆一個交易、`FOR UPDATE SKIP LOCKED`、處理前重驗條件。
3. 加進 `docs/framework/06-events-and-jobs.md §4.3` 工作清單。

### 2.6 跨模組呼叫

1. 在被呼叫模組的 `<模組>.go` 匯出方法與型別，命名與參數依 `docs/framework/13-conventions.md §3`：
   - 讀取用 `Get`／`Find`／`List`／`Count`／`Has` 開頭，參數 `db.Querier`。「可能不存在」用 `Find…` 回傳 `(值, found, err)`，不要用錯誤表示不存在。
   - 上鎖用 `Lock…`，參數 `db.Tx`。
   - 寫入可用任意動詞，參數 `db.Tx`。
2. 單向依賴可直接注入對方 `*Module` 或由消費端定義小介面；雙向依賴一律由消費端各自定義小介面，組裝根以 `New` → `Wire` 注入。
3. 更新被呼叫模組 design 文件的公開介面表與 `docs/design/01-system-architecture.md §4` 相依表。
4. 被呼叫方**不得**自己開交易；會上鎖的話要符合全域鎖順序。

### 2.7 權限

- 粗粒度：路由的 `httpx.Route.Access`。
- 細粒度：`policy.go` 的 `can<動作>`，在寫入交易內以最新資料呼叫。
- 子資源一律同時用父資源 ID 篩選。
- 「存在但無權得知」回 404。
- 表格測試涵蓋：匿名、訪客、會員、隊長、公會幹部。

## 3. 禁止事項

| 不要 | 要 |
|---|---|
| 把業務狀態放 Redis（登入 session 除外）、用 Redis 鎖保護業務不變量 | PostgreSQL 交易 + 列鎖 + 約束 |
| 把 Redis 錯誤當成未登入 | 回 `apperr.ErrSessionVerifying`（503），查不到 session 才視為未登入 |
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
| 用 sqlmock／miniredis／redismock 測試，或為 DB 查詢硬建假 store 介面 | 純業務規則寫單元測試；用例、鎖、約束、並發直接用真資料庫整合測試（`testkit.NewDB(t)`，`ONESHORT_TEST_POSTGRES_URL`）；只對外部服務／時鐘留手寫 fake |
| 為了一個情境加特例旗標 | 回到 domain 模型或 policy 找正確抽象，必要時寫 ADR |
| 預先建立尚無呼叫端的套件、型別、函式或錯誤碼 | 用到再寫（YAGNI）：在第一個實際呼叫它的任務才建立 |
| 每次修補寫一份 review 文件放 repo | 決策寫 ADR，驗證紀錄放 PR |

## 4. 送出前審查清單

本機驗證範圍依 [framework/08 §1.1](../../../docs/framework/08-testing-and-quality.md#11-本機驗證範圍)。收工流程、commit、開 PR、文件同步、ADR 的步驟分別見 skill `finish-task`、`git-commit`、`open-pr`、`doc-sync`、`write-adr`。本清單只列程式碼審查要確認的項目。

- [ ] 行為有依據（design 文件的業務規則附錄或 design/08 已確認決策），沒有自行發明
- [ ] 檔案放在正確的模組與層，沒有違反相依表
- [ ] 寫入用例只有一個交易；callback 內沒有外部 I/O；鎖順序正確
- [ ] 授權在交易內、透過 policy；子資源綁定父資源 ID
- [ ] 路由都有填 `Access` 與型別宣告；路由、事件或錯誤碼有變更時 `api/openapi.json` 已重新產生；request struct 傳輸格式有 `binding` 規則、業務列舉走 `Parse`／`Valid`，新錯誤碼符合 `<範圍>_<原因>` 格式且依責任宣告在各套件的 `errors.go`，模組內無重碼
- [ ] 新不變量有資料庫約束；新列表查詢有索引
- [ ] 事件、通知、列表失效、訂閱撤銷已在 `events.go` 處理；GUILD 資料沒外洩到公開房間
- [ ] 測試：領域規則單元測試 + 用例整合測試（成功、授權失敗、驗證失敗、並發）
- [ ] design 文件、工作清單、相依表已同步；有取捨就有 ADR
- [ ] 回報中標註是否影響前端契約
- [ ] roadmap 已勾選、progress log 已追加、新慣例與參照已寫進 framework/13、14
- [ ] 沒有預先建立尚無呼叫端的空殼套件、函式或錯誤碼（YAGNI）
- [ ] **開 PR 前**已跑 `/security-review`、處理完發現，並在 PR 描述的 `## Security review` 區段記錄結果（`AGENTS.md` §10）
