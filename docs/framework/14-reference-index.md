# 框架 11 — 參照索引：要做 X，照抄 Y

新功能一律先找這裡的參照檔案，**照它的結構與寫法做**，不要另創寫法。參照檔案改變時要同步更新本表。

## Phase 0 建立的參照

> platform、testkit 與組裝根的參照已由 0.1–0.3 建立；標「0.4」的 catalog 參照由 roadmap 0.4 建立，**目前尚未實作**，完成時依實際檔名更新本表。

| 要做的事 | 參照檔案 | 備註 |
|---|---|---|
| 模組的對外契約（根套件）（0.4） | `internal/catalog/api.go` | 介面 + DTO；跨模組查詢用 `Find…` 回傳 `(值, found, err)` |
| 模組組裝（New／Wire／API／Routes／Jobs）（0.4） | `internal/catalog/module/module.go`、`module/api_impl.go` | `api_impl` 負責把 domain 轉成契約 DTO |
| domain 值型別、驗證、Parse 函式（0.4） | `internal/catalog/domain/catalog.go` | catalog 是唯讀資料，所以欄位匯出；**有不變量的聚合要用不匯出欄位**（尚無範例，見下方「待補」） |
| 錯誤宣告（0.4；platform 的範例是 `internal/platform/apperr/codes.go`） | `internal/catalog/domain/errors.go` | 同時要加進 `api/openapi.yaml` 的 `ErrorCode` |
| app 需要的資料存取介面（0.4） | `internal/catalog/app/ports/ports.go` | app 只依賴這裡；store 實作、module 注入 |
| store（sqlc 列轉成 domain、查不到的處理、集合寫入）（0.4） | `internal/catalog/store/store.go` | `found()` 泛型函式處理 `(值, found, err)`；`var _ ports.Store = Store{}` 編譯期檢查 |
| sqlc 讀取與寫入查詢（0.4） | `db/queries/catalog/read.sql`、`seed.sql` | 可選篩選用 `sqlc.narg`；批次寫入每欄一個 `unnest()` |
| 查詢用例（0.4） | `internal/catalog/app/list_raid_targets.go` | Input 用基本型別，app 呼叫 domain 解析 |
| 寫入用例（一個交易、callback 可重跑）（0.4） | `internal/catalog/app/seed_catalog.go` | 先驗證再開交易；結果在 callback 最後一步才賦值 |
| HTTP handler、`Routes()` 與轉換函式（0.4） | `internal/catalog/httpapi/handler.go`、`mapping.go` | Gin handler 回傳 error；回應標頭（`Cache-Control`）與文件宣告一致。0.4 之前的寫法參考：`internal/platform/httpx/httpx_test.go` 的 `newServer`（`httpx.Route`、`BindJSON`、`BindQuery`、`opt.Optional`） |
| API 文件的 operation、列表 schema、錯誤回應（0.4） | `api/openapi.yaml` 的 `/catalog/raid-targets` | `x-access`、`tags`、`default: Problem` 缺一不可（redocly 檢查）；`x-access` 要與 `Routes()` 一致（`TestRoutesMatchAPIDoc`） |
| migration（schema、具名約束、CHECK、Down） | `db/migrations/20261202120000_platform_baseline.sql` | 公開 view 的範例隨 0.4 catalog 加入 |
| platform 元件的 sqlc 查詢（`ON CONFLICT … DO UPDATE … WHERE`） | `db/queries/platform/job_runs.sql` | 產生到 `internal/platform/scheduler/sqlcgen` |
| 排程工作的定義與測試 | `internal/platform/scheduler/scheduler_test.go`、`scheduler_integration_test.go` | 真正的業務工作從 Phase 1 開始放在 `internal/<模組>/jobs/` |
| 單元測試（表格驅動、錯誤碼比對） | `internal/platform/config/config_test.go`、`internal/platform/httpx/clientip_test.go`；domain 版本：`internal/catalog/domain/catalog_test.go`（0.4） | |
| app 單元測試（fake store、不需要資料庫）（0.4） | `internal/catalog/app/list_raid_targets_test.go`、`storefake_test.go` | 手寫 fake 實作 `ports.Store` |
| 整合測試（真資料庫、用例層）（0.4） | `internal/catalog/app/app_integration_test.go` | `testkit.NewDB(t)` |
| HTTP 端到端測試（完整組裝、文件比對） | `internal/app/app_integration_test.go` | 目前驗證錯誤格式、安全標頭、CORS、健康檢查、指標、`TestRoutesMatchAPIDoc`；文件有 operation 後用 `testkit.RequireMatchesContract` |
| 交易行為的測試 | `internal/platform/db/tx_integration_test.go` | |
| Gin 中介層、路由存取等級、請求綁定的測試 | `internal/platform/httpx/httpx_test.go` | |
| 即時事件 payload 與文件比對 | `internal/events/events.go`、`events_test.go` | 新事件：加 struct、登記 `events.All`、寫進 `api/events.yaml`（`x-event`） |
| 設定（環境變數 + 環境設定表、遮蔽機密） | `internal/platform/config/config.go`、`environments.go` | |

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
