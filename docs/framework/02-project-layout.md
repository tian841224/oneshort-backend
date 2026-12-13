# 框架 02 — 專案目錄結構與命名

## 1. 目錄樹（完整，新增目錄要先更新本文件）

標 ★ 的目錄或檔案由 Phase 0 建立，其餘由 [roadmap](../roadmap.md) 的後續階段建立（catalog 相關的 ★ 項目由 0.4 建立）。

```text
oneshort-backend/
├── AGENTS.md                      # ★ AI agent 規則入口
├── CLAUDE.md                      # ★ 指向 AGENTS.md
├── README.md                      # ★
├── .claude/skills/<skill>/SKILL.md # ★ oneshort-architecture 與工作流程 skill（清單見 AGENTS.md §2）
├── .github/
│   ├── workflows/ci.yml           # ★ sqlc 產生碼差異、golangci-lint、archcheck、單元與整合測試、govulncheck、映像建置、gitleaks、Trivy、actionlint／zizmor
│   ├── workflows/codeql.yml       # ★ CodeQL（go、actions）
│   ├── workflows/deploy-demo.yml  # ★ demo 分支 → Demo 環境（migrate up、Render deploy hook、等 /readyz）
│   ├── workflows/claude-pr-review.yml # ★ Claude PR 審查、自動修正、開立 Issue 與自動合併
│   ├── workflows/delete-merged-branch.yml # ★ PR 合併後刪除還在的 head 分支（GitHub 的自動刪除對 auto-merge 的合併不一定生效）
│   ├── security-review/*.txt      # ★ 本機 /security-review 的自訂掃描與誤判過濾指示（CI 不跑 AI 資安審查）
│   ├── dependabot.yml             # ★ gomod、github-actions、docker 每週更新
│   └── pull_request_template.md   # ★
├── .gitleaks.toml                 # ★ gitleaks 規則與 allowlist（每條要寫理由）
├── .dockerignore                  # ★
├── .golangci.yml                  # ★ lint 設定（depguard、forbidigo 等，見 08 §5）
├── .env.example                   # ★ 環境變數範本：只有 APP_ENV、連線字串與機密（說明見 09 §1）
├── Makefile                       # ★ generate / check-generated / lint / test / test-integration / check / db-start…
├── go.mod / go.sum                # ★ 執行期依賴
├── sqlc.yaml                      # ★ 每個模組一個 sql 區塊
├── cmd/
│   └── oneshort/
│       └── main.go                # ★ 只呼叫 app.Main；不得有其他邏輯
├── db/
│   ├── catalog/                   # ★ 參照資料 JSON + embed.go + seed.go（解析成 catalog.Seed），由 seed-catalog 寫入
│   ├── migrations/                # ★ goose SQL（<YYYYMMDDHHMMSS>_<名稱>.sql）+ embed.go
│   └── queries/
│       ├── platform/*.sql         # ★ platform 元件的 sqlc 查詢（scheduler 的 job_runs、outbox）
│       ├── catalog/*.sql          # ★ sqlc 查詢，依模組分目錄
│       ├── identity/*.sql
│       └── …
├── deploy/
│   ├── Dockerfile                 # ★
│   ├── compose.yaml               # ★ 唯一的正式部署描述
│   └── compose.local.yaml         # ★ 本機：PostgreSQL + Redis
├── docs/
│   ├── roadmap.md                 # ★ 開發順序與每個項目的完成條件
│   ├── progress/log.md            # ★ 每個工作階段追加一筆
│   ├── design/  framework/  adr/   # ★
│   ├── catalog/                   # ★ catalog 參照資料清單、編號規則與來源（db/catalog/*.json 依此產生）
├── internal/
│   ├── app/                       # ★ 組裝根（composition root）
│   │   ├── wiring.go              # ★ 建立 platform 元件與所有模組，注入跨模組依賴
│   │   ├── http.go                # ★ 建立 Gin engine、掛中介層、掛載各模組路由（APIRoutes）、健康檢查與指標
│   │   ├── run.go                 # ★ api / worker / all 的啟動與優雅關機
│   │   └── commands.go            # ★ 子指令解析：api / worker / all / migrate / seed-catalog / seed
│   ├── events/                    # 即時事件 payload 型別與 events.All（Phase 2 用到時建立）
│   ├── kernel/                    # 跨模組共用的穩定值型別（只能 import 標準庫與 uuid）
│   │   ├── opt/                   # ★ Optional[T]：PATCH 三態（未給、null、有值）
│   │   ├── jobclass/              # 職業 ID、OR 條件比對
│   │   ├── level/                 # 等級範圍 1–200
│   │   └── gamecalendar/          # 遊戲時區、週期、336 時段
│   ├── platform/                  # 技術元件（不含業務知識，不得 import 模組）
│   │   ├── apperr/                # ★ 統一錯誤型別與平台錯誤碼
│   │   ├── config/                # ★ 設定 struct 定義與驗證
│   │   ├── db/                    # ★ pgxpool、Tx、Querier、交易管理、錯誤分類、migration
│   │   ├── httpx/                 # ★ Gin engine 與中介層、路由掛載與存取等級、請求綁定與驗證、problem+json、健康檢查
│   │   ├── page/                  # keyset 分頁（第一個分頁端點用到時建立）
│   │   ├── principal/             # ★ Principal 型別、ctx 存取、Resolver 介面
│   │   ├── clock/                 # ★ Clock 介面（測試可固定時間）
│   │   ├── observability/         # ★ slog、Prometheus（OpenTelemetry 之後加）
│   │   ├── scheduler/             # ★ leader 選舉、interval/cron 工作、job_runs（查詢產生到 scheduler/sqlcgen）
│   │   ├── redisx/                # ★ Redis client（連線字串、逾時）
│   │   ├── outbox/                # Enqueue、派送者、保留清除（查詢產生到 outbox/sqlcgen）
│   │   ├── realtime/              # rt:control 控制頻道（1.4 起）；Event 型別、Redis pub/sub、WebSocket gateway、連線上限、RoomAuthorizer／ClientOpHandler
│   │   ├── idempotency/           # Idempotency-Key 中介層與交易內登記
│   │   ├── ratelimit/             # ★ GCRA（Redis Lua）+ 記憶體退回、限流類別表
│   │   ├── crypto/                # AEAD keyring、token 產生與雜湊
│   │   └── sanitize/              # bluemonday policy、純文字正規化與字元數
│   ├── testkit/                   # ★ 只給測試用：模板資料庫、clock、錯誤碼與並發測試工具（archcheck 禁止非測試程式 import）
│   ├── catalog/                   # ★ 業務模組（參考實作；扁平套件結構見 framework/03）
│   ├── identity/
│   ├── party/
│   ├── guild/
│   ├── guide/
│   ├── messaging/
│   ├── moderation/
│   └── stats/
└── scripts/
    ├── archcheck/                 # ★ 架構檢查（跨模組與 platform／kernel 邊界、跨 schema、錯誤碼、migration）
    ├── checkgenerate/             # 隔離產生 sqlc 程式碼，檢查差異或同步限定的 sqlcgen 目錄
    ├── claudereview/              # PR 差異送 Claude API 審查（由 claude-pr-review.yml 執行）
    ├── internal/reviewtext/      # 審查留言與開單共用的文字欄位解析
    ├── reviewverdict/             # 判斷審查結果，為未解決的 Low、Suggestion 產生開單請求
    └── claudefix/                 # 依審查報告修正 PR 的程式碼（工具白名單、無 shell；由 claude-pr-review.yml 的 autofix 執行）
```

