# 框架 02 — 專案目錄結構與命名

## 1. 目錄樹（完整，新增目錄要先更新本文件）

```text
oneshort-server/
├── AGENTS.md                      # AI agent 規則入口
├── CLAUDE.md                      # 指向 AGENTS.md
├── .claude/skills/oneshort-architecture/SKILL.md
├── Makefile                       # generate / lint / test / test-integration / run
├── go.mod / go.sum
├── sqlc.yaml                      # 每個模組一個 sql 區塊
├── api/
│   ├── openapi.yaml               # HTTP API 的唯一契約（根檔；可用 $ref 拆到 paths/、schemas/，CI 以 redocly bundle 合併）
│   ├── paths/                     # 依模組拆分的路徑定義：party.yaml、guild.yaml…
│   ├── schemas/                   # 共用 schema：Problem、ErrorCode、分頁…
│   ├── events.yaml                # 即時事件 payload 的唯一契約（只有 components/schemas）
│   ├── oapi-codegen.yaml          # 產生 internal/apigen 的設定
│   └── oapi-codegen.events.yaml   # 產生 internal/eventgen 的設定
├── cmd/
│   └── oneshort/
│       └── main.go                # 只解析子指令，呼叫 internal/app；不得有其他邏輯
├── db/
│   ├── catalog/                   # 參照資料（maps、raid_targets、job_classes）JSON，由 seed-catalog 寫入
│   ├── migrations/                # goose SQL：00001_baseline.sql、00002_xxx.sql…
│   └── queries/
│       ├── identity/*.sql         # sqlc 查詢，依模組分目錄
│       ├── party/*.sql
│       └── …
├── deploy/
│   ├── Dockerfile
│   ├── compose.yaml               # 唯一的正式部署描述
│   └── compose.local.yaml         # 本機：PostgreSQL + Redis
├── docs/
│   ├── design/  framework/  adr/  legacy-specs/
├── internal/
│   ├── app/                       # 組裝根（composition root）
│   │   ├── config.go              # 讀設定
│   │   ├── wiring.go              # 建立 platform 元件與所有模組，注入跨模組依賴
│   │   ├── http.go                # 組合 handler、掛中介層、啟動 HTTP/WS
│   │   ├── worker.go              # 啟動 outbox 派送者與排程器
│   │   └── commands.go            # 子指令：api / worker / all / migrate / seed / import-legacy
│   ├── apigen/                    # oapi-codegen 產物：HTTP models + strict server（禁止手改）
│   ├── eventgen/                  # oapi-codegen 產物：即時事件 payload 型別（禁止手改）
│   ├── kernel/                    # 跨模組共用的穩定值型別（無 I/O）
│   │   ├── jobclass/              # 職業 ID、OR 條件比對
│   │   ├── level/                 # 等級範圍 1–200
│   │   └── gamecalendar/          # 遊戲時區、週期、336 時段
│   ├── platform/                  # 技術元件（不含業務知識）
│   │   ├── apperr/                # 統一錯誤型別
│   │   ├── config/                # 設定 struct 定義與驗證
│   │   ├── db/                    # pgxpool、Tx、Querier、交易管理、錯誤分類
│   │   ├── outbox/                # Enqueue、派送者
│   │   ├── realtime/              # Event 型別、Redis pub/sub bus、WebSocket gateway、RoomAuthorizer 註冊
│   │   ├── scheduler/             # leader 選舉、interval/cron 工作、job_runs
│   │   ├── httpx/                 # 中介層、problem+json、cookie、client IP、存取等級
│   │   ├── idempotency/           # Idempotency-Key 中介層與交易內登記
│   │   ├── ratelimit/             # GCRA（Redis）+ 記憶體退回
│   │   ├── principal/             # Principal 型別與 ctx 存取
│   │   ├── clock/                 # Clock 介面（測試可固定時間）
│   │   ├── crypto/                # AEAD keyring、token 產生與雜湊
│   │   ├── sanitize/              # bluemonday policy、純文字正規化與字元數
│   │   ├── objectstore/           # S3 相容預簽
│   │   ├── observability/         # slog、Prometheus、OpenTelemetry 初始化
│   │   └── testkit/               # 測試用：容器、模板資料庫、fixture 建構器
│   ├── identity/                  # 業務模組（內部結構見 framework/03）
│   ├── catalog/
│   ├── party/
│   ├── guild/
│   ├── guide/
│   ├── messaging/
│   ├── moderation/
│   ├── stats/
│   └── ocr/
└── scripts/
    └── archcheck/                 # CI 架構檢查（跨 schema 引用、套件相依）
```

## 2. 子指令

| 指令 | 說明 |
|---|---|
| `oneshort api` | HTTP + WebSocket |
| `oneshort worker` | outbox 派送 + 排程（leader 選舉） |
| `oneshort all` | 以上兩者，同一程序 |
| `oneshort migrate up\|down\|status` | goose migration |
| `oneshort seed` | 本機測試資料（`APP_ENV=local` 才允許） |
| `oneshort seed-catalog` | 參照資料 upsert（部署流程的一部分，冪等） |
| `oneshort import-legacy --source=…` | 一次性舊資料匯入（見 [design/08](../design/08-intentional-changes-and-migration.md#2-資料搬遷)） |

## 3. 命名規則

| 對象 | 規則 | 例 |
|---|---|---|
| Go 套件 | 小寫單字，與目錄同名；不用底線 | `httpapi`、`gamecalendar` |
| 模組根套件 | 模組名 | `party`、`guild` |
| 模組內子套件 | 固定名稱：`domain`、`app`、`store`、`httpapi`、`jobs`、`module` | `internal/party/app` |
| 組裝根引用多個模組子套件時的別名 | `<模組><子套件>` | `partymodule`、`guildmodule` |
| 檔案 | snake_case；用例一檔一個，以用例命名 | `review_application.go` |
| 測試檔 | 同名 + `_test.go`；整合測試另加 `//go:build integration` | `review_application_test.go` |
| 用例方法 | 動詞開頭的 PascalCase | `ReviewApplication` |
| 查詢方法 | `Get`（單筆、找不到回錯誤）、`Find`（單筆、找不到回 nil）、`List`（多筆）、`Count` | `ListOpenPartiesByGuild` |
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
| 環境變數 | 全大寫 snake，依區塊加前綴 | `DB_URL`、`SESSION_COOKIE_SAMESITE` |
| 排程工作名 | `<模組>.<kebab-case>` | `party.lifecycle-sweep` |

## 4. 產生碼

| 產物 | 來源 | 位置 | 指令 |
|---|---|---|---|
| API models 與 strict server 介面 | `api/openapi.yaml` | `internal/apigen/` | `make generate` |
| 即時事件 payload 型別 | `api/events.yaml` | `internal/eventgen/` | `make generate` |
| 查詢程式碼 | `db/queries/<模組>/*.sql` + `db/migrations` | `internal/<模組>/store/sqlcgen/` | `make generate` |

- 產生碼一律提交進 repo，CI 會重新產生並檢查沒有差異。
- 禁止手改產生碼；要改就改來源。
