# 框架 08 — 測試與品質關卡

## 1. 測試金字塔

| 層 | 測什麼 | 怎麼測 | 建置標籤 |
|---|---|---|---|
| domain 單元測試 | 聚合方法、狀態機、policy、席位分配、配對演算法、模板驗證 | 純函式、表格驅動；不碰 I/O | 無 |
| kernel／platform 單元測試 | 週期計算、限流演算法、錯誤對照、cookie 屬性 | 純函式 | 無 |
| app 整合測試 | 每個用例：成功、授權失敗、主要驗證失敗、並發情境 | 真的 PostgreSQL（testcontainers），每個測試一個獨立資料庫 | `integration` |
| store 整合測試 | 複雜查詢（列表篩選、分頁、歷史） | 同上 | `integration` |
| HTTP 測試 | handler 轉換、存取等級、錯誤格式 | `httptest` + 真資料庫，每模組少量 | `integration` |
| 即時測試 | outbox → Redis → gateway → WebSocket 客戶端；撤銷訂閱 | testcontainers（PostgreSQL + Redis） | `integration` |
| 契約測試 | 每個 operation 都有實作（編譯期）；回應符合 spec | 中介層在測試模式驗證回應 | `integration` |
| E2E | 主要使用者旅程（建訪客 → 建隊 → 申請 → 審核 → 聊天 → 升級會員） | 前端 repo 的 Playwright 對新 API | 前端 repo |

## 2. 不使用 mock 資料庫

- **禁止** sqlmock、miniredis、redismock。資料庫與 Redis 行為（鎖、約束、交易隔離）就是要測的東西。
- 外部服務（Discord、Telegram、S3、OCR）用介面 + fake 實作，放在各 adapter 套件的 `fake.go`。
- 跨模組依賴在 app 測試中用**真的模組**（透過 `testkit` 組裝），不 mock 其他模組的 API。

## 3. `platform/testkit`

| 功能 | 說明 |
|---|---|
| `testkit.Postgres(t)` | 每個測試 package 只啟動一個容器；第一次套用全部 migration 成為模板資料庫；每個測試以 `CREATE DATABASE … TEMPLATE` 取得乾淨資料庫（毫秒級） |
| `testkit.Redis(t)` | 共用容器，每個測試用不同 key prefix |
| `testkit.App(t)` | 用測試資料庫組好所有模組，回傳各模組的 app service 與 API |
| `testkit.Clock` | 可手動推進的時鐘 |
| fixture 建構器 | `fx.Member(t)`、`fx.Guest(t)`、`fx.Party(t, fx.WithKind(QUICK))`、`fx.Guild(t)`…；**只能**透過 app 用例建立資料，不直接寫 SQL，確保 fixture 一定合法 |

## 4. 撰寫規則

- 測試命名：`Test<用例>_<情境>`，例如 `TestReviewApplication_RejectsInactiveApplicant`。
- 每個寫入用例至少要有：成功、授權失敗、一個主要驗證失敗。
- 涉及排他、名額、版本的用例，必須有並發測試：用多個 goroutine 同時呼叫，斷言只有預期數量成功、資料庫約束沒有被破壞。CI 用 `-race` 執行。
- 時間相關（閒置、過期、週期）一律用 `testkit.Clock` 推進，不 `time.Sleep`。
- 配對演算法：搬遷時從舊系統匯出的輸入輸出作為黃金測試（`testdata/matching/*.json`），新實作輸出必須完全相同。
- 修 bug 先寫會失敗的測試，再修。
- 斷言用 `require`；錯誤比對用 `apperr` 的 `Code`，不比對訊息字串。

## 5. Lint 與架構檢查

`golangci-lint` 啟用：`govet`、`staticcheck`、`errcheck`、`ineffassign`、`unused`、`gosec`、`bodyclose`、`noctx`、`errorlint`、`depguard`、`forbidigo`、`gofumpt`、`goimports`。

| 規則 | 工具 |
|---|---|
| [framework/03 §1](03-module-anatomy.md#1-相依方向ci-會檢查違反即失敗) 的套件相依表 | `scripts/archcheck`（以 `go list -f '{{.ImportPath}} {{join .Imports " "}}'` 檢查**直接** import，不看遞移相依）＋ `depguard` |
| `api/openapi.yaml` 與 `api/events.yaml` 同名列舉的值一致 | `scripts/archcheck` |
| 禁止的函式庫（[framework/01 §4](01-tech-stack.md#4-明確禁止)） | `depguard` |
| 禁止 `time.Now()` 出現在 `domain`、`app`（改用注入的 clock） | `forbidigo` |
| 禁止 `fmt.Print*`、`log.*`（用 slog） | `forbidigo` |
| SQL 跨 schema 引用只能用 `_v` view | `scripts/archcheck` |
| 交易 callback 內禁止呼叫 Redis／HTTP client | code review 檢查清單（工具難以可靠偵測） |

## 6. CI 關卡（全部通過才能合併）

1. `make generate` 後 `git diff --exit-code`（產生碼與 spec、SQL 同步）。
2. `redocly lint api/openapi.yaml api/events.yaml`。
3. `golangci-lint run` + `scripts/archcheck`。
4. `go test ./...`（單元）。
5. `go test -race -tags integration ./...`（整合，GitHub Actions 內建 Docker）。
6. Migration 往返：空資料庫 `up → down → up`。
7. `go build ./cmd/oneshort` + Docker image 建置。

資安相關的必過關卡（govulncheck、gitleaks、Semgrep、Trivy、CodeQL、動態掃描、濫用情境測試）與 AI 審查見 [14 資安測試與合併前關卡](14-security-testing.md#8-ci-規劃)。

## 7. 完成的定義（Definition of Done）

- [ ] 行為符合 `legacy-specs/` 或已列入 [design/08](../design/08-intentional-changes-and-migration.md) 的刻意變更
- [ ] OpenAPI／events spec 已更新並重新產生
- [ ] domain 單元測試 + app 整合測試（含授權失敗與並發情境）
- [ ] 新表有約束、新列表查詢有索引並附 `EXPLAIN`
- [ ] 即時事件與通知已在 `app/events.go` 對應，GUILD 資料不會送到公開房間
- [ ] 相關 design 文件已同步（公開介面、表、事件、工作清單）
- [ ] 做了方案取捨的決策已寫 ADR
- [ ] CI 全綠
