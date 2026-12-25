---
description: 單元與整合測試、共用測試工具及提交前驗證
covers:
  - internal/testkit/
---

# 框架 08 — 測試與品質關卡

## 1. 測試金字塔

測試分兩層，用建置標籤區隔：

| 層 | 指令 | 依賴 | 什麼時候跑 |
|---|---|---|---|
| 單元測試 | `make test`（`go test ./...`） | 不需要資料庫、不碰網路；全部在數秒內跑完 | 日常開發隨時跑；CI 每次都跑 |
| 整合測試 | `make test-integration`（`go test -race -tags integration ./...`） | 真的 PostgreSQL 與 Redis（`ONESHORT_TEST_POSTGRES_URL`、`ONESHORT_TEST_REDIS_URL`，見 §3） | 合併前在 CI（GitHub Actions 的 service container）完整跑；本機用 `make db-start` 後再跑 |

整合測試檔開頭一律加 `//go:build integration`，所以不帶標籤的 `go test ./...` 只會跑單元測試，不需要另外用 `-short` 區隔。

| 層 | 測什麼 | 怎麼測 | 建置標籤 |
|---|---|---|---|
| 領域規則單元測試 | 聚合方法、狀態機、policy、席位分配、配對演算法、資料驗證 | 純函式、表格驅動；不碰 I/O | 無 |
| kernel／platform 單元測試 | 週期計算、限流演算法、錯誤對照、cookie 屬性 | 純函式 | 無 |
| 外部轉接單元測試 | Discord 等外部服務呼叫與錯誤處理 | 外部介面換成手寫 fake（見 §2） | 無 |
| 用例與查詢整合測試 | 每個用例：成功、授權失敗、驗證失敗、並發情境；鎖、約束、交易隔離、`revision` 衝突、複雜列表查詢 | 真的 PostgreSQL（`testkit.NewDB`），每個測試一個獨立資料庫 | `integration` |
| HTTP 測試 | handler 轉換、存取等級、限流、錯誤格式 | `httptest` + 真資料庫 + 完整組裝根；驗證狀態碼、header、回應 JSON 與錯誤碼 | `integration` |
| 即時測試 | outbox → Redis → gateway → WebSocket 客戶端；撤銷訂閱 | 真的 PostgreSQL + Redis（`testkit.NewRedis`） | `integration` |
| E2E | 主要使用者旅程（建訪客 → 建隊 → 申請 → 審核 → 聊天 → 升級會員） | 不在本 repo，由 API 使用端以瀏覽器測試對新 API 驗證 | — |

### 1.1 本機驗證範圍

收工與推送前，依本次工作實際改動的內容決定本機驗證範圍。第 6 節的 CI 關卡維持不變。

| 本次變更 | 本機驗證 |
|---|---|
| 只有文件 | 免跑測試 |
| 只有測試，或測試與文件 | 只需確認新增或修改的測試通過。改到整合測試也只跑該案例，免跑完整整合測試與 `make check` |
| 包含其他變更，例如正式程式、SQL 或執行設定 | 跑完整 `make check` |

用 `-run` 指定案例，搭配 `-v` 確認測試名稱與結果。例如只改到踢人的整合測試時，執行 `go test -v -race -tags integration -count=1 -run '^TestPartyKick_AuthorizationAndNotifications$' ./internal/app`。

### 1.2 整合測試逾時排查

看到 `panic: test timed out` 時，先看最早的錯誤、`running tests` 中各案例已跑多久及 goroutine 堆疊。Go 預設的 10 分鐘由同一套件的所有案例共用。[Makefile](../../Makefile) 與 [CI](../../.github/workflows/ci.yml) 都未指定 `-timeout`。CI 的 `checks` 作業另有 20 分鐘上限，涵蓋前面的檢查。

- **服務連線或建庫失敗時**，依 §3 核對隔離環境的 PostgreSQL、Redis 連線與建庫權限。延長期限無法修正連線設定。
- **單一案例長時間停在同一處時**，將 §1.1 的 `-run` 範例換成該案例名稱，保留 `-v -race -tags integration -count=1`。單跑也卡住就沿堆疊查鎖與等待條件。只在整批發生時，連同前面可能共用資源的案例一起重現。
- **最後一個案例才剛開始就逾時**，先單跑該案例。若前面的案例陸續通過，排除阻塞與環境錯誤後，再看整個套件的累計時間。

懷疑套件累計耗時超過期限時，依 §1.1 選擇範圍，只在本次隔離環境延長期限。例如用 Bash 執行下列其中一項，保留競態偵測與整合測試，CI 設定不變。

| 目的 | 指令 |
|---|---|
| 只量測 `internal/app` | `go test -v -race -tags integration -count=1 -timeout=15m ./internal/app` |
| 本次變更需要完整檢查 | `GOFLAGS="${GOFLAGS:-} -timeout=15m" make check` |

