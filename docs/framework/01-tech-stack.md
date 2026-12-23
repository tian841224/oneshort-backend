# 框架 01 — 技術選型

**規則**：只能使用本表列出的函式庫。要新增依賴，先寫 ADR（理由、替代方案、維護狀態），再更新本表。

## 1. 執行環境

| 項目 | 選擇 | 規則 |
|---|---|---|
| Go | 1.27.5（以 `go.mod` 為準） | `go.mod`、CI（`go-version-file: go.mod`）、`deploy/Dockerfile` 三處版本必須一致；升級時三處同一個 PR 改 |
| PostgreSQL | 16 以上 | |
| Redis | 7 以上 | 存放登入 session，腳本使用 `EVAL_RO` 與 `#!lua` 旗標，正式環境使用 `noeviction` 並開啟 AOF（`everysec`） |

## 2. 函式庫

| 用途 | 選擇 | 備註 |
|---|---|---|
| HTTP 路由、handler、中介層 | `github.com/gin-gonic/gin`（v1.12.0） | 路由與 handler 手寫，不產生程式碼（[ADR-DRAFT-12](../adr/ADR-DRAFT-12-gin-handwritten-http.md)）；業務模組僅在 HTTP 檔案（`http.go` 等）使用，`platform/httpx` 與組裝根亦可使用；不用 Echo、chi、Fiber |
| 請求驗證 | `github.com/go-playground/validator/v10`（Gin 內建的 `binding` tag） | request struct 用 `binding` tag 寫規則，經 `httpx.BindJSON`／`BindStrictJSON`／`BindQuery`／`BindURI` 驗證。嚴格解析使用標準庫 `encoding/json/v2`。PATCH 三態欄位用 `kernel/opt.Optional[T]` |
| PostgreSQL 驅動 | `github.com/jackc/pgx/v5`（`pgxpool`） | 不用 `database/sql`、`lib/pq`、`sqlx` |
| SQL 產生 | `sqlc`（`sqlc.yaml`，engine postgresql，`sql_package: pgx/v5`） | 所有查詢都寫成 `.sql` 由 sqlc 產生；**不用 ORM** |
| Migration | `github.com/pressly/goose/v3`（嵌入 SQL 檔） | |
| Redis | `github.com/redis/go-redis/v9` | |
| WebSocket | `github.com/coder/websocket` | context 友善；不用 gorilla |
| UUID | `github.com/google/uuid`（`uuid.NewV7()`） | |
| 設定 | `github.com/caarlos0/env/v11` | 解析進型別化 struct |
| Cron 表示式 | `github.com/robfig/cron/v3`（只用 parser） | 排程器自己寫在 `platform/scheduler` |
| HTML 清洗 | `github.com/microcosm-cc/bluemonday` | 只用於富文字欄位 |
| 密碼雜湊 | `golang.org/x/crypto/bcrypt` | PIN、公會密碼 |
| 圖片格式 | `golang.org/x/image/webp` | 解碼角色與公會上傳的 WebP 圖示。PNG、JPEG、GIF 用標準函式庫（[ADR-DRAFT-41](../adr/ADR-DRAFT-41-uploaded-icons.md)） |
| 加密 | 標準庫 `crypto/aes` + `crypto/cipher`（GCM） | 隊伍密碼 |
| 日誌 | 標準庫 `log/slog`（JSON handler） | 伺服器從組裝根注入，預設 logger 只寫 stdout。Demo 的外送日誌另建允許的欄位 |
| 指標 | `github.com/prometheus/client_golang` | |
| 追蹤 | OpenTelemetry Go SDK、`otlptracehttp` 與 pgx 的 `QueryTracer` | 由 Gin 路由樣板建立 span，避免自動擷取原始網址。測試用 `go.opentelemetry.io/proto/otlp` 與 `google.golang.org/protobuf` 解碼實際內容。見 [ADR-DRAFT-33](../adr/ADR-DRAFT-33-backend-telemetry.md) |
| OTLP log（Demo 用） | `go.opentelemetry.io/contrib/bridges/otelslog` + `go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp` | 只在環境設定 `OTel.LogsOTLP` 為 true（Demo）時啟用；見 [11](11-observability.md)、ADR-DRAFT-10 |
| 測試斷言 | 標準庫 `testing` + `github.com/stretchr/testify/require` | 不用 `assert`（失敗要立即停止） |
| 整合測試資料庫 | 真的 PostgreSQL，由環境變數 `ONESHORT_TEST_POSTGRES_URL` 指定；`internal/testkit` 以模板資料庫為每個測試複製一個乾淨的庫 | 不用 testcontainers：CI 用 service container，本機的 `make db-start` 使用 Docker Compose。沒有 Docker 時自行準備具建立資料庫權限的 PostgreSQL，再指定測試連線字串；repo 不提供安裝腳本。Redis 測試（Phase 1 起）比照辦理，用 `ONESHORT_TEST_REDIS_URL` |

