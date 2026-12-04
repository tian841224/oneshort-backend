# 框架 14 — 參照索引

先查實際範例，再依 [framework/03](03-module-anatomy.md) 判斷職責。審查步驟見 [module-boundaries](../../.claude/skills/module-boundaries/SKILL.md)。

## Phase 0 建立的參照

> platform、testkit 與組裝根的參照由 0.1–0.3 建立；標「0.4」的 catalog 參照依 [ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md) 列出扁平化後的目標路徑。目前仍採舊分層，查閱現有實作請看 `internal/catalog/api.go`、`domain/`、`app/`、`httpapi/`。遷移時同步核對下表與 framework/08 §5。

| 要做的事 | 參照檔案 | 備註 |
|---|---|---|
| 模組入口、對外契約與跨模組查詢（0.4） | `internal/catalog/catalog.go` | 主套件匯出方法與型別；跨模組查詢用 `Find…` 回傳 `(值, found, err)` |
| 領域值型別、驗證、Parse 函式（0.4） | `internal/catalog/catalog.go`、`seed.go` | catalog 是唯讀資料，所以欄位匯出；**有不變量的聚合要用不匯出欄位**（見下方「待補」） |
| 錯誤宣告（0.4；platform 的範例是 `internal/platform/apperr/codes.go`） | `internal/catalog/errors.go`（現為 `internal/catalog/domain/errors.go`） | 各套件依責任宣告，模組內不可重碼 |
| sqlc 讀取與寫入查詢（0.4） | `db/queries/catalog/read.sql`、`seed.sql` | 可選篩選用 `sqlc.narg`；批次寫入每欄一個 `unnest()`，`ON CONFLICT … DO UPDATE … WHERE … IS DISTINCT FROM` 讓沒變的列不算進筆數 |
| 寫入用例（一個交易、callback 可重跑）（0.4） | `internal/catalog/seed.go` | 先驗證再開交易；結果在 callback 最後一步才賦值；JSON 檔讀取留在 CLI／資料來源邊界 |
| HTTP handler、`Routes()`（0.4） | `internal/catalog/http.go` | Gin handler 回傳 error；列表外層用泛型 `list[T]`（`{items, next_cursor}`）；`binding` 只驗傳輸格式、列舉由領域 `Parse` 驗證 |
| migration（schema、具名約束、CHECK、Down） | `db/migrations/20261202120000_platform_baseline.sql`；公開 view：`db/migrations/20261203170000_catalog.sql`；外鍵、部分唯一索引、跨 schema 外鍵：`db/migrations/20261204030000_identity.sql`（1.2） | |
| schema 約束的整合測試（1.2） | `db/migrations/identity_integration_test.go` | 每個情境一個 rollback 的交易，以約束名比對擋下的原因 |
| platform 元件的 sqlc 查詢（`ON CONFLICT … DO UPDATE … WHERE`） | `db/queries/platform/job_runs.sql` | 產生到 `internal/platform/scheduler/sqlcgen` |
| 排程工作的定義與測試 | `internal/platform/scheduler/scheduler_test.go`、`scheduler_integration_test.go` | 真正的業務工作從 Phase 1 開始放在 `internal/<模組>/jobs.go` |
| 單元測試（表格驅動、錯誤碼比對） | `internal/platform/config/config_test.go`、`internal/platform/httpx/clientip_test.go`；領域規則：`internal/catalog/catalog_test.go` | 純函式與驗證測試，不需資料庫 |
| 整合測試（真資料庫、用例層）（0.4） | `internal/catalog/catalog_integration_test.go` | `testkit.NewDB(t)` |
| HTTP 端到端測試（完整組裝） | `internal/app/app_integration_test.go`；模組 API 的範例：`internal/app/catalog_integration_test.go` | 驗證狀態碼、header、回應 JSON、錯誤碼 |
| 交易行為的測試 | `internal/platform/db/tx_integration_test.go` | |
| Gin 中介層、路由存取等級、請求綁定的測試 | `internal/platform/httpx/httpx_test.go` | |
| 設定（環境變數 + 環境設定表、遮蔽機密） | `internal/platform/config/config.go`、`environments.go` | |
| Redis 整合測試（真的 Redis、key 帶隨機值、兩個實例並發）（1.1） | `internal/platform/ratelimit/ratelimit_integration_test.go` | `testkit.NewRedis(t)`；Redis 掛掉的情境用連不上的位址，不用 mock |
| 路由宣告限流類別（1.1） | `internal/platform/httpx/ratelimit_test.go` 的 `limitedServer` | `httpx.Route.RateLimit`；沒宣告時 GET 用 `query`、其他用 `write` |

## 待補（由指定的 roadmap 項目提供，完成後補進上表）

| 模式 | 由哪個項目提供 |
|---|---|
| 寫入用例的八步驟（上鎖、重讀、policy、domain 方法、`events.go`、outbox） | Phase 1 項目 1.3 |
| 有不變量的聚合（不匯出欄位、`Rehydrate`、`Snapshot`、`PullEvents`） | Phase 1 項目 1.3 |
| `policy.go` 與角色表格測試 | Phase 1 項目 1.3 |
| 並發測試（`RunConcurrently` + 唯一約束） | Phase 1 項目 1.3 |
| PATCH 三態（`opt.Optional` + `httpx.OptionalFrom`） | Phase 1 項目 1.6 |
| keyset 分頁（`page.Request` / `page.Build`） | Phase 2 項目 2.4（通知列表） |
| 帶 `db.Tx` 的跨模組 `Lock…` 方法 | Phase 1 項目 1.3 起（`identity.LockCharacterForAction`） |
| 模組的 `jobs.go` 與分批 `FOR UPDATE SKIP LOCKED` | Phase 1 項目 1.9 |
| 外部服務轉接與 `fake.go` | Phase 1 項目 1.7（Discord） |
| 即時事件與 `subscription.revoked` | Phase 2 |