### 1.3 合併後的跨功能迴歸範例

合併同時影響快速加入與通知的變更時，可執行 [快速加入測試](../../internal/app/party_quick_join_integration_test.go) 的 `TestLobbyQuickJoin_FiltersRankAndAdmission` 與 `TestLobbyQuickJoin_NotificationCountsAndConflictReplay`，以及 [通知測試](../../internal/app/messaging_integration_test.go) 的 `TestMessaging_NotificationCreatedEndToEndOutboxToWebSocket`。`TestLobbyQuickJoin_NotificationCountsAndConflictReplay` 已自動化驗證以下組合情境：

1. 在一次性測試資料庫建立兩支即時隊伍，停用玩家與乙隊隊長的舊通知偏好，玩家先申請甲隊。
2. 玩家透過 `POST /parties/quick-join` 加入乙隊後，甲隊申請以 `ACCEPTED_ELSEWHERE` 取消，乙隊隊長收到一筆 `party.member_joined`、玩家收到一筆 `party.application_auto_cancelled`，兩個帳號房間各有一筆對應的 `notification.created` outbox 紀錄。
3. 以同一身分與篩選條件重送時回 409 `PARTY_ACTIVITY_CONFLICT`，席位、通知與 outbox 筆數均不增加。

## 2. 什麼可以用 fake、什麼不行

