# 框架 11 — 參照索引：要做 X，照抄 Y

新功能一律先找這裡的參照檔案，**照它的結構與寫法做**，不要另創寫法。參照檔案改變時要同步更新本表。

## Phase 0 建立的參照

> 以下檔案由 roadmap Phase 0 建立，**目前尚未實作**；Phase 0 完成時依實際檔名更新本表。

| 要做的事 | 參照檔案 | 備註 |
|---|---|---|
| 模組的對外契約（根套件） | `internal/catalog/api.go` | 介面 + DTO；跨模組查詢用 `Find…` 回傳 `(值, found, err)` |
| 模組組裝（New／Wire／API／HTTP／Jobs） | `internal/catalog/module/module.go`、`module/api_impl.go` | `api_impl` 負責把 domain 轉成契約 DTO |
| domain 值型別、驗證、Parse 函式 | `internal/catalog/domain/catalog.go` | catalog 是唯讀資料，所以欄位匯出；**有不變量的聚合要用不匯出欄位**（尚無範例，見下方「待補」） |
| 錯誤宣告 | `internal/catalog/domain/errors.go` | 同時要加進 `api/openapi.yaml` 的 `ErrorCode` |
| app 需要的資料存取介面 | `internal/catalog/app/ports/ports.go` | app 只依賴這裡；store 實作、module 注入 |
| store（sqlc 列轉成 domain、查不到的處理、集合寫入） | `internal/catalog/store/store.go` | `found()` 泛型函式處理 `(值, found, err)`；`var _ ports.Store = Store{}` 編譯期檢查 |
| sqlc 讀取與寫入查詢 | `db/queries/catalog/read.sql`、`seed.sql` | 可選篩選用 `sqlc.narg`；批次寫入每欄一個 `unnest()` |
| 查詢用例 | `internal/catalog/app/list_raid_targets.go` | Input 用基本型別，app 呼叫 domain 解析 |
| 寫入用例（一個交易、callback 可重跑） | `internal/catalog/app/seed_catalog.go` | 先驗證再開交易；結果在 callback 最後一步才賦值 |
| HTTP handler 與轉換函式 | `internal/catalog/httpapi/handler.go`、`mapping.go` | 回應標頭（`Cache-Control`）由契約宣告 |
| OpenAPI operation、列表 schema、錯誤回應 | `api/openapi.yaml` 的 `/catalog/raid-targets` | `x-access`、`tags`、`default: Problem` 缺一不可（redocly 檢查） |
| migration（schema、具名約束、公開 view、Down） | `db/migrations/20261201000000_baseline.sql` | |
| 排程工作的定義與測試 | `internal/platform/scheduler/scheduler_test.go`、`scheduler_integration_test.go` | 真正的業務工作從 Phase 1 開始放在 `internal/<模組>/jobs/` |
| 單元測試（表格驅動、錯誤碼比對） | `internal/catalog/domain/catalog_test.go` | |
| app 單元測試（fake store、不需要資料庫） | `internal/catalog/app/list_raid_targets_test.go`、`storefake_test.go` | 手寫 fake 實作 `ports.Store` |
| 整合測試（真資料庫、用例層） | `internal/catalog/app/app_integration_test.go` | `testkit.NewDB(t)` |
| HTTP 端到端測試（完整組裝、契約驗證） | `internal/app/app_integration_test.go` | `testkit.RequireMatchesContract` |
| 交易行為的測試 | `internal/platform/db/tx_integration_test.go` | |
| 中介層與契約的測試 | `internal/platform/httpx/httpx_test.go` | |

## 待補（由指定的 roadmap 項目提供，完成後補進上表）

| 模式 | 由哪個項目提供 |
|---|---|
| 寫入用例的八步驟（上鎖、重讀、policy、domain 方法、`events.go`、outbox） | Phase 1 項目 1.3 |
| 有不變量的聚合（不匯出欄位、`Rehydrate`、`Snapshot`、`PullEvents`） | Phase 1 項目 1.3 |
| `domain/policy.go` 與角色表格測試 | Phase 1 項目 1.3 |
| 並發測試（`RunConcurrently` + 唯一約束） | Phase 1 項目 1.3 |
| PATCH 三態（`opt.Optional` + `httpx.OptionalFrom`） | Phase 1 項目 1.6 |
| keyset 分頁（`page.Request` / `page.Build`） | Phase 2 項目 2.4（通知列表） |
| 帶 `db.Tx` 的跨模組 `Lock…` 方法 | Phase 1 項目 1.2 至 1.3（`identity.LockCharacterForAction`） |
| 模組的 `jobs/` 套件與分批 `FOR UPDATE SKIP LOCKED` | Phase 1 項目 1.9 |
| 外部服務轉接與 `fake.go` | Phase 1 項目 1.7（Discord） |
| 即時事件與 `subscription.revoked` | Phase 2 |
