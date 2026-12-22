# 框架 10 — 細部慣例（避免各工作階段寫法漂移）

這份文件定下「規則沒寫、但每個人都會各自決定」的細節。遇到這裡沒列的選擇，**照 [14 參照索引](14-reference-index.md) 裡現有程式碼的寫法**，並把新慣例補進這份文件（與程式碼同一個 PR）。

## 1. 語言

| 對象 | 語言 |
|---|---|
| Go 識別字、log 的欄位名（例如 `request_id`）、`problem+json` 的 `title`（標準 HTTP 狀態名稱） | 英文 |
| 程式碼與設定檔的註解、log 訊息（slog 的 msg） | 台灣繁體中文（2026-12-03 Tian 決定，方便閱讀）；Go doc comment 仍以識別字名稱開頭，例如 `// Build 建立所有模組…` |
| commit message、PR 標題 | type 與 scope 英文，描述與內文台灣繁體中文（見 §9） |
| 所有錯誤訊息（`apperr` 的 `Message`、`errors[].message`、Go 內部 error 字串 `fmt.Errorf`／`errors.New`、`scripts/archcheck` 違規訊息）、OpenAPI 的 summary/description | 繁體中文（台灣用語）；程式識別字與環境變數保留英文名稱 |
| docs/、ADR、progress log、PR 內文 | 繁體中文 |

每個手寫的程式碼與設定檔開頭都要有一段白話的用途說明：這個檔案做什麼、什麼時候會用到。

程式碼、設定檔、SQL、log 與字串裡**只寫功能本身**（2026-12-03／2026-12-04 Tian 決定）：
- 禁止寫開發進度、roadmap 編號、Phase、「之後會加入」或其他計畫說明；這些只記在 `docs/`（roadmap、progress log、design）。
- 禁止在註解中引用參考文件、章節或決策編號（例如 `docs/framework/03 §2.4`、`design/02`、`ADR-DRAFT-14`、`C50`），也禁止使用規範流程的步驟編號或用語（例如 `// 0.`、`// 1–3.`、`// 4.`、「八步驟」「步驟一」）。
- 所有註解只能描述該段程式碼本身的功能、前置條件、約束或業務行為，不要解釋它「省掉了哪個文件步驟」或「依哪份文件實作」。
Go 套件的第一個檔案寫在 `// Package xxx ...` doc comment 裡；同套件其他檔案寫在 `package` 之前、中間空一行（`// 用途：...`），避免變成套件說明。
產生碼（`sqlcgen/`）與不能寫註解的格式（JSON、go.sum）除外；sqlc 會把 `db/queries` 的註解複製到產生碼，所以查詢註解也用中文。migration 的註解裡不能出現完整的 goose 標記文字（`+goose` 加指令），goose 會把它當成標記而解析失敗。

## 2. 檔案與型別放置

模組預設為單一扁平 Go package（`internal/<模組>`，見 [03 模組結構](03-module-anatomy.md) 與 [ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)），依變更原因分檔。下表提供命名範例，合併、分檔及拆套件依 framework/03 §1.2 判斷。

| 東西 | 放哪裡 | 命名 |
|---|---|---|
| 模組入口、建構函式、跨模組消費端小介面、對外方法 | `<模組>.go` | `New(Deps)`、`Wire(...)`（有雙向依賴時） |
| 領域聚合、不變量、領域事件 | `domain.go`（需要強制封裝時必須拆為 `domain/` 子套件） | 聚合欄位不匯出；純函式／方法 |
| 權限與種類差異規則 | `policy.go`（或 `domain/policy.go`） | 主套件用 `can<動作>`，拆出 `domain/` 時匯出為 `Can<動作>`、`PartyPolicy` |
| 錯誤 | 每個業務套件至多一份 `errors.go`，依 [framework/03 §2.2](03-module-anatomy.md) 歸屬 | `Err<原因>`；碼 `<模組>_<原因>` |
| 寫入用例 | 依功能群組分檔（例如 `application.go`、`membership.go`、`seed.go`） | 動詞開頭 PascalCase（例如 `ReviewApplication`） |
| 唯讀查詢 | `query.go`（簡單模組可直接寫在 `<模組>.go` 或 `http.go` 呼叫） | `Get`／`Find`／`List`／`Count`／`Has` |
| 資料存取封裝（聚合重建、約束錯誤轉換） | `store.go`（unexported helper） | 見 §3 |
| 領域事件 → 通知／即時事件 | `events.go`（唯一一處） | `publish` |
| HTTP 路由、handler、request／response struct | `http.go`；超過約 300 行時依資源拆成 `http_<資源>.go` | `Routes()`、`handle<動作>` |
| 排程工作 | `jobs.go`（沒有工作的模組不建） | `Jobs()` |
| sqlc 查詢 | `db/queries/<模組>/<主題>.sql`（產生到 `internal/<模組>/sqlcgen/`） | 見 §3 |
| 外部服務轉接（Telegram、Discord） | `internal/<模組>/<服務名>/`（或同模組檔案），假實作放 `fake.go` | 介面 + 正式實作 + 手寫 fake |

