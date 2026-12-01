# 框架 08 — 測試與品質關卡

## 1. 測試金字塔

| 層 | 測什麼 | 怎麼測 | 建置標籤 |
|---|---|---|---|
| domain 單元測試 | 聚合方法、狀態機、policy、席位分配、配對演算法、模板驗證 | 純函式、表格驅動；不碰 I/O | 無 |
| kernel／platform 單元測試 | 週期計算、限流演算法、錯誤對照、cookie 屬性 | 純函式 | 無 |
| app 整合測試 | 每個用例：成功、授權失敗、主要驗證失敗、並發情境 | 真的 PostgreSQL（`testkit.NewDB`），每個測試一個獨立資料庫 | `integration` |
| store 整合測試 | 複雜查詢（列表篩選、分頁、歷史） | 同上 | `integration` |
| HTTP 測試 | handler 轉換、存取等級、錯誤格式 | `httptest` + 真資料庫 + 完整組裝根，每模組少量；回應一律過 `testkit.RequireMatchesContract` | `integration` |
| 即時測試 | outbox → Redis → gateway → WebSocket 客戶端；撤銷訂閱 | 真的 PostgreSQL + Redis（Phase 2 加 `testkit.NewRedis`） | `integration` |
| 契約測試 | 每個 operation 都有實作（編譯期）；回應符合 spec | `var _ apigen.StrictServerInterface = apiServer{}`（編譯期）＋ `testkit.RequireMatchesContract`（回應） | `integration` |
| E2E | 主要使用者旅程（建訪客 → 建隊 → 申請 → 審核 → 聊天 → 升級會員） | 前端 repo 的 Playwright 對新 API | 前端 repo |

## 2. 不使用 mock 資料庫

- **禁止** sqlmock、miniredis、redismock。資料庫與 Redis 行為（鎖、約束、交易隔離）就是要測的東西。
- 外部服務（Discord、Telegram、S3、OCR）用介面 + fake 實作，放在各 adapter 套件的 `fake.go`。
- 跨模組依賴在 app 測試中用**真的模組**（透過 `testkit` 組裝），不 mock 其他模組的 API。

## 3. `internal/testkit`

只給測試 import（archcheck 會擋下非測試程式的 import）。

| 功能 | 狀態 | 說明 |
|---|---|---|
| `testkit.NewDB(t) *db.Pool` | ✅ Phase 0 | 從環境變數 `ONESHORT_TEST_POSTGRES_URL` 連到 PostgreSQL。第一次套用全部 migration 成為模板資料庫 `tmpl_<migration 雜湊>`；每個測試以 `CREATE DATABASE … TEMPLATE` 取得乾淨資料庫（毫秒級），測試結束自動刪除。沒設環境變數時測試**失敗**（不是略過），避免 CI 誤以為通過 |
| `testkit.NewClock()` | ✅ Phase 0 | 可手動推進的時鐘：`Set`、`Advance`；起點固定 `DefaultNow` |
| `testkit.RequireCode(t, err, code)` | ✅ Phase 0 | 比對 `apperr` 錯誤碼 |
| `testkit.RunConcurrently(n, fn)` | ✅ Phase 0 | 同時啟動 n 個 goroutine，回傳每個的錯誤 |
| `testkit.RequireMatchesContract(t, req, status, header, body)` | ✅ Phase 0 | 用 `api/openapi.yaml` 驗證 HTTP 回應 |
| `testkit.NewRedis(t)` | Phase 2 | 用 `ONESHORT_TEST_REDIS_URL`，每個測試用不同 key prefix |
| `testkit.App(t)` | Phase 1 | 用測試資料庫組好所有模組，回傳各模組的 app service 與 API |
| fixture 建構器 | Phase 1 起 | `fx.Member(t)`、`fx.Guest(t)`、`fx.Party(t, fx.WithKind(QUICK))`、`fx.Guild(t)`…；**只能**透過 app 用例建立資料，不直接寫 SQL，確保 fixture 一定合法 |

本機準備測試資料庫：

```bash
make db-start
```

```bash
export ONESHORT_TEST_POSTGRES_URL=postgres://oneshort:oneshort@localhost:54329/postgres?sslmode=disable
```

有 Docker 時也可以用 `deploy/compose.local.yaml`；連線字串都跟 `.env.example` 一樣。

## 4. 撰寫規則

