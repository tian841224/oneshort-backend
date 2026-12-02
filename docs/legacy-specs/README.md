# 舊系統業務規格（唯讀基準）

本目錄是舊後端 `oneshort-backend` 的業務規格副本，作為新系統「相同功能」的基準。

| 項目 | 值 |
|---|---|
| 來源 repo | `tian841224/oneshort-backend` |
| 來源 commit | `e474c97fc26fa265c42226d6e87ecb0e398b98c5`（master，2026-11-27） |
| 複製範圍 | `docs/specs/*.md` → `specs/`；`docs/party-lifecycle.md`、`docs/guild-workflows.md`、`docs/websocket-protocol.md`、`docs/event_contract.md`、`docs/data_flow.md`、`docs/features.md` → 本目錄 |

## 使用規則

- **唯讀**：不得修改這些檔案。新系統的行為若與這裡不同，必須記錄在 [design/08 刻意變更清單](../design/08-intentional-changes-and-migration.md)。
- **只取業務規則**：描述 Redis／SQL 雙儲存、補償、快取修補、舊 API 路徑（`/api/v2`）、JWT／refresh、projection receipt 等的段落，是舊架構的實作細節，新系統不實作。
- **連結**：檔案內指向舊 repo 其他文件的相對連結（例如 `../features.md`、各 `*-review-*.md`、`architecture.md`）在本 repo 中不存在。需要時請到來源 repo 的上述 commit 查閱。
- `websocket-protocol.md`、`event_contract.md` 只用來對照舊事件與房間的用途；新的訊息格式以 [design/05](../design/05-realtime-notification-chat.md) 與 `api/events.yaml` 為準。