**驗證單一來源**：HTTP `binding` tag 只驗證傳輸格式（必填、型別、UUID、長度上限）；業務列舉在 `http.go` 邊界呼叫領域型別的 `Parse*` 轉成強型別（不在 `binding:"oneof=..."` 重複寫死列舉值），模組方法一律收領域型別並在入口以 `.Valid()` 防禦。

## 3. 方法命名

接收者、公開方法的呼叫者與選用 `InTx` 後綴的條件，依 framework/03 §1.3、§2.1。

| 層 | 讀取 | 上鎖讀取 | 寫入 |
|---|---|---|---|
| sqlc 查詢、store | `Get<X>`（必須存在，不在就回 domain 的 NotFound）、`Find<X>`（可能不在，回 `(值, found, err)`）、`List<X>`、`Count<X>`、`Has<X>` | `Get<X>ForUpdate`、`Get<X>ForShare` | `Insert<X>`、`Update<X>`、`Upsert<X>`、`Delete<X>`；整個聚合用 `Save<聚合>` |
| 跨模組方法（模組匯出方法／消費端介面） | `Get…`（不能用時回 apperr，呼叫方原樣傳遞）、`Find…`（`(值, found, err)`，呼叫方自己決定錯誤）、`List…`、`Count…`、`Has…`；參數 `db.Querier` | `Lock…`；參數 `db.Tx` | 任意動詞；參數 `db.Tx` |

## 4. 錯誤

- 宣告寫法見 `internal/catalog/errors.go`：用套件層級變數宣告，`var ErrX = apperr.<Kind>("<模組>_<原因>", "中文訊息")`。
- **403 還是 404**：
  - 「看得到這個資源嗎」的檢查回 `NotFound`。例如非成員看公會隊伍，就是要隱藏它的存在。
  - 「看得到，但不能做這件事」回 `Forbidden`。
  - 業務規則附錄明確要求 403 的情況照附錄。
- 要補充內部原因用 `ErrX.WithCause(err)`，要補欄位用 `ErrX.WithFields(...)`。不要建立新的 `apperr.Error`。
- 錯誤碼格式為 `<範圍>_<原因>`。同一模組內每個碼只宣告一次，跨套件沿用原錯誤。archcheck 的檢查範圍見 framework/08 §5。
- **用到再寫（YAGNI）**：新的錯誤分類（`apperr.Kind`）、建構函式與平台錯誤碼，等第一個實際呼叫端出現時再新增，不預先宣告。

## 5. API 與事件

- 列表回應 struct 名稱 `<名詞>List`，固定 `{items, next_cursor}`；參照資料也一樣，只是 `next_cursor` 永遠是 `null`。
- Go 路由路徑用 Gin 語法（`:partyId`）；request struct 名稱 `<用例小寫開頭>Request`／`URI`／`Query`，例如 `reviewApplicationRequest`。
- 同一路由的成功回應只有一種狀態碼會換發 session，其餘狀態保持原身分時，搭配 `SessionChanged: true` 和 `SessionChangedStatus` 指定該狀態碼。
- 要求精確欄位名與唯一鍵的請求使用 `httpx.BindStrictJSON` 驗證完整 body。只在 struct 的 `UnmarshalJSON` 方法檢查單一物件，無法偵測尾端的第二份 JSON。 對允許擴充欄位的外部 Telegram 更新使用 `httpx.BindWebhookJSON`，同樣拒絕重複鍵及第二份 JSON，驗證失敗不回顯外部欄位。
- 需要重新核對資源權限才能重放回應的寫入路由，以 `AuthorizeReplay` 宣告唯讀檢查。沿用模組的 domain policy，只回傳錯誤，不重跑寫入或輸出回應。原請求仍在交易內獨立授權。
- 即時事件型別放在 `internal/events`（Phase 2 用到時建立），struct 名稱為事件類型的 PascalCase（例如 `party.member_joined` → `PartyMemberJoined`），欄位使用 `snake_case` `json` tag。
- 不為尚未實作的功能預先建立空殼路由、空殼套件或未使用的型別（YAGNI）。

