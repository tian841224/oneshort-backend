# OneShort Server

OneShort 遊戲組隊平台的後端服務，採用 Go 模組化單體架構，以 PostgreSQL 作為唯一業務資料來源，Redis 只負責 pub/sub、限流與在線狀態。

**Demo 後端**：<https://oneshort-demo-api.tian1224.com/>（健康檢查 [`/readyz`](https://oneshort-demo-api.tian1224.com/readyz)；`develop` → `demo` 的 PR 合併後自動部署）。開發前請先讀 [AGENTS.md](AGENTS.md)，本機啟動方式見 skill [`local`](.claude/skills/local/SKILL.md)。

## 主要功能

- **身分與帳號（`identity`）**：拋棄式訪客 session、角色代碼＋PIN 快速登入、Discord OAuth 登入／綁定與訪客帳號合併、多角色切換與管理。
- **組隊系統（`party`）**：整合一般、快速、預約與公會隊伍，支援申請與審核、席位配置、密碼保護、在線確認（liveness）與參與歷史。
- **公會與配對（`guild`）**：公會建立與成員職務管理、公告、個人行事曆、BOSS 設定、自動配對演算法與草案生成隊伍。
- **即時推播、通知與聊天（`realtime` / `messaging`）**：透過 WebSocket（`/ws`）與 transactional outbox 提供房間訂閱與即時更新，並支援站內通知（含偏好設定）與大廳／隊伍／公會聊天。
- **攻略、管理與輔助（`guide` / `moderation` / `catalog` / `stats`）**：地圖與 BOSS 攻略及隊伍互動狀態、管理後台（封禁、全站公告、跑馬燈、問題回報與 Telegram 通知）、遊戲參照資料目錄、在線人數與統計摘要。

## 專案常數（全文件唯一定義處）

| 項目 | 值 | 備註 |
|---|---|---|
| Repo 名稱 | `oneshort-backend` | 若改名，只需改本表與 `go.mod` |
| Go module path | `github.com/tian841224/oneshort-backend` | 文件其他地方一律用相對套件路徑（如 `internal/identity`、`internal/party`） |
| 執行檔 | `oneshort` | 單一 binary，子指令見 [framework/02](docs/framework/02-project-layout.md) |
| HTTP API 前綴 | `/api/v3` | |
| WebSocket | `/ws` | |
| Session cookie | `oneshort_session` | |
| 遊戲時區 | `Asia/Taipei`（`kernel/gamecalendar` 的程式常數） | 所有「每日／每週」計算的唯一時區來源 |

## 文件地圖

| 你要做的事 | 先讀 |
|---|---|
| 任何開發工作 | [AGENTS.md](AGENTS.md) → skill [`oneshort-architecture`](.claude/skills/oneshort-architecture/SKILL.md)；工作流程 skill 清單見 AGENTS.md §2 |
| 整體架構與核心決策 | [design/00-overview](docs/design/00-overview.md) |
| 系統拓樸、模組地圖、資料所有權、鎖順序 | [design/01-system-architecture](docs/design/01-system-architecture.md) |
| 帳號、訪客、session | [design/02-identity-and-session](docs/design/02-identity-and-session.md) |
| 隊伍 | [design/03-party](docs/design/03-party.md) |
| 公會與配對 | [design/04-guild](docs/design/04-guild.md) |
| 即時推播、通知、聊天 | [design/05-realtime-notification-chat](docs/design/05-realtime-notification-chat.md) |
| 攻略、管理後台、統計、參照資料 | [design/06-supporting-modules](docs/design/06-supporting-modules.md) |
| 完整 API 清單 | [design/07-api-surface](docs/design/07-api-surface.md) |
| 行為變更清單與規範說明 | [design/08-intentional-changes-and-migration](docs/design/08-intentional-changes-and-migration.md) |
| 技術選型 | [framework/01-tech-stack](docs/framework/01-tech-stack.md) |
| 目錄結構與命名 | [framework/02-project-layout](docs/framework/02-project-layout.md) |
| 模組內部分層與相依規則 | [framework/03-module-anatomy](docs/framework/03-module-anatomy.md) |
| 資料庫、交易、鎖 | [framework/04-data-and-transactions](docs/framework/04-data-and-transactions.md) |
| API 契約、錯誤、分頁、冪等 | [framework/05-api-conventions](docs/framework/05-api-conventions.md) |
| 事件、outbox、WebSocket、排程工作 | [framework/06-events-and-jobs](docs/framework/06-events-and-jobs.md) |
| 授權、輸入處理、限流、機密 | [framework/07-security](docs/framework/07-security.md) |
| 測試與 CI 關卡 | [framework/08-testing-and-quality](docs/framework/08-testing-and-quality.md) |
| 設定、觀測、部署 | [framework/09-operations](docs/framework/09-operations.md) |
| 部署環境規劃（Demo／正式） | [framework/10-deployment-environments](docs/framework/10-deployment-environments.md) |
| 監控、儀表板與告警 | [framework/11-observability](docs/framework/11-observability.md) |
| 資安測試與 CI 資安關卡 | [framework/12-security-testing](docs/framework/12-security-testing.md) |
| 細部慣例（命名、錯誤、Git） | [framework/13-conventions](docs/framework/13-conventions.md) |
| 參照索引（照著寫的範例） | [framework/14-reference-index](docs/framework/14-reference-index.md) |
| 開發順序與進度 | [roadmap](docs/roadmap.md)、[progress log](docs/progress/log.md) |
| 決策紀錄 | [adr/README](docs/adr/README.md) |
