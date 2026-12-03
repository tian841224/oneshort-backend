# 框架 08 — 測試與品質關卡

## 1. 測試金字塔

測試分兩層，用建置標籤區隔：

| 層 | 指令 | 依賴 | 什麼時候跑 |
|---|---|---|---|
| 單元測試 | `make test`（`go test ./...`） | 不需要資料庫、不碰網路；全部在數秒內跑完 | 日常開發隨時跑；CI 每次都跑 |
| 整合測試 | `make test-integration`（`go test -race -tags integration ./...`） | 真的 PostgreSQL（`ONESHORT_TEST_POSTGRES_URL`，見 §3；Phase 2 起加 Redis） | 合併前在 CI（GitHub Actions 的 service container）完整跑；本機用 `make db-start` 後再跑 |

整合測試檔開頭一律加 `//go:build integration`，所以不帶標籤的 `go test ./...` 只會跑單元測試，不需要另外用 `-short` 區隔。

| 層 | 測什麼 | 怎麼測 | 建置標籤 |
|---|---|---|---|
| domain 單元測試 | 聚合方法、狀態機、policy、席位分配、配對演算法、模板驗證 | 純函式、表格驅動；不碰 I/O | 無 |
| kernel／platform 單元測試 | 週期計算、限流演算法、錯誤對照、cookie 屬性 | 純函式 | 無 |
| app 單元測試 | 每個用例的業務分支：授權失敗、驗證失敗、狀態不允許、成功時產生的領域事件與回傳 View | store、其他模組 API、TxRunner、outbox、clock 換成手寫 fake（見 §2） | 無 |
| app 整合測試 | 每個用例：成功、並發情境；以及只有真資料庫才測得到的行為（鎖、約束、交易隔離、`revision` 衝突） | 真的 PostgreSQL（`testkit.NewDB`），每個測試一個獨立資料庫 | `integration` |
| store 整合測試 | 複雜查詢（列表篩選、分頁、歷史） | 同上 | `integration` |
| HTTP 測試 | handler 轉換、存取等級、錯誤格式 | `httptest` + 真資料庫 + 完整組裝根，每模組少量；回應一律過 `testkit.RequireMatchesContract` | `integration` |
| 即時測試 | outbox → Redis → gateway → WebSocket 客戶端；撤銷訂閱 | 真的 PostgreSQL + Redis（Phase 2 加 `testkit.NewRedis`） | `integration` |
| 文件一致性測試 | 掛載的路由與 `api/openapi.yaml` 一一對應（method、路徑、`x-access`、`x-status: unreleased` 不掛載）；回應符合文件；事件 payload 與 `api/events.yaml` 一致 | `TestRoutesMatchAPIDoc`（`testkit.RequireRoutesMatchDoc`）＋ `testkit.RequireMatchesContract`（回應）＋ `internal/events` 的 `TestPayloadsMatchEventsDoc` | 路由：`integration`；事件：無 |
| E2E | 主要使用者旅程（建訪客 → 建隊 → 申請 → 審核 → 聊天 → 升級會員） | 前端 repo 的 Playwright 對新 API | 前端 repo |

## 2. 什麼可以用 fake、什麼不行

**可以**：在介面層換成手寫 fake，讓單元測試不需要資料庫。