## 6. 資料庫

- migration 檔名：`<UTC 時間戳 YYYYMMDDHHMMSS>_<snake_case>.sql`，用 goose CLI 產生（指令見 [01 §3](01-tech-stack.md#3-開發工具版本鎖在-toolsgomod-或-makefile)；時間戳避免平行分支撞號）。
- 約束與索引命名：`<表>_<欄位或用途>_<後綴>`，後綴表與範例見 [04 §5.4](04-data-and-transactions.md#54-用約束取代程式檢查)。每個約束都要具名（archcheck 檢查）。
- 一個 Phase 新增的 schema 放在該 Phase 自己的 migration，**不修改**已合併的 baseline。
- platform 元件需要 SQL 時也用 sqlc：查詢放 `db/queries/platform/<主題>.sql`，`sqlc.yaml` 加一個區塊輸出到 `internal/platform/<元件>/sqlcgen`（範例：scheduler 的 `job_runs.sql`）。不在 platform 程式中寫 SQL 字串，`internal/testkit` 與 migration 測試除外。
- 只建資料表、還沒有 store 的 schema，約束的整合測試放 `db/migrations/<schema>_integration_test.go`：每個情境在一個最後 rollback 的交易內寫入違規資料，用 `db.Is…Violation(err, "約束名")` 確認是被哪個約束擋下（參照 `db/migrations/identity_integration_test.go`）。

## 6.1 記憶體上限與連線逾時

- 程序內記憶體快取、限流／節流降級表與防重放表，一律設定明確的項目上限（bounded capacity）與節流清理機制，不得讓 map 隨外部輸入無界成長，也不得在持鎖期間每次請求全表 O(N) 掃描。
- 計數仍在使用中的連線時，容量滿應拒絕新增，不得淘汰活躍項目而遺忘計數；Redis 降級恢復後必須重新登記存活租約，拒絕分支也要保留 key 的到期時間。
- 新增會解析網站身分的 HTTP 或 WebSocket 入口時，共用既有 session 解析防洪；同時連線數不能取代解析前的請求限流。長存連線也必須定期重驗 session，不能只依賴撤銷廣播或活動延展。 Telegram webhook 只驗證伺服器密鑰及指定的私訊來源，未採用網站身分。
- 背景健康檢查、交易／連線收尾（`Rollback`、`Close`）與外部 HTTP 呼叫一律設定明確的 client 端逾時；攜帶憑證（如 OAuth secret、Bearer token）的 HTTP client 必須關閉自動重導（`CheckRedirect` 回傳 `http.ErrUseLastResponse`）。

## 6.2 排程時間

需要在整分以外固定秒數執行的排程工作，保留五欄 `Cron` 並指定 `CronSecond`。正常執行與補跑使用同一個 `scheduled_for`，見 [ADR-DRAFT-31](../adr/ADR-DRAFT-31-daily-online-peak.md)。

## 7. 日誌

- 每個模組的 logger 由 `New(Deps)` 加上 `slog.String("module", "<名稱>")` 後存於 `Module`。
- 不可記入日誌的欄位需一併檢查資料庫日誌。註冊帳號與玩家代碼撞號時，在交易內確認占用並回傳業務錯誤，保留唯一索引。範例見 [ADR-DRAFT-45](../adr/ADR-DRAFT-45-player-code-lock.md)。
- 固定欄位名：`request_id`、`account_id`、`module`、`job`、`scheduled_for`、`duration_ms`、`error`。
- 層級規則見 [09 §2](09-operations.md#2-日誌slog-json)。用例成功不記 log（access log 已記）；只記「業務上值得留紀錄的事」，例如 seed 完成。
- OTLP 日誌與追蹤只送出 [11 §2](11-observability.md#2-統一標籤所有訊號都必須帶) 列出的欄位。新增外送欄位時，以接收端收到的內容驗證，避免把原始網址、SQL、錯誤原文與個資送出。

## 8. 測試

- 本機依 [framework/08 §1.1](08-testing-and-quality.md#11-本機驗證範圍) 驗證。只改測試或同時改測試與文件時，只跑新增或修改的案例。純文件免跑測試。
- 檔名：
  - 單元測試 `<檔名>_test.go`
  - 整合測試 `<主題>_integration_test.go`，第一行 `//go:build integration`
  - 整合測試一律用外部測試套件（`package <套件>_test`）
- 函式名：`Test<用例或函式>_<情境>`。情境用英文動詞片語，例如 `TestReviewApplication_RejectsInactiveApplicant`。
- 斷言：
  - 只用 `require`。
  - 錯誤一律用 `testkit.RequireCode(t, err, ErrX.Code)` 比對錯誤碼，不比對訊息。
  - HTTP 測試驗證狀態碼、header、回應 JSON 結構與 `problem+json` 錯誤碼。
- 表格測試：`cases := map[string]…` 或 `[]struct{…}`，並用 `t.Run` 執行。
- 同一用例的案例優先放在既有測試檔。純規則用單元測試，整合測試保留實際 HTTP 回應、交易、通知與跨模組結果。共用準備步驟時，各案例的資料和斷言仍須獨立。
- 並發：用 `testkit.RunConcurrently(n, fn)`，斷言成功的數量與資料庫最終狀態。
- 時間：用 `testkit.NewClock()` 推進時間，不用 `time.Sleep` 等業務時間。
- 公會與隊伍測試只需要一般會員時，用 `identityServer.member` 在獨立測試資料庫直接寫入會員，再透過 `identity.CreateDevSession` 免 PIN 登入。測試伺服器的路由與環境設定維持原樣。需要測試快速登入時，透過 HTTP 用 `quickLoginMember` 建立有 PIN 的新會員，用 `loginExistingMember` 登入既有會員或示範帳號。

## 9. Git 與 PR

- 一個 roadmap 項目 = 一個分支 = 一個 PR。
- 同一時間只開一個 PR：一個 PR 合併前不開下一個，期間的新修改都加在開著的那個 PR 上。
- 分支名：`feat/<階段>.<項目>-<kebab>`，例如 `feat/1.3-guest-sessions`。AI 工作階段若被指定了分支名，照指定的用。
- commit：Conventional Commits，type 與 scope 用英文（scope 用模組名，不是模組就不加），描述與內文用台灣繁體中文，例如 `docs(party): 新增鎖順序說明`。產生碼與來源放在同一個 commit。
- 合併 commit 也照此格式，例如 `chore: 合併 #4 整併後的文件`。
- 本機 commit 作者與 committer 一律是 `Tian <jacky841224j@gmail.com>`，不加 `Co-Authored-By: Claude`、`Claude-Session:` 等 AI 署名行。
- PR 標題：與 commit 同格式。
- CI 自動修正由 GitHub App `oneshort-autofix[bot]` 提交，沿用相同的訊息格式。共用 PR 流程固定引用已驗證的完整 SHA，升版時一併核對專案分級、寫入範圍與合併條件。
- 共用流程升版、調整呼叫端設定或修改相容性測試時，依 [ADR-DRAFT-22](../adr/ADR-DRAFT-22-shared-ai-pr-workflow.md#驗證方式) 手動驗證並在 PR 附上結果。
- PR 內文：繁體中文，照 PR 範本列出完成項目、測試結果、是否影響前端契約、新增的慣例或決定。不加「Generated with Claude Code」、Claude Code session 連結或其他 AI 產生標記。

## 10. 什麼時候要比較方案、寫 ADR

- **照既有模式或參照索引實作時，不需要比較方案，也不需要 ADR。**
- 需要比較方案並寫 ADR 的情況：
  - 偏離既有模式
  - 新增依賴
  - 新增模組
  - 新增一種基礎設施（不是新增一個工作，而是新增一種工作類型或新元件）
  - 改變鎖順序
  - 推翻既有 ADR
- 小型慣例（例如某種命名）直接寫進本文件，不寫 ADR。
- ADR 草稿一律放 `docs/adr/`，讓下一個工作階段看得到；正式編號與索引由本 repo 管理。
