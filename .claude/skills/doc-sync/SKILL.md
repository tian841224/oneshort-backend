---
name: doc-sync
description: 在 OneShort Server repo 改了業務規則、API、資料表、事件、排程工作、模組公開介面，或修改任何 docs/ 文件之後使用。找出同一個任務內必須一起更新的文件，並檢查有沒有留下互相矛盾或過期的敘述。
---

# doc-sync：文件同步

規則來源：`AGENTS.md` §6（文件同步）、§3（文件路由）、鐵則 15。

## 1. 依變更找出要更新的文件

| 變更 | 一起更新 |
|---|---|
| API | `api/openapi.yaml`（與 `Routes()`、request／response struct 同步，不另寫範例 JSON）；路徑清單變動時更新 `docs/design/07-api-surface.md` |
| 表、view、約束 | 對應模組的 design 文件資料表段落；跨模組 view 要登記欄位 |
| 模組公開介面 | 對應 design 文件的「對其他模組的公開介面」表；跨模組相依變動時更新 `docs/design/01-system-architecture.md` §4 相依表 |
| 事件、房間 | `internal/events` + `api/events.yaml` + `docs/design/05-realtime-notification-chat.md` |
| 排程工作 | `docs/framework/06-events-and-jobs.md` §4.3 工作清單 |
| 刻意偏離舊行為 | `docs/design/08-intentional-changes-and-migration.md` 刻意變更清單（**需使用者同意**） |
| 業務規則確認或改變 | 對應 design 文件（含附錄）；若是 design/00 §5 的待確認事項，結論寫進設計文件並從 §5 刪除 |
| 設定、環境變數 | `docs/framework/09-operations.md` §1、`.env.example`、`internal/platform/config` 的環境設定 |
| 部署、監控 | `docs/framework/10-deployment-environments.md`、`11-observability.md` |
| 規則、流程、慣例 | `AGENTS.md`、`docs/framework/13-conventions.md`，以及引用到它的 skill（`.claude/skills/*/SKILL.md`） |
| 架構取捨 | `docs/adr/`（見 skill `write-adr`） |

## 2. 檢查矛盾與過期內容

1. 用 `grep -rn '<關鍵字>' docs AGENTS.md README.md .claude/skills .github` 搜尋改動的名稱、數值、路徑、錯誤碼、事件名、章節編號，逐一確認其他地方的敘述一致。
2. 改了章節編號或標題時，搜尋指向該錨點的連結（`#<錨點>`）並一起修正。
3. 過期內容**同步修正或刪除**，不得留下矛盾敘述；不要只在新段落加「以此為準」。
4. 業務行為和 design 附錄不同時，確認已列在 design/08；沒有就停下來問使用者（鐵則 15）。

## 3. 回報

在 PR 內文的 `## 摘要` 列出同步更新了哪些文件；若影響前端契約，在 `## 影響前端契約` 列出。