## 3. 開發工具

| 工具 | 版本 | 用途 |
|---|---|---|
| `golangci-lint` | v2.15.0 以上，且用與 `go.mod` 相同的 Go 版本建置 | lint，設定見 [08 §5](08-testing-and-quality.md#5-lint-與架構檢查) |
| `sqlc` | `v1.31.1`（`Makefile` 釘選 `SQLC_VERSION := v1.31.1`） | 產生查詢程式碼 |
| `goose` CLI | 跟 `go.mod` 的 goose 同版（目前 v3.30.2） | 只用來產生時間戳檔名：`go run github.com/pressly/goose/v3/cmd/goose@v3.30.2 -dir db/migrations create <名稱> sql`；套用 migration 一律用 `oneshort migrate` |
| AI PR 共用流程 | `tian841224/ai-pr-workflow`，版本見 [ai-pr.yml](../../.github/workflows/ai-pr.yml) 的完整 SHA | PR 審查、修正、開單、合併與分支清理 |
| AI PR 相容性測試 | Node.js 24、Git、tar 與 npm 套件 `yaml` | [ai-pr.mjs](../../.github/tests/ai-pr.mjs) 依共用流程固定提交中的 `actions/report/action.yml`，從 `registry.npmjs.org` 下載指定版本的 `yaml`，核對 SHA-512 後才解壓縮 |

## 4. 明確禁止

| 禁止 | 原因 |
|---|---|
| GORM 或任何 ORM | 查詢要可讀、可 review、由 sqlc 型別檢查 |
| `sqlmock`、`miniredis`、`redismock`（驅動層 mock 資料庫／Redis） | 測不到鎖、約束、交易隔離與 Redis 實際行為，會讓測試與實際行為脫節。單元測試改在介面層用手寫 fake；需要資料庫行為時用真的 PostgreSQL／Redis（`internal/testkit`）寫整合測試（見 [08 §2](08-testing-and-quality.md#2-什麼可以用-fake什麼不行)） |
| mock 產生工具（gomock、mockery、`testify/mock`） | fake 一律手寫，不新增依賴，也不讓測試綁死呼叫順序 |
| 手寫 Swagger 註解（swag） | 註解容易與程式漂移；改以 Go 型別為唯一來源，`make contract` 從程式碼匯出 `api/openapi.json`（[ADR-DRAFT-13](../adr/ADR-DRAFT-13-code-first-contract-export.md)、[ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md)） |
| OpenAPI 程式碼產生（oapi-codegen 等） | HTTP 層手寫（[ADR-DRAFT-12](../adr/ADR-DRAFT-12-gin-handwritten-http.md)） |
| 全域可變狀態（除 `slog.SetDefault` 外） | 依賴一律由組裝根注入 |
| 在交易 callback 內呼叫 Redis、HTTP、Discord | 見 [04 §4](04-data-and-transactions.md#4-交易) |