**原則（[ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）**：介面依 framework/03 §2.1 判斷。外部服務或時鐘依需要使用手寫 fake；**不為本模組的資料庫查詢建立假 store（`app/ports.Store`）**，資料庫行為直接由 `testkit.NewDB` 整合測試驗證。

| 依賴 | 測試用替身 | 放在哪 |
|---|---|---|
| `clock.Clock` | `testkit.NewClock()`：可手動推進 | `internal/testkit` |
| `outbox.Writer` | `outbox.Fake`：記錄寫入的事件供斷言（需要時建立） | `platform/outbox/fake.go` |
| 外部服務（Discord） | 介面 + 手寫 fake | 對應轉接檔案的 `fake.go` |

- fake 一律**手寫**，不使用 mock 產生工具（gomock、mockery、`testify/mock`），避免新增依賴，也避免測試綁死呼叫順序。

**禁止**：在驅動層 mock 資料庫或 Redis，也就是 **sqlmock、miniredis、redismock**。它們只能驗證「送出了某段 SQL／指令」，測不到鎖、約束、交易隔離、Pub/Sub 與過期行為，而這些正是整合測試要驗證的東西。需要真的資料庫行為時寫整合測試。

**分工**：單元測試負責純業務規則、`kernel`、`platform` 與外部轉接的快速回饋；用例流程、鎖、約束、並發、跨模組實際組裝（透過 `testkit.App` 用**真的模組**）由真資料庫整合測試保證。單元測試全綠不代表可以合併，CI 的整合測試也必須通過。

## 3. `internal/testkit`

只給測試 import（archcheck 會擋下非測試程式的 import）。

| 功能 | 狀態 | 說明 |
|---|---|---|
| `testkit.NewDB(t) *db.Pool` | Phase 0 | 從環境變數 `ONESHORT_TEST_POSTGRES_URL`（沒設時用本機預設連線字串）連到 PostgreSQL。第一次套用全部 migration 成為模板資料庫 `tmpl_<migration 雜湊>`；每個測試以 `CREATE DATABASE … TEMPLATE` 取得乾淨資料庫（毫秒級），測試結束自動刪除。連不上資料庫時測試**失敗**（不是略過），避免 CI 誤以為通過 |
| `testkit.NewClock()` | Phase 0 | 可手動推進的時鐘：`Set`、`Advance`；起點固定 `DefaultNow`（單元測試也用它取代 clock） |
| `testkit.SetLocalTLSEnv(t)` | 本機 HTTPS | 準備測試用環境變數與暫存憑證，供 `config.Load` 和 WSS 握手測試使用。測試結束時還原變數並清除檔案 |
| `testkit.NewTraceRecorder(t)` | Phase 7（7.3） | 回傳測試專用的 tracer 和記錄器，固定取樣並保留欄位與事件，不外送。驗證實際 OTLP 格式時另用本機接收端 |
| `testkit.NewContractChecker(t)` | Phase 7（7.2b） | 給 `httpx.MountOptions.Contract` 的 API 契約核對器。`internal/app` 的整合測試組裝一律開啟：handler 綁定的型別與路由宣告不同、綁定了沒宣告的型別，或成功回應前沒有綁定宣告的型別時，讓該測試失敗；回應以已提交的 `api/openapi.json` 驗證狀態碼、必填欄位、型別、列舉與未宣告的欄位。設定 `ONESHORT_CONTRACT_COVERAGE=<檔案>` 跑 `internal/app` 整合測試，結束時把沒有任何測試打到的路由寫入該檔（[ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md) 決策第 4 點） |
| `testkit.ContractLimitTags(routes, extra...)`、`testkit.BindingLimitTags(routes, extra...)` | Phase 7（OS-39） | 走訪路由的請求、查詢與路徑參數型別（含巢狀與 `opt.Optional`），分別列出 `contract` tag 帶上下限或 `pattern`、`binding` tag 帶上下限規則的欄位。各模組的 `http_contract_test.go` 以領域常數組出期望表比對，漏寫或多寫都會失敗（[ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md) 決策第 3 點） |
| `testkit.RequireCode(t, err, code)` | Phase 0 | 比對 `apperr` 錯誤碼 |
| `testkit.RunConcurrently(n, fn)` | Phase 0 | 同時啟動 n 個 goroutine，回傳每個的錯誤 |
| `testkit.NewRedis(t)` | Phase 1（1.1） | 用 `ONESHORT_TEST_REDIS_URL`；所有測試共用同一個 Redis，每個測試的 key 要帶隨機值（例如 UUID），不得清空整個 Redis。HTTP 測試打有 IP 限流的路由（例如 `POST /guest-sessions`）時，每次用不同的 `X-Forwarded-For`（測試設定 `TrustedProxyHops=1`），範例見 `internal/app/identity_integration_test.go` |
| `testkit.InsertSession`、`RevokeSession`、`SetSessionCharacter`、`SessionFields`、`AccountSessions` | OS-46 | 直接讀寫 Redis 內的登入 session。key 與欄位在 testkit 另寫一份，正式格式改變時測試會失敗 |
| `testkit.App(t)` | Phase 1 | 用測試資料庫組好所有模組，回傳各模組實例（`*Module`） |
| fixture 建構器 | Phase 1 起 | `fx.Member(t)`、`fx.Guest(t)`、`fx.Party(t, fx.WithKind(QUICK))`、`fx.Guild(t)`…；**只能**透過模組用例建立資料，不直接寫 SQL，確保 fixture 一定合法 |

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
- 每個寫入用例至少要有：成功路徑、授權失敗、主要驗證失敗（整合測試）；核心聚合與 policy 規則另有純函式單元測試。
- 涉及排他、名額、版本的用例，必須有並發測試：用多個 goroutine 同時呼叫，斷言只有預期數量成功、資料庫約束沒有被破壞。CI 用 `-race` 執行。
- 時間相關（閒置、過期、週期）一律用 `clock.Fake`／`testkit.Clock` 推進，不 `time.Sleep`。
- 配對演算法：使用固定黃金測試資料（`testdata/matching/*.json`）驗證輸出符合業務規則。
- 修 bug 先寫會失敗的測試，再修。
- 斷言用 `require`；錯誤比對用 `apperr` 的 `Code`，不比對訊息字串。

## 5. Lint 與架構檢查

`golangci-lint`（設定在 `.golangci.yml`）啟用：standard 組（`govet`、`staticcheck`、`errcheck`、`ineffassign`、`unused`）＋ `bodyclose`、`noctx`、`errorlint`、`gosec`、`misspell`、`depguard`、`forbidigo`；formatter 用 `gofumpt`、`goimports`。不設定問題數上限，全部要修。

要略過某條 lint 時寫 `//nolint:<linter> // <理由>`，只能針對單行，理由必填。

| 規則 | 工具 |
|---|---|
| 跨模組只能 import 對方主套件（不得 import 對方 `sqlcgen` 或其他子套件）；`domain/` 子套件維持純淨；業務模組不 import 組裝根 | `scripts/archcheck` |
| Gin 只能用在業務模組主套件的 `http.go`／`http_<資源>.go`、`platform/httpx` 與組裝根（測試檔除外） | `scripts/archcheck` |
| `internal/party` 主套件的非測試檔只允許套件函式 `insertMember` 引用 `.InsertMember`。以語法樹檢查名稱，成員鎖與隊聊起點另由整合測試驗證 | `scripts/archcheck` |
| `platform/*` 不 import 業務模組；`kernel/*` 與 `events` 維持純淨；`testkit` 只給測試用 | `scripts/archcheck` |
| 掃描 db/queries 下可辨識的跨 schema 引用，檢查名稱的 `_v` 後綴。仍須人工確認為公開 view 且只讀 | `scripts/archcheck` |
| 檢查可辨識的錯誤碼格式；業務模組只能在 `errors.go` 或 `domain/errors.go` 宣告錯誤，同模組內同一個錯誤碼只能宣告一次 | `scripts/archcheck` |
| migration 檔名格式、Up／Down 區段、約束與索引的命名後綴 | `scripts/archcheck` |
| 禁止的函式庫（[framework/01 §4](01-tech-stack.md#4-明確禁止)） | `depguard` |
| 禁止 `time.Now()` 出現在業務模組（改用注入的 clock；測試檔除外，新增模組時把模組名加進 `.golangci.yml` 的路徑清單） | `forbidigo` |
| 禁止 `fmt.Print*`、`log.*`（用 slog）、`uuid.New`（用 `uuid.NewV7`）、`context.Background`（組裝根、測試除外） | `forbidigo` |
| HTTP handler 不含業務判斷、寫入一律經用例單一交易、交易 callback 內禁止呼叫 Redis／HTTP client | code review 檢查清單（詳見 [module-boundaries](../../.claude/skills/module-boundaries/SKILL.md)） |

**人工審查與整合測試**。依 [framework/03](03-module-anatomy.md) 核對組裝方法的呼叫者、實際 SQL 使用的交易及授權時點。交易測試涵蓋 callback 成功但提交失敗、重試成功與重試耗盡。確認失敗回傳零值，成功只回傳最後一次結果。共用交易測試可集中驗證重試機制，用例另驗證結果處理。

身分與非同步時序的回歸案例要涵蓋「入口看到的狀態已過時」：通知異動使用撤銷／過期的 Principal；即時撤銷使用尚未送出的私密事件，並驗證重新訂閱不能恢復舊事件。重新同步以受控阻塞的 resolver 驗證接收迴圈仍可處理事件、重疊批次與關機會取消工作，不能只驗證恢復成功後的結果。

archcheck 的規則要改時，同時改 `scripts/archcheck/archcheck_test.go` 與本表。模組邊界重構時的逐項驗證清單見 [module-boundaries §5](../../.claude/skills/module-boundaries/SKILL.md#5-用證據驗證調整)。

## 6. CI 關卡（`.github/workflows/ci.yml`，全部通過才能合併）

CI 用 PostgreSQL service container（port 54329）提供 `ONESHORT_TEST_POSTGRES_URL`。下列關卡在 `ci.yml` 的 `checks` job；image 建置與 Trivy 在 `image` job，gitleaks、actionlint／zizmor 各自一個 job（[12 §8](12-security-testing.md#8-ci-規劃)）。golangci-lint 在 CI 以 `install-mode: goinstall` 用 `go.mod` 的 Go 版本從原始碼建置。

1. `make check-generated`：以相同版本的 sqlc 在空白暫存目錄產生，逐檔比較工作目錄中的 `sqlcgen` 路徑與內容，涵蓋缺少、修改與多餘檔案；檢查不改動工作目錄，不受非產生碼的未提交修改或 staging 狀態影響。
2. `make check-contract`：由 Go 程式碼重新產生 API 契約，與已提交的 `api/openapi.json` 逐位元組比較；路由缺少型別宣告或型別無法對應時也在這裡失敗（[ADR-DRAFT-35](../adr/ADR-DRAFT-35-contract-export.md)）。
3. `golangci-lint`（v2.15.0）＋ `go run ./scripts/archcheck`。
4. `go test -race -tags integration ./...`（涵蓋沒有 build tag 的單元測試與整合測試；GitHub Actions 以 service container 提供 PostgreSQL；含 migration 往返 `up → down → up`）。
5. Docker image 建置（`image` job；同時驗證 `./cmd/oneshort` 能編譯）。

本機依 [§1.1](#11-本機驗證範圍) 決定驗證範圍。完整的 `make check` 包含產生碼檢查、API 契約檢查、lint／archcheck、單元與整合測試。需要更新產生碼時執行 `make generate`，先在空白暫存目錄完整產生成功，再同步限定的 `sqlcgen` 目錄，包含移除已不再產生的檔案。產生失敗不改動既有產生碼。編譯與 Docker image 建置另外由 CI 執行。

資安相關的必過關卡（govulncheck、gitleaks、Semgrep、Trivy、CodeQL、動態掃描、濫用情境測試）與 AI 審查見 [12 資安測試與合併前關卡](12-security-testing.md#8-ci-規劃)。

## 7. 完成的定義（Definition of Done）

- [ ] 涉及模組邊界時，已依 framework/03 §1 與本文件 §5 核對變更路徑和未自動涵蓋的規則
- [ ] 行為符合 design 文件的業務規則附錄，或已列入 [design/08](../design/08-confirmed-decisions.md) 的已確認決策
- [ ] 領域規則單元測試 + 用例整合測試（成功、授權失敗、驗證失敗、並發情境）
- [ ] 新表有約束、新列表查詢有索引並附 `EXPLAIN`
- [ ] 即時事件與通知已在 `events.go` 對應，GUILD 資料不會送到公開房間
- [ ] 相關 design 文件已同步（公開介面、表、事件、工作清單）
- [ ] 做了方案取捨的決策已寫 ADR
- [ ] CI 全綠
