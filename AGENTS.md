# OneShort Server — AI Agent 開發規範（唯一規則入口）

> 本檔是新後端 repo 的**唯一規則入口**，自足、不依賴舊 repo 規則。開始任何任務前：讀本檔 → 載入 skill `oneshort-architecture` → 依下方路由讀相關文件。
> 規則適用於本 repo 與由本 repo 建立的任何 worktree。

## 1. 這個 repo

OneShort 遊戲組隊平台的後端：Go 模組化單體，PostgreSQL 是唯一業務資料來源，Redis 只做 pub/sub、限流、在線狀態。架構總覽見 [docs/design/00-overview.md](docs/design/00-overview.md)。

## 2. 文件路由（只讀命中的）

| 任務 | 必讀 |
|---|---|
| 任何程式碼變更 | [framework/03 模組結構](docs/framework/03-module-anatomy.md)、[framework/04 交易與鎖](docs/framework/04-data-and-transactions.md) |
| 新增或修改 API | [framework/05 API 慣例](docs/framework/05-api-conventions.md)、[design/07 API 全覽](docs/design/07-api-surface.md) |
| 隊伍 | [design/03](docs/design/03-party.md) + `docs/legacy-specs/specs/party.md` |
| 公會、配對 | [design/04](docs/design/04-guild.md) + `docs/legacy-specs/specs/guild.md` |
| 帳號、訪客、session | [design/02](docs/design/02-identity-and-session.md) + `docs/legacy-specs/specs/auth.md` |
| 推播、通知、聊天、排程工作 | [design/05](docs/design/05-realtime-notification-chat.md)、[framework/06](docs/framework/06-events-and-jobs.md) |
| 其他模組 | [design/06](docs/design/06-supporting-modules.md) |
| 授權、輸入、限流、機密 | [framework/07](docs/framework/07-security.md) |
| 測試 | [framework/08](docs/framework/08-testing-and-quality.md) |
| 設定、部署 | [framework/09](docs/framework/09-operations.md)、[framework/10 部署環境](docs/framework/10-deployment-environments.md)、[framework/11 監控與告警](docs/framework/11-observability.md) |
| 資安測試、CI 資安關卡、濫用情境測試 | [framework/12](docs/framework/12-security-testing.md) |
| 業務規則細節 | `docs/legacy-specs/`，再對照 [design/08 刻意變更清單](docs/design/08-intentional-changes-and-migration.md) |
| 做設計取捨前 | [docs/adr/README.md](docs/adr/README.md) 與父 repo ADR 索引 |

## 3. 鐵則（違反任何一條都不能合併）

