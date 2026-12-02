# 框架 01 — 技術選型

**規則**：只能使用本表列出的函式庫。要新增依賴，先寫 ADR（理由、替代方案、維護狀態），再更新本表。

## 1. 執行環境

| 項目 | 選擇 | 規則 |
|---|---|---|
| Go | 1.27.4（以 `go.mod` 為準） | `go.mod`、CI（`go-version-file: go.mod`）、`deploy/Dockerfile` 三處版本必須一致（舊系統曾 go.mod 1.24、builder 1.25）；升級時三處同一個 PR 改 |
| PostgreSQL | 16 以上 | |
| Redis | 7 以上 | `allkeys-lru`，不開 AOF |

## 2. 函式庫

| 用途 | 選擇 | 備註 |
|---|---|---|
| HTTP 路由與伺服器 | 標準庫 `net/http`（Go 1.22+ 路由樣式） | 不用 Gin、Echo、chi |
| OpenAPI 程式碼產生 | `github.com/oapi-codegen/oapi-codegen/v2`（v2.9.0，鎖在 `tools/go.mod`） | 產生 models + strict server（`std-http-server`）+ 嵌入 spec；可為 null 的欄位用 `github.com/oapi-codegen/nullable` |
| OpenAPI 請求驗證 | `github.com/getkin/kin-openapi`（`openapi3filter` + `routers/gorillamux`） | 自己寫的 `platform/httpx/contract.go` 依 spec 找路由、驗證請求並讀取 `x-access`；不用 `nethttp-middleware`（它無法讀 `x-access`、錯誤格式也不是 problem+json） |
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
| 加密 | 標準庫 `crypto/aes` + `crypto/cipher`（GCM） | 隊伍密碼 |
| 日誌 | 標準庫 `log/slog`（JSON handler） | 不用 zap、logrus；禁止全域 logger 以外的初始化方式 |
| 指標 | `github.com/prometheus/client_golang` | |
| 追蹤 | OpenTelemetry Go SDK + `otelhttp` | pgx 透過 tracer hook 接入 |
| OTLP log（Demo 用） | `go.opentelemetry.io/contrib/bridges/otelslog` + `go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp` | 只在環境設定 `OTel.LogsOTLP` 為 true（Demo）時啟用；見 [11](11-observability.md)、ADR-DRAFT-10 |
| 測試斷言 | 標準庫 `testing` + `github.com/stretchr/testify/require` | 不用 `assert`（失敗要立即停止） |
| 整合測試資料庫 | 真的 PostgreSQL，由環境變數 `ONESHORT_TEST_POSTGRES_URL` 指定；`internal/testkit` 以模板資料庫為每個測試複製一個乾淨的庫 | 不用 testcontainers：CI 用 service container，本機用 `make db-start` 或 compose，沒有 Docker 也能跑。Redis 測試（Phase 2 起）比照辦理，用 `ONESHORT_TEST_REDIS_URL` |

## 3. 開發工具（版本鎖在 `tools/go.mod` 或 Makefile）

| 工具 | 版本 | 用途 |
|---|---|---|
| `golangci-lint` | v2.15.0 以上，且用與 `go.mod` 相同的 Go 版本建置 | lint，設定見 [08 §5](08-testing-and-quality.md#5-lint-與架構檢查) |
| `sqlc` | v1.31.1（`tools/go.mod`） | 產生查詢程式碼 |
| `oapi-codegen` | v2.9.0（`tools/go.mod`） | 產生 API 程式碼 |
| `goose` CLI | 跟 `go.mod` 的 goose 同版（目前 v3.30.2） | 只用來產生時間戳檔名：`go run github.com/pressly/goose/v3/cmd/goose@v3.30.2 -dir db/migrations create <名稱> sql`；套用 migration 一律用 `oneshort migrate` |
| `@redocly/cli` | 2.78.0（Makefile 以 `npx` 固定版本） | OpenAPI lint，規則在 `redocly.yaml` |

## 4. 明確禁止

| 禁止 | 原因 |
|---|---|
| GORM 或任何 ORM | 查詢要可讀、可 review、由 sqlc 型別檢查 |
| `sqlmock`、`miniredis`、`redismock`（驅動層 mock 資料庫／Redis） | 測不到鎖、約束、交易隔離與 Redis 實際行為，會讓測試與實際行為脫節。單元測試改在介面層用手寫 fake；需要資料庫行為時用真的 PostgreSQL／Redis（`internal/testkit`）寫整合測試（見 [08 §2](08-testing-and-quality.md#2-什麼可以用-fake什麼不行)） |
| mock 產生工具（gomock、mockery、`testify/mock`） | fake 一律手寫，不新增依賴，也不讓測試綁死呼叫順序 |
| 手寫 Swagger 註解（swag） | 契約來源是 `api/openapi.yaml` |
| 全域可變狀態（除 `slog.SetDefault` 外） | 依賴一律由組裝根注入 |
| 在交易 callback 內呼叫 Redis、HTTP、Discord、Telegram | 見 [04 §4](04-data-and-transactions.md#4-交易) |