## 2. 子指令

| 指令 | 說明 |
|---|---|
| `oneshort api` | HTTP + WebSocket |
| `oneshort worker` | outbox 派送 + 排程（leader 選舉） |
| `oneshort all` | 以上兩者，同一程序 |
| `oneshort migrate up\|down\|status` | goose migration |
| `oneshort seed` | 示範資料（`APP_ENV=local`，或 Demo 環境 `APP_ENV=demo` 才允許，見 [09 §1](09-operations.md#1-設定internalplatformconfig)；冪等，可重複執行） |
| `oneshort seed-catalog` | 參照資料 upsert（部署流程的一部分，冪等） |

## 3. 命名規則

| 對象 | 規則 | 例 |
|---|---|---|
| Go 套件 | 小寫單字，與目錄同名；不用底線 | `catalog`、`gamecalendar` |
| 業務模組套件 | 模組名本身即主套件（扁平結構，見 [ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）；保留產生碼 `sqlcgen/`，需要強制封裝時依 [framework/03](03-module-anatomy.md) 拆出 `domain/`。外部服務轉接見 framework/13 | `internal/party`、`internal/party/sqlcgen` |
| 檔案 | snake_case；依功能群組分檔，不強制一函式一檔 | `catalog.go`、`http.go`、`application.go`、`policy.go` |
| 測試檔 | 單元測試同名 + `_test.go`；整合測試 `<主題>_integration_test.go` 並加 `//go:build integration` | `review_application_test.go`、`app_integration_test.go` |
| 用例方法 | 動詞開頭的 PascalCase | `ReviewApplication` |
| 查詢方法 | `Get`（單筆、找不到回錯誤）、`Find`（單筆、回 `(值, found, err)`）、`List`（多筆）、`Count`、`Has`；細節見 [13 §3](13-conventions.md#3-方法命名) | `ListOpenPartiesByGuild` |
| 鎖定讀取 | 方法名加 `ForUpdate`／`ForShare` | `GetPartyForUpdate` |
| SQL 表 | 複數 snake_case，放在模組 schema | `party.party_members` |
| SQL 欄位 | snake_case；時間 `_at`；布林 `is_`／`has_`／`requires_` 或明確動詞；外鍵 `<實體>_id` | `left_at`、`requires_password` |
| 公開 view | `<名稱>_v` | `identity.character_profiles_v` |
| 列舉值 | 全大寫 snake（DB、API、Go 常數一致） | `RECRUITING`、`LEADER_EXPIRED` |
| 錯誤碼 | `<範圍>_<原因>` 全大寫；範圍 = 模組名（`IDENTITY`、`PARTY`、`GUILD`…）或平台範圍（`ACCESS`、`REQUEST`、`IDEMPOTENCY`、`SYSTEM`） | `PARTY_ACTIVITY_CONFLICT`、`ACCESS_MEMBER_REQUIRED` |
| 回應中的結果列舉（非錯誤） | 全大寫 snake，在契約中有獨立 enum 名稱 | `GuestMergeReason.ACTIVITY_CONFLICT` |
| 事件類型 | `<聚合>.<過去式動作>` snake_case | `party.member_joined` |
| 房間 | `<種類>:<id>` | `party:0193…` |
| JSON 欄位 | snake_case | `scheduled_at` |
| URL | 複數名詞、kebab-case；本人用 `me` | `/parties/{partyId}/members/me` |
| 環境變數 | 全大寫 snake，依區塊加前綴 | `DB_URL`、`PIN_PEPPER` |
| 排程工作名 | `<模組>.<kebab-case>` | `party.lifecycle-sweep` |

## 4. 產生碼

| 產物 | 來源 | 位置 | 指令 |
|---|---|---|---|
| 查詢程式碼 | `db/queries/<模組>/*.sql` + `db/migrations` | `internal/<模組>/sqlcgen/` | `make generate` |
| platform 元件的查詢 | `db/queries/platform/*.sql` | `internal/platform/<元件>/sqlcgen/` | `make generate` |

- 產生碼一律提交進 repo，CI 用 `make check-generated` 在空白暫存目錄重新產生，比較完整檔案清單與內容，涵蓋缺少、修改與多餘檔案。更新時用 `make generate`，不手動維護檔案清單。
- 禁止手改產生碼；要改就改來源。
- HTTP 與即時事件型別是**手寫**的，不產生（[ADR-DRAFT-12](../adr/ADR-DRAFT-12-gin-handwritten-http.md)）；以 Go 程式碼為唯一契約來源（[ADR-DRAFT-13](../adr/ADR-DRAFT-13-code-first-contract-export.md)）。
