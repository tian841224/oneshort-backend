# OneShort Server — AI Agent 開發規範（唯一規則入口）

> 本檔是 repo 的**唯一規則入口**，規範與架構決策皆以本 repo 文件為準。開始任何任務前：讀本檔 → 載入 skill `oneshort-architecture` → 依下方路由讀相關文件。
> 規則適用於本 repo 與由本 repo 建立的任何 worktree。

## 1. 這個 repo

OneShort 遊戲組隊平台的後端：Go 模組化單體，PostgreSQL 是唯一業務資料來源，Redis 存放登入 session，並負責 pub/sub、限流、在線狀態。架構總覽見 [docs/design/00-overview.md](docs/design/00-overview.md)。

## 2. 工作階段流程（每次開工、收工都照做）

**開工**
1. 讀本檔，並載入 skill `oneshort-architecture`。
2. 讀 [docs/roadmap.md](docs/roadmap.md)，找出第一個未完成的項目；使用者另外指定項目時，以使用者為準。
3. 讀 [docs/progress/log.md](docs/progress/log.md) 的最後 3 筆紀錄，了解上一個工作階段停在哪裡、留下哪些決定。
4. 確認該階段的「需先確認」問題都已決定（[design/00 §5](docs/design/00-overview.md#5-待確認事項)）。還沒決定就**停下來問使用者**，不要自己決定。
5. 依下方 §3 路由讀文件；找 [framework/14 參照索引](docs/framework/14-reference-index.md) 中最接近的範例，照它的寫法做。

**收工**
1. 依[本機驗證範圍](docs/framework/08-testing-and-quality.md#11-本機驗證範圍)收工。只改測試或同時改測試與文件時，只需確認新增或修改的案例通過，整合測試也只跑改到的案例。純文件免跑測試。其他變更須通過完整 `make check`。CI 關卡不變。
2. 對照 [Definition of Done](docs/framework/08-testing-and-quality.md#7-完成的定義definition-of-done)。
3. 在 roadmap 勾選完成的項目；在 progress log **追加**一筆紀錄（格式見該檔開頭）。
4. 新的小型慣例寫進 [framework/13](docs/framework/13-conventions.md)；新的參照範例登記進 [framework/14](docs/framework/14-reference-index.md)。
5. 回報時列出：完成了什麼、測試結果、是否影響前端契約、下一步。

收工步驟的操作版是 skill `finish-task`。

**專案 skill**（`.claude/skills/`，是本檔規則的操作版；規則有衝突時以本檔與 framework 文件為準，並同步修正 skill）

| skill | 什麼時候用 |
|---|---|
| `oneshort-architecture` | 實作、修改、審查或規劃任何後端程式碼前 |
| `module-boundaries` | 規劃、實作或審查業務模組時，依 framework/03 檢查職責、封裝與相依方向 |
| `git-commit` | 建立 commit、決定分支名稱或基底分支時 |
| `open-pr` | 開 PR、或推送新變更到開著的 PR 之前 |
| `finish-task` | 完成一個 roadmap 項目或結束工作階段時 |
| `doc-sync` | 改了業務規則、API、資料表、事件、排程工作、公開介面或任何文件之後 |
| `local` | 本機啟動資料庫、跑 migration 與種子資料、啟動服務、跑測試時 |
| `clean-comment` | commit 前清理本次變更的註解 |
| `write-adr` | 偏離既有模式、新增依賴或模組、改鎖順序、推翻 ADR 時 |

## 3. 文件路由（只讀命中的）

| 任務 | 必讀 |
|---|---|
| 任何程式碼變更 | [framework/03 模組結構](docs/framework/03-module-anatomy.md)、[framework/04 交易與鎖](docs/framework/04-data-and-transactions.md)、[framework/13 細部慣例](docs/framework/13-conventions.md)、[framework/14 參照索引](docs/framework/14-reference-index.md) |
| 新增或修改 API | [framework/05 API 慣例](docs/framework/05-api-conventions.md)、[design/07 API 全覽](docs/design/07-api-surface.md) |
| 隊伍 | [design/03](docs/design/03-party.md)（含附錄的業務規則） |
| 公會、配對 | [design/04](docs/design/04-guild.md)（含附錄的業務規則） |
| 帳號、訪客、session | [design/02](docs/design/02-identity-and-session.md)（含附錄的業務規則） |
| 推播、通知、聊天、排程工作 | [design/05](docs/design/05-realtime-notification-chat.md)、[framework/06](docs/framework/06-events-and-jobs.md) |
| 其他模組 | [design/06](docs/design/06-supporting-modules.md) |
| 授權、輸入、限流、機密 | [framework/07](docs/framework/07-security.md) |
| 測試 | [framework/08](docs/framework/08-testing-and-quality.md) |
| 設定、部署 | [framework/09](docs/framework/09-operations.md)、[framework/10 部署環境](docs/framework/10-deployment-environments.md)、[framework/11 監控與告警](docs/framework/11-observability.md) |
| 資安測試、CI 資安關卡、濫用情境測試 | [framework/12](docs/framework/12-security-testing.md) |
| 業務規則細節 | 各 design 文件末尾的「附錄：…業務規則」（欄位範圍在 design/01），再對照 [design/08 已確認決策](docs/design/08-confirmed-decisions.md) |
| 做設計取捨前 | [docs/adr/README.md](docs/adr/README.md) |

## 4. 鐵則（違反任何一條都不能合併）

1. **一個寫入用例恰好一個 PostgreSQL 交易**；交易 callback 內不得呼叫 Redis、HTTP 或任何外部服務。登入 session 在交易前查 Redis，交易內重驗帳號狀態與業務權限，建立與撤銷 session 都在交易外執行（[ADR-DRAFT-48](docs/adr/ADR-DRAFT-48-redis-sessions.md)）。即時事件一律經 outbox，唯二例外（系統訊息、聊天快速通道）；撤銷資格的 `subscription.revoked` 經 outbox 之外，commit 後再直接發布一次（撤銷快速通道），見 [framework/06 §2.5](docs/framework/06-events-and-jobs.md#25-commit-後的直接發布realtimepublisherpublishdirect)。
2. **業務資料只存 PostgreSQL。** 不得把任何需要正確性的狀態放進 Redis 或程序記憶體。唯一例外是登入 session，只存 Redis，不留主機快取。查不到 session 視為未登入，連不上 Redis 回 503，兩者不可混用。
3. **模組只寫自己的 schema**；跨模組只能呼叫對方公開方法（或透過消費端小介面注入），或在 SQL 中 JOIN 對方的 `*_v` view；嚴禁跨模組 import 對方 `sqlcgen`。
4. **套件相依依 [framework/03 §1](docs/framework/03-module-anatomy.md#1-相依方向)**：業務模組預設為單一扁平 Go package（`+ sqlcgen/`，見 [ADR-DRAFT-14](docs/adr/ADR-DRAFT-14-flat-go-modules.md)），需要強制封裝聚合不變量時必須拆出純淨的 `domain/` 子套件；HTTP handler 不含業務邏輯、寫入一律經用例單一交易；Gin 只用在業務模組 HTTP 檔案、`platform/httpx` 與組裝根；`platform` 不得 import 業務模組（`scripts/archcheck` 檢查）。
5. **鎖順序依全域表**（accounts → characters → guilds → guild_members → parties → party 子表）；修改子資料前先鎖聚合根。
6. **授權在寫入交易內、以最新資料、透過 domain policy 判斷**；路由的 `Access` 只是第一道粗篩。
7. **Go 程式碼為唯一契約來源**：HTTP 層用 Gin 手寫（[ADR-DRAFT-12](docs/adr/ADR-DRAFT-12-gin-handwritten-http.md)），不維護手寫 YAML 契約檔，`make contract` 由 Go 程式碼匯出 `api/openapi.json`（[ADR-DRAFT-13](docs/adr/ADR-DRAFT-13-code-first-contract-export.md)，做法見 [ADR-DRAFT-35](docs/adr/ADR-DRAFT-35-contract-export.md)）。每個路由必填 `Access`，即時事件集中登記在 `internal/events`（`events.All`）。sqlc 產生碼禁止手改。
8. **隊伍種類差異只能寫在 `PartyPolicy`**；用例與 HTTP handler 不得自行判斷 kind／scope／timing。
9. **不複製角色資料**：只存 `character_id`，讀取時 JOIN `identity.character_profiles_v`。
10. **純文字原樣儲存**，長度以字元數計；只有 `_html` 欄位做白名單清洗。
11. **能用資料庫約束表達的不變量一定用約束**；約束要明確命名。
12. **錯誤一律 `apperr`**，不回傳內部錯誤訊息；錯誤碼格式為 `<範圍>_<原因>`（`scripts/archcheck` 檢查）。
13. **時間只能來自注入的 clock**；「每日／每週」只能透過 `kernel/gamecalendar`（遊戲時區固定 `Asia/Taipei`，是程式常數）。
14. **不得引入未列於 [framework/01](docs/framework/01-tech-stack.md) 的依賴**；不用 ORM、不在驅動層 mock 資料庫（sqlmock、miniredis、redismock）；純業務規則寫單元測試，用例與資料庫行為用真的 PostgreSQL 整合測試（由 `ONESHORT_TEST_POSTGRES_URL` 指定）。介面依 framework/03 §2.1 判斷，外部服務與時鐘依需要使用手寫 fake（[ADR-DRAFT-14](docs/adr/ADR-DRAFT-14-flat-go-modules.md)）。
15. **業務行為以 design 文件與已確認的 design/08 決策為準**；遇到文件未定義的行為先問使用者。實作方式依 design、framework 與 ADR，不從文件以外的系統推導規則。
16. **用到再寫（YAGNI）**：只建立目前任務實際會呼叫的套件、型別、函式、錯誤碼與設定；尚未進入對應 Phase 或尚無呼叫端的元件不預先建立空殼或預先宣告。
17. **程式裡只寫功能本身**：程式碼、設定檔、SQL、log 與字串不記錄開發進度、roadmap 編號、Phase、「之後會加入」、參考文件路徑或章節（如 `docs/...`、`§2.4`、ADR／刻意變更編號），以及規範流程的步驟編號或用詞（如 `// 1–3.`、`// 4.`、「八步驟」）；所有註解只能與該段程式碼本身的功能、約束或業務行為有關（[framework/13 §1](docs/framework/13-conventions.md#1-語言)）。

## 5. 方案評估準則

- **照既有模式或參照索引實作時，不需要比較方案**；需要的情況見 [framework/13 §10](docs/framework/13-conventions.md#10-什麼時候要比較方案寫-adr)。
- 要偏離既有模式時，禁止以「最小範圍修正」為預設。列出至少兩個方案（就地修補 vs. 重構邊界），依 **安全性 > 維護性 > 效能** 比較，並寫 ADR。
- ADR 草稿一律放 `docs/adr/`（讓之後的工作階段看得到）；正式編號與索引由本 repo 管理。
- 修改模組前先查該模組相關 ADR 並遵守；要推翻時標記 Superseded 並新增 ADR。
- 例外：生產緊急事故 hotfix，或使用者明確要求最小修補；仍需建立後續重構任務。

## 6. 文件同步

商業規則、API、表、事件、排程工作、公開介面變更時，同一個任務內更新：

| 變更 | 更新 |
|---|---|
| API | 路徑清單變動時更新 design/07 |
| 表、view、約束 | 對應模組的 design 文件 |
| 模組公開介面 | 對應 design 文件的「對其他模組的公開介面」表 |
| 事件、房間 | `internal/events`（`events.All`）+ design/05 |
| 排程工作 | framework/06 §4.3 工作清單 |
| 新增或調整業務決策 | design/08 已確認決策清單（需使用者同意） |

過期內容必須同步修正或刪除，不得留下矛盾敘述。

## 7. 與前端的契約

- 後端優先：API 或事件變更時，在回報中明確標註「本次變更影響前端契約」，列出路由／事件與欄位。
- Go 程式碼（`Routes()` 的型別宣告、request／response struct、`internal/events`、錯誤碼）是唯一來源；`make contract` 由程式碼匯出 `api/openapi.json` 交給使用端，手動不修改該檔（[ADR-DRAFT-13](docs/adr/ADR-DRAFT-13-code-first-contract-export.md)、[ADR-DRAFT-35](docs/adr/ADR-DRAFT-35-contract-export.md)）。
- 後端完成但前端暫不串接的功能，先不放進組裝根的 `APIRoutes()`，並在 PR 說明。

## 8. 驗證指令

以下指令由 Phase 0 建立。

```bash
make db-start          # 透過 deploy/compose.local.yaml 啟動本機 PostgreSQL 與 Redis（需 Docker）
make generate          # 完整產生成功後同步 sqlcgen 的新增、修改與刪除（HTTP 與事件型別是手寫的）
make check-generated   # 在隔離空目錄產生並比較 sqlcgen，不修改工作目錄
make contract          # 由 Go 程式碼產生 api/openapi.json（改了路由、請求／回應型別、即時事件或錯誤碼後執行）
make check-contract    # 比對 api/openapi.json 與程式碼是否一致，不修改工作目錄
make lint              # golangci-lint + scripts/archcheck
make test              # 單元測試（不需要資料庫，日常開發用）
make test-integration  # go test -race -tags integration ./...（需要 ONESHORT_TEST_POSTGRES_URL）
make check             # 完整檢查產生碼、API 契約、lint、單元與整合測試，適用範圍見 §2「收工」
make run               # 本機跑 oneshort all（需先 make migrate；0.4 起再 seed-catalog）
```

- Go 版本以 `go.mod` 為準（目前 1.27.5）。本機版本較舊時，Go 會自動下載對應的 toolchain。
- 沒有 Docker 時須自行啟動 PostgreSQL 與 Redis，並設定實際連線字串；`db-start` 不提供原生服務啟動腳本。
- golangci-lint 要用 v2.15.0 以上、且以同一個 Go 版本建置的版本。

## 9. Git

- Conventional Commits（semantic-release 依此決定版本）：`feat`、`fix`、`refactor`、`docs`、`test`、`chore`；scope 用模組名，例如 `feat(party): 新增鎖順序說明`。type 與 scope 用英文，描述與內文用台灣繁體中文。破壞性變更在內文寫 `BREAKING CHANGE:`。
- commit 作者與 committer 一律是 `Tian <jacky841224j@gmail.com>`；commit 訊息不加 `Co-Authored-By: Claude`、`Claude-Session:` 等 AI 署名行。例外為 CI 自動修正，透過 GitHub App 以 `oneshort-autofix[bot]` 身分推送。共用流程產生並驗證提交訊息，沿用 `類型(模組): 標題` 加條列，不加 `fix(auto)` 前綴或 AI 標記。
- PR 標題比照 commit 格式（例如 `docs(party): 新增鎖順序說明`），PR 內文用台灣繁體中文並照 [PR 範本](.github/pull_request_template.md)；不加「Generated with Claude Code」、Claude Code session 連結或其他 AI 產生標記。
- 功能、修復、發版以 `develop` 為基底；hotfix 以 `master` 為基底。`demo` 分支只用來部署 Demo：以 `develop` → `demo` 的 PR 更新，不直接在上面開發（[framework/10 §2.5](docs/framework/10-deployment-environments.md#25-部署流程demo-分支--demo-環境)）。
- 一個 roadmap 項目 = 一個分支 = 一個 PR；產生碼與來源放在同一個 commit。
- 同一時間只開一個 PR：一個 PR 合併前不開下一個，期間的新修改都加在開著的那個 PR 上。分支命名見 [framework/13 §9](docs/framework/13-conventions.md#9-git-與-pr)。
- 開 PR 前必須先把最新的 `develop` 合併進分支並解決衝突（有衝突的 PR 不會執行 `pull_request` 工作流程，包含 CI 與 Claude 審查，而且 `opened` 事件不會補跑），並完成 §10 的資安審查。

## 10. 開 PR 前的資安審查（AI agent 必做）

每一個 PR（含純文件、草稿 PR）在**建立之前**都要做一次資安審查，處理完發現後才能開 PR。

1. **執行**：在 Claude Code 對目前分支執行 `/security-review`，審查範圍是本分支相對 PR 目標分支（通常是 `develop`）的全部變更。審查時一併套用 [`.github/security-review/custom-scan.txt`](docs/framework/12-security-testing.md#41-做法) 列出的 OneShort 專屬檢查（該檔建立前，以 [framework/12 §4.1](docs/framework/12-security-testing.md#41-做法) 的清單為準）。不是 Claude Code 的 agent，依同一份清單做同等審查。
   - **可引用已通過的審查**：同一份內容（程式、契約、SQL、設定、workflow 自審查後沒有再改過）已有 workflow 的 security review（`security-reviewer`）記錄 `pass`，而且該次審查已套用上述清單時，可引用該結果作為本次審查，不必再跑 `/security-review`。引用時，PR 的 `## Security review` 區段要寫明引用的審查與對應的 commit；審查後內容有變動、沒有 `pass` 紀錄，或無法確認已套用清單時，照常執行。
2. **處理發現**：
   - 真正的問題：先修正再開 PR；HIGH、MEDIUM 的修正要附濫用情境測試（[framework/12 §3.4](docs/framework/12-security-testing.md#34-規則)）。
   - 判定為誤判或不適用：寫下理由，不得直接略過。
   - 牽涉業務規則或安全取捨、無法自行判斷的：停下來問使用者，不開 PR。
3. **記錄**：PR 描述必須有 `## Security review` 區段（見 [PR 範本](.github/pull_request_template.md)），寫明審查的 commit、發現數量、每項發現的處理方式（修正的 commit 或誤判理由）；沒有發現就寫「無發現」。
4. **重跑**：開 PR 後若再推送程式碼、契約、SQL、設定或 workflow 的變更，推送前再跑一次並更新該區段；只改文件可以不重跑，但要在區段註明。CI 自動修正的推送（[ADR-DRAFT-22](docs/adr/ADR-DRAFT-22-shared-ai-pr-workflow.md)）不在本機執行，改以 CI 的決定性掃描（CodeQL、gosec、gitleaks、govulncheck、Trivy）與 Claude 審查的資安項目取代，PR 範本的 `Security review` 區段須保留這項說明。自動修正提交的審查結果見該提交的 CI 紀錄與 PR 審查留言。
5. **無法執行**時（例如環境沒有 `/security-review`）：不開 PR，在回報中說明原因，由使用者決定。

這是唯一的 Claude security-review 關卡。CI 另有 Claude PR 審查（`.github/workflows/ai-pr.yml` 呼叫共用流程，每次推送重審並追蹤上一版報告），屬輔助意見，不是 GitHub 的必過檢查，也不取代本節的本機審查；但擁有者送往 `develop` 的 PR 以審查 verdict 決定是否啟用 auto-merge（見 ADR-DRAFT-22）。報告使用 Critical／High／Medium／Low／Suggestion 五級，與本機 review 的 P1／P2／P3 對應為：Critical、High 視為 P1，Medium 視為 P2，Low 視為 P3，Suggestion 不列入本機必修項目。擁有者送往 `develop` 的 PR 在啟用自動合併前，CI 會為未解決的 Low、Suggestion 各開一張 Issue，開單失敗就暫停自動合併。CI 上的決定性資安檢查見 [framework/12](docs/framework/12-security-testing.md)，與本機審查都要做，不能互相取代。

### CI 審查的專案分級判準

首審與重審均套用以下判準。專案規則與通用範例不同時，以本節為準。未解決的 Critical、High、Medium 會阻擋自動合併。Low、Suggestion 在有必修項目時才順帶處理，依報告順序最多五項，排除 `db/queries/`、`db/migrations/` 及不可寫入的路徑。

嚴重等級（依序由高到低；沒有發現的等級省略，完全沒有問題就直接說明）：
- **Critical（必修｜資料損壞、安全漏洞、違反核心規範）**：
  - 路由漏掉 Access 設定，或授權沒有在寫入交易內以最新資料透過 domain policy 判斷
  - 子資源查詢漏掉父資源 ID 條件（IDOR），或信任客戶端傳入的 account_id／character_id
  - 跨模組寫入對方 schema，或跨模組匯入 sqlcgen
  - GUILD 資料送到公開房間，或撤銷權限未發送 subscription.revoked
  - Log、錯誤回應或事件 payload 洩漏機密、個資、SQL 或內部堆疊
- **High（應修｜特定條件下結果錯誤或資料風險）**：
  - 多步寫入沒有包在單一資料庫交易內，或在交易 callback 內呼叫 Redis、HTTP 或外部服務
  - 鎖順序違反全域表，或修改子表前未先鎖聚合根
  - migration 非冪等、手寫 SQL 有破壞資料風險，或缺少明確命名的約束
  - 資料修正腳本沒有試跑（dry-run）模式，或沒有限定影響範圍
  - 冪等、並發或重試路徑可能重複執行寫入
- **Medium（建議修｜契約、測試與架構）**：
  - request struct 缺欄位驗證、錯誤未使用 apperr、新路由缺少對應測試
  - 修改業務行為卻缺少測試，或以 sqlmock／miniredis 代替真實 PostgreSQL 測試
  - 測試仍執行卻移除關鍵斷言，例如原本驗證錯誤碼與資料未變，現在只驗證回應失敗。若改用共用函式或表格測試且仍驗證相同行為，視為等價重構
  - 時間未經注入 clock，或每日／每週計算未使用 kernel/gamecalendar
  - 程序內快取／限流表未設容量上限，或外部 HTTP client 未設逾時
  - 隊伍種類差異未收斂在 PartyPolicy，或公開介面、事件、API 異動未同步更新文件與 events.All
- **Low（可選｜維護性）**：
  - 註解違反規範（開發進度、參考路徑或步驟編號等禁止內容）
  - 重複邏輯可抽取共用、命名或可讀性小幅改善
- **Suggestion（純建議｜不影響合併）**：
  - 非必要的設計替代方案、未來擴充提醒或微調建議