1. **一個寫入用例恰好一個 PostgreSQL 交易**；交易 callback 內不得呼叫 Redis、HTTP 或任何外部服務。即時事件一律經 outbox，唯二例外（系統訊息、聊天快速通道）見 [framework/06 §2.5](docs/framework/06-events-and-jobs.md#25-不經-outbox-的直接發布realtimepublisherpublishdirect)。
2. **業務資料只存 PostgreSQL。** 不得把任何需要正確性的狀態放進 Redis 或程序記憶體。
3. **模組只寫自己的 schema**；跨模組只能呼叫對方根套件的介面，或在 SQL 中 JOIN 對方的 `*_v` view。
4. **套件相依依 [framework/03 §1](docs/framework/03-module-anatomy.md#1-相依方向ci-會檢查違反即失敗)**：domain 純淨、httpapi 不含業務邏輯、app 不碰 `apigen`。
5. **鎖順序依全域表**（accounts → characters → guilds → guild_members → parties → party 子表）；修改子資料前先鎖聚合根。
6. **授權在 app 的交易內、以最新資料、透過 domain policy 判斷**；`x-access` 只是第一道粗篩。
7. **契約優先**：先改 `api/openapi.yaml`／`api/events.yaml`，再 `make generate`，再實作；產生碼禁止手改。
8. **隊伍種類差異只能寫在 `PartyPolicy`**；app、handler 不得自行判斷 kind／scope／timing。
9. **不複製角色資料**：只存 `character_id`，讀取時 JOIN `identity.character_profiles_v`。
10. **純文字原樣儲存**，長度以字元數計；只有 `_html` 欄位做白名單清洗。
11. **能用資料庫約束表達的不變量一定用約束**；約束要明確命名。
12. **錯誤一律 `apperr`**，不回傳內部錯誤訊息；新錯誤碼登記在契約。
13. **時間只能來自注入的 clock**；「每日／每週」只能透過 `kernel/gamecalendar`（`GAME_TIMEZONE`）。
14. **不得引入未列於 [framework/01](docs/framework/01-tech-stack.md) 的依賴**；不用 ORM、不在驅動層 mock 資料庫（sqlmock、miniredis、redismock）；單元測試在介面層用手寫 fake，資料庫行為用 testcontainers 整合測試。
15. **業務行為與 `docs/legacy-specs/` 不同時，必須已列在 design/08 刻意變更清單**；否則照舊規格。`legacy-specs` 只記業務邏輯，新系統只需業務邏輯一致，**不必沿用舊系統的程式設計**（資料結構、快取、鎖、補償、流程）；實作方式依 design、framework 與 ADR。

## 4. 方案評估準則

- 禁止以「最小範圍修正」為預設。修改前列出至少兩個方案（就地修補 vs. 重構邊界），依 **安全性 > 維護性 > 效能** 比較。
- 有取捨的決定寫 ADR（草稿放 `docs/adr/`，正式編號放父協調 repo `oneshort/docs/decisions/` 並更新索引；無法存取父 repo 時把完整 ADR 內容寫進回報）。
- 修改模組前先查該模組相關 ADR 並遵守；要推翻時標記 Superseded 並新增 ADR。
- 例外：生產緊急事故 hotfix，或使用者明確要求最小修補；仍需建立後續重構任務。

## 5. 文件同步

商業規則、API、表、事件、排程工作、公開介面變更時，同一個任務內更新：

| 變更 | 更新 |
|---|---|
| API | `api/*.yaml`（文件由契約產生，不另寫範例 JSON）；路徑清單變動時更新 design/07 |
| 表、view、約束 | 對應模組的 design 文件 |
| 模組公開介面 | 對應 design 文件的「對其他模組的公開介面」表 |
| 事件、房間 | `api/events.yaml` + design/05 |
| 排程工作 | framework/06 §4.3 工作清單 |
| 刻意偏離舊行為 | design/08 刻意變更清單（需使用者同意） |

過期內容必須同步修正或刪除，不得留下矛盾敘述。

## 6. 與前端的契約

- 後端優先：API 或事件變更時，在回報中明確標註「本次變更影響前端契約」，列出 operation／事件與欄位。
- 前端由 `api/*.yaml` 產生型別與 client；不得讓前端依賴契約中不存在的格式。
- 後端完成但前端暫不串接的功能，必須在契約標記 `x-status: unreleased` 且路由不掛載，並在 PR 說明。

## 7. 驗證指令

```bash
make generate          # 產生 apigen、eventgen、sqlcgen
make lint              # golangci-lint + scripts/archcheck + redocly lint
make test              # 單元測試（不需要 Docker，日常開發用）
make test-integration  # go test -race -tags integration ./...（需要 Docker）
make run               # 本機：compose 起 PostgreSQL + Redis，跑 oneshort all
```

完成條件見 [framework/08 §7 Definition of Done](docs/framework/08-testing-and-quality.md#7-完成的定義definition-of-done)。

## 8. Git

- Conventional Commits（semantic-release 依此決定版本）：`feat`、`fix`、`refactor`、`docs`、`test`、`chore`；scope 用模組名，例如 `feat(party): …`。破壞性變更在內文寫 `BREAKING CHANGE:`。
- 功能、修復、發版以 `develop` 為基底；hotfix 以 `master` 為基底。
- 一個 PR 一個主題；產生碼與來源變更放在同一個 commit。
- 開 PR 前必須完成 §9 的資安審查。

## 9. 開 PR 前的資安審查（AI agent 必做）

每一個 PR（含純文件、草稿 PR）在**建立之前**都要做一次資安審查，處理完發現後才能開 PR。

1. **執行**：在 Claude Code 對目前分支執行 `/security-review`，審查範圍是本分支相對 PR 目標分支（通常是 `develop`）的全部變更。審查時一併套用 [`.github/security-review/custom-scan.txt`](docs/framework/12-security-testing.md#41-做法) 列出的 OneShort 專屬檢查（該檔建立前，以 [framework/12 §4.1](docs/framework/12-security-testing.md#41-做法) 的清單為準）。不是 Claude Code 的 agent，依同一份清單做同等審查。
2. **處理發現**：
   - 真正的問題：先修正再開 PR；HIGH、MEDIUM 的修正要附濫用情境測試（[framework/12 §3.4](docs/framework/12-security-testing.md#34-規則)）。
   - 判定為誤判或不適用：寫下理由，不得直接略過。
   - 牽涉業務規則或安全取捨、無法自行判斷的：停下來問使用者，不開 PR。
3. **記錄**：PR 描述必須有 `## Security review` 區段（見 [PR 範本](.github/pull_request_template.md)），寫明審查的 commit、發現數量、每項發現的處理方式（修正的 commit 或誤判理由）；沒有發現就寫「無發現」。
4. **重跑**：開 PR 後若再推送程式碼、契約、SQL、設定或 workflow 的變更，推送前再跑一次並更新該區段；只改文件可以不重跑，但要在區段註明。
5. **無法執行**時（例如環境沒有 `/security-review`）：不開 PR，在回報中說明原因，由使用者決定。

這是本機（開 PR 前）的關卡；CI 上的 Claude security-review 與其他自動檢查見 [framework/12](docs/framework/12-security-testing.md)，兩者都要做，不能互相取代。