| 依賴 | 單元測試用 | 放在哪 |
|---|---|---|
| 本模組 store | 記憶體 fake，實作 `app/ports.Store`（見 [03 §2.4](03-module-anatomy.md#24-app用例)） | 本模組 `app/storefake_test.go` |
| 其他模組的 API（`party.API` 等） | 只實作用到的方法的 fake | 呼叫端模組的 `_test.go` |
| `db.TxRunner` | `db.FakeTxRunner`：直接執行 callback，不開交易（第一個需要的寫入用例單元測試建立） | `platform/db/fake.go` |
| `outbox.Writer` | `outbox.Fake`：記錄寫入的事件供斷言（outbox 實作時一併建立） | `platform/outbox/fake.go` |
| `clock.Clock` | `testkit.NewClock()`：可手動推進 | `internal/testkit` |
| 外部服務（Discord、Telegram） | 介面 + fake | 各 adapter 套件的 `fake.go` |

- fake 一律**手寫**，不使用 mock 產生工具（gomock、mockery、`testify/mock`），避免新增依賴，也避免測試綁死呼叫順序。
- store fake 的錯誤行為要跟真的 store 一致：找不到時回 domain 的 NotFound 錯誤、`revision` 不符時回同一個衝突錯誤。真的 store 的這些行為由 store 整合測試保證。

**禁止**：在驅動層 mock 資料庫或 Redis，也就是 **sqlmock、miniredis、redismock**。它們只能驗證「送出了某段 SQL／指令」，測不到鎖、約束、交易隔離、Pub/Sub 與過期行為，而這些正是整合測試要驗證的東西。需要真的資料庫行為時寫整合測試。

**分工**：單元測試負責業務分支的覆蓋率與開發速度；鎖、約束、並發、跨模組實際組裝（透過 `testkit.App` 用**真的模組**）只由整合測試保證。單元測試全綠不代表可以合併，CI 的整合測試也必須通過。

## 3. `internal/testkit`

只給測試 import（archcheck 會擋下非測試程式的 import）。

| 功能 | 狀態 | 說明 |
|---|---|---|
| `testkit.NewDB(t) *db.Pool` | Phase 0 | 從環境變數 `ONESHORT_TEST_POSTGRES_URL`（沒設時用本機預設連線字串）連到 PostgreSQL。第一次套用全部 migration 成為模板資料庫 `tmpl_<migration 雜湊>`；每個測試以 `CREATE DATABASE … TEMPLATE` 取得乾淨資料庫（毫秒級），測試結束自動刪除。連不上資料庫時測試**失敗**（不是略過），避免 CI 誤以為通過 |
| `testkit.NewClock()` | Phase 0 | 可手動推進的時鐘：`Set`、`Advance`；起點固定 `DefaultNow`（單元測試也用它取代 clock） |
| `testkit.RequireCode(t, err, code)` | Phase 0 | 比對 `apperr` 錯誤碼 |
| `testkit.RunConcurrently(n, fn)` | Phase 0 | 同時啟動 n 個 goroutine，回傳每個的錯誤 |
| `testkit.RequireMatchesContract(t, req, status, header, body)` | Phase 0 | 用 `api/openapi.yaml` 驗證 HTTP 回應；`RequireMatchesSpec`／`MatchSpec` 是對指定文件驗證的版本（testkit 自己的測試用） |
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

`ONESHORT_TEST_POSTGRES_URL` 沒設時預設就是上面這個本機連線字串（`ONESHORT_TEST_REDIS_URL` 同理預設本機 Redis），所以本機通常不用設；CI 明確設定。連不上資料庫時測試失敗，不會略過。有 Docker 時也可以用 `deploy/compose.local.yaml`，連線字串相同。

## 4. 撰寫規則

- 測試命名：`Test<用例>_<情境>`，例如 `TestReviewApplication_RejectsInactiveApplicant`。
- 每個寫入用例至少要有：授權失敗、一個主要驗證失敗（單元測試）；成功路徑（整合測試，單元測試也可以有）。
- 涉及排他、名額、版本的用例，必須有並發測試：用多個 goroutine 同時呼叫，斷言只有預期數量成功、資料庫約束沒有被破壞。CI 用 `-race` 執行。
- 時間相關（閒置、過期、週期）一律用 `clock.Fake`／`testkit.Clock` 推進，不 `time.Sleep`。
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
| Gin 只出現在 `httpapi`、`platform/httpx`、組裝根；app 不 import `net/http`、`platform/httpx` | `scripts/archcheck` |
| 禁止的函式庫（[framework/01 §4](01-tech-stack.md#4-明確禁止)） | `depguard` |
| 禁止 `time.Now()` 出現在 `domain`、`app`（改用注入的 clock） | `forbidigo` |
| 禁止 `fmt.Print*`、`log.*`（用 slog）、`uuid.New`（用 `uuid.NewV7`）、`context.Background`（組裝根、測試除外） | `forbidigo` |
| 交易 callback 內禁止呼叫 Redis／HTTP client | code review 檢查清單（工具難以可靠偵測） |

archcheck 的規則要改時，同時改 `scripts/archcheck/archcheck_test.go` 與本表。

## 6. CI 關卡（`.github/workflows/ci.yml`，全部通過才能合併）

CI 用 PostgreSQL service container（port 54329）提供 `ONESHORT_TEST_POSTGRES_URL`。下列關卡在 `ci.yml` 的 `checks` job；image 建置與 Trivy 在 `image` job，gitleaks、actionlint／zizmor 各自一個 job（[12 §8](12-security-testing.md#8-ci-規劃)）。golangci-lint 在 CI 以 `install-mode: goinstall` 用 `go.mod` 的 Go 版本從原始碼建置。

1. `make generate` 後 `git diff --exit-code`（sqlc 產生碼與 migration、SQL 同步）。
2. `redocly lint`（`redocly.yaml` 同時檢查 `api/openapi.yaml` 與 `api/events.yaml`）。
3. `golangci-lint`（v2.15.0）＋ `go run ./scripts/archcheck`。
4. `go test ./...`（單元，不需要資料庫）。
5. `go test -race -tags integration ./...`（整合，GitHub Actions 以 service container 提供 PostgreSQL；含 migration 往返 `up → down → up`）。
6. `go build ./cmd/oneshort` ＋ Docker image 建置。

本機用 `make check` 跑同樣的步驟（Docker image 除外）。

資安相關的必過關卡（govulncheck、gitleaks、Semgrep、Trivy、CodeQL、動態掃描、濫用情境測試）與 AI 審查見 [12 資安測試與合併前關卡](12-security-testing.md#8-ci-規劃)。

## 7. 完成的定義（Definition of Done）

- [ ] 行為符合 design 文件的業務規則附錄，或已列入 [design/08](../design/08-intentional-changes-and-migration.md) 的刻意變更
- [ ] `api/openapi.yaml`／`api/events.yaml` 文件已與程式碼同步更新（比對測試通過）
- [ ] domain 單元測試 + app 單元測試（授權失敗、驗證失敗）+ app 整合測試（成功、並發情境）
- [ ] 新表有約束、新列表查詢有索引並附 `EXPLAIN`
- [ ] 即時事件與通知已在 `app/events.go` 對應，GUILD 資料不會送到公開房間
- [ ] 相關 design 文件已同步（公開介面、表、事件、工作清單）
- [ ] 做了方案取捨的決策已寫 ADR
- [ ] CI 全綠
