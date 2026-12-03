# OneShort Server

OneShort 遊戲組隊平台的新後端：以與舊後端（`oneshort-backend-old`，原名 `oneshort-backend`）**相同的功能**、**完全重新設計**的架構重寫。Go 模組化單體，PostgreSQL 是唯一業務資料來源，Redis 只做 pub/sub、限流、在線狀態。

**目前狀態：Phase 1（身分）。** Phase 0 除 0.4 catalog 外已完成，Phase 1 的 1.1（Redis、限流）已完成，進度見 [roadmap](docs/roadmap.md)。

**Demo 後端**：<https://oneshort-demo-api.tian1224.com/>（健康檢查 [`/readyz`](https://oneshort-demo-api.tian1224.com/readyz)；`develop` → `demo` 的 PR 合併後自動部署）。開發前請先讀 [AGENTS.md](AGENTS.md)，本機啟動方式見 skill [`local`](.claude/skills/local/SKILL.md)。

## 專案常數（全文件唯一定義處）

| 項目 | 值 | 備註 |
|---|---|---|
| Repo 名稱 | `oneshort-backend`（2026-12-02 由 `oneshort-server` 改名；舊後端改名為 `oneshort-backend-old`） | 若改名，只需改本表與 `go.mod` |
| Go module path | `github.com/tian841224/oneshort-backend` | 文件其他地方一律用相對套件路徑（如 `internal/party/app`） |
| 執行檔 | `oneshort` | 單一 binary，子指令見 [framework/02](docs/framework/02-project-layout.md) |
| HTTP API 前綴 | `/api/v3` | 與舊系統 `/api/v2` 區隔，方便切換期並存 |
| WebSocket | `/ws` | |
| Session cookie | `oneshort_session` | |
| 遊戲時區 | `Asia/Taipei`（`kernel/gamecalendar` 的程式常數） | 所有「每日／每週」計算的唯一時區來源 |

## 文件地圖

| 你要做的事 | 先讀 |
|---|---|
| 任何開發工作 | [AGENTS.md](AGENTS.md) → skill [`oneshort-architecture`](.claude/skills/oneshort-architecture/SKILL.md)；工作流程 skill 清單見 AGENTS.md §2 |
| 了解為什麼要重寫、整體決策 | [design/00-overview](docs/design/00-overview.md) |
| 系統拓樸、模組地圖、資料所有權、鎖順序 | [design/01-system-architecture](docs/design/01-system-architecture.md) |
| 帳號、訪客、session | [design/02-identity-and-session](docs/design/02-identity-and-session.md) |
| 隊伍 | [design/03-party](docs/design/03-party.md) |
| 公會與配對 | [design/04-guild](docs/design/04-guild.md) |
| 即時推播、通知、聊天 | [design/05-realtime-notification-chat](docs/design/05-realtime-notification-chat.md) |
| 攻略、管理後台、統計、參照資料 | [design/06-supporting-modules](docs/design/06-supporting-modules.md) |
| 完整 API 清單與舊端點對照 | [design/07-api-surface](docs/design/07-api-surface.md) |
| 刻意行為變更、資料搬遷與切換 | [design/08-intentional-changes-and-migration](docs/design/08-intentional-changes-and-migration.md) |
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

## 功能基準（相同功能的定義）

- **業務規則的基準是舊系統的業務邏輯**，整理在各 design 文件末尾的「附錄：…業務規則」（帳號與角色在 design/02、隊伍在 03、公會在 04、通知與聊天在 05、攻略／管理／在線統計在 06、跨模組欄位範圍在 01）。新系統只需業務邏輯與舊系統一致，不必沿用舊系統的程式設計。
- **design 文件的本文與 `docs/framework/` 描述「架構」與「刻意變更」**。實作某條業務規則時，先查該 design 文件的附錄，再查 [design/08 刻意變更清單](docs/design/08-intentional-changes-and-migration.md)；兩者衝突時以刻意變更清單為準。附錄中標「⚠ 待確認」的條目，實作前先問使用者。
- 舊系統中描述 Redis／SQL 雙儲存、補償、快取修補的段落，屬於舊架構的實作細節，**不是**業務規則，新系統不實作。

## 尚未完成的事項

- **ADR 正式編號**：`docs/adr/` 是草稿，需依 [adr/README](docs/adr/README.md) 在父協調 repo（`oneshort/docs/decisions/`）正式編號並更新索引。
- **Phase 0 剩下的項目**：0.4 catalog、0.7（catalog 的 `app/ports`）、0.9 最小 Demo，見 [roadmap](docs/roadmap.md)。
- **自訂網域**：`tian1224.com`（子網域見 [framework/10 §5](docs/framework/10-deployment-environments.md#5-網域與-cookie)）；Demo 後端已設定完成，前端（Vercel）與正式環境尚未設定。
- **Repo 來源**：本 repo 的初始內容，是對舊後端 `oneshort-backend-old` 做完整分析後整理出的重新設計；各 design 文件的業務規則附錄是從舊系統規格（`oneshort-backend-old` commit `e474c97`）萃取的業務邏輯。