- 測試命名：`Test<用例>_<情境>`，例如 `TestReviewApplication_RejectsInactiveApplicant`。
- 每個寫入用例至少要有：成功、授權失敗、一個主要驗證失敗。
- 涉及排他、名額、版本的用例，必須有並發測試：用多個 goroutine 同時呼叫，斷言只有預期數量成功、資料庫約束沒有被破壞。CI 用 `-race` 執行。
- 時間相關（閒置、過期、週期）一律用 `testkit.Clock` 推進，不 `time.Sleep`。
- 配對演算法：搬遷時從舊系統匯出的輸入輸出作為黃金測試（`testdata/matching/*.json`），新實作輸出必須完全相同。
- 修 bug 先寫會失敗的測試，再修。
- 斷言用 `require`；錯誤比對用 `apperr` 的 `Code`，不比對訊息字串。

## 5. Lint 與架構檢查

`golangci-lint`（設定在 `.golangci.yml`）啟用：standard 組（`govet`、`staticcheck`、`errcheck`、`ineffassign`、`unused`）＋ `bodyclose`、`noctx`、`errorlint`、`gosec`、`misspell`、`depguard`、`forbidigo`；formatter 用 `gofumpt`、`goimports`。不設定問題數上限，全部要修。

要略過某條 lint 時寫 `//nolint:<linter> // <理由>`，只能針對單行，理由必填。

| 規則 | 工具 |
|---|---|
| [framework/03 §1](03-module-anatomy.md#1-相依方向ci-會檢查違反即失敗) 的套件相依表（只看**直接** import） | `scripts/archcheck` |
| `platform/*` 不 import 業務模組；`kernel/*` 只用標準庫與 uuid；`testkit` 只給測試用 | `scripts/archcheck` |
| SQL 跨 schema 引用只能用 `_v` view | `scripts/archcheck` |
| 錯誤碼：格式 `<範圍>_<原因>`、程式與 `api/openapi.yaml` 的 `ErrorCode` 雙向一致；`apperr` 建構函式只能在 `domain/errors.go` 或 platform 呼叫 | `scripts/archcheck` |
| `api/openapi.yaml` 與 `api/events.yaml` 同名列舉的值一致 | `scripts/archcheck` |
| migration 檔名格式、Up／Down 區段、約束與索引的命名後綴 | `scripts/archcheck` |
| 每個 operation 有 `x-access`、`tags`、`default` 回應 | `redocly`（`redocly.yaml` 自訂規則） |
| 禁止的函式庫（[framework/01 §4](01-tech-stack.md#4-明確禁止)） | `depguard` |
| 禁止 `time.Now()` 出現在 `domain`、`app`（改用注入的 clock） | `forbidigo` |
| 禁止 `fmt.Print*`、`log.*`（用 slog）、`uuid.New`（用 `uuid.NewV7`）、`context.Background`（組裝根、測試除外） | `forbidigo` |
| 交易 callback 內禁止呼叫 Redis／HTTP client | code review 檢查清單（工具難以可靠偵測） |

archcheck 的規則要改時，同時改 `scripts/archcheck/archcheck_test.go` 與本表。

## 6. CI 關卡（`.github/workflows/ci.yml`，全部通過才能合併）

CI 用 PostgreSQL service container（port 54329）提供 `ONESHORT_TEST_POSTGRES_URL`。

1. `make generate` 後 `git diff --exit-code`（產生碼與 spec、SQL 同步）。
2. `redocly lint`（`redocly.yaml` 同時檢查 `api/openapi.yaml` 與 `api/events.yaml`）。
3. `golangci-lint`（v2.15.0）＋ `go run ./scripts/archcheck`。
4. `go test ./...`（單元）。
5. `go test -race -tags integration ./...`（整合，含 migration 往返 `up → down → up`）。
6. `go build ./cmd/oneshort` ＋ Docker image 建置。

本機用 `make check` 跑同樣的步驟（Docker image 除外）。

## 7. 完成的定義（Definition of Done）

- [ ] 行為符合 `legacy-specs/` 或已列入 [design/08](../design/08-intentional-changes-and-migration.md) 的刻意變更
- [ ] OpenAPI／events spec 已更新並重新產生
- [ ] domain 單元測試 + app 整合測試（含授權失敗與並發情境）
- [ ] 新表有約束、新列表查詢有索引並附 `EXPLAIN`
- [ ] 即時事件與通知已在 `app/events.go` 對應，GUILD 資料不會送到公開房間
- [ ] 相關 design 文件已同步（公開介面、表、事件、工作清單）
- [ ] 做了方案取捨的決策已寫 ADR
- [ ] CI 全綠
