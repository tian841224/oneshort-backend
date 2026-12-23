---
description: 管理功能移到獨立後台後，本服務移除與保留的範圍、封禁執行方式、升降版限制，以及獨立後台寫入時的注意事項
covers:
  - db/migrations/20261222151221_remove_admin.sql
  - db/migrations/remove_admin_integration_test.go
  - internal/moderation/
  - internal/app/admin_removed_test.go
  - internal/app/account_bans_integration_test.go
---

# ADR-DRAFT-47　管理功能移到獨立後台，本服務只保留封禁檢查與公開內容

- 狀態　草稿。取代 [ADR-DRAFT-26](ADR-DRAFT-26-moderation-content.md) 與 [ADR-DRAFT-30](ADR-DRAFT-30-telegram-webhook.md)，部分取代 [ADR-DRAFT-29](ADR-DRAFT-29-discord-ban-lock.md) 的新增與解除封禁。獨立後台封禁後讓帳號登出的步驟已取代（by [ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md)）
- 日期　2026-12-22
- 範圍　identity、moderation、party、guild、platform/httpx、組裝根

## 背景

[C182](../design/08-confirmed-decisions.md#1-已確認決策) 決定由另外的獨立後台負責管理，本服務只判斷會員或訪客。原本的管理能力分散在 21 個 `/admin/*` 路由與 Telegram 機器人，並讓一般登入 session 帶有全站管理權。正式環境尚未部署，沒有真實會員，契約可以直接變更。

## 決策

- 移除全部管理路由、Telegram webhook 與指令、`accounts.is_admin`、固定系統帳號、`admin` 存取等級，以及只有管理功能會呼叫的封禁、關隊、解散公會與管理列表程式。
- 移除只供 Telegram 使用的 Origin 例外。所有非安全方法都必須帶白名單內的 `Origin`。
- 保留 `identity.bans`，登入、綁定、解除綁定與升級照常檢查，命中時撤銷該帳號所有 session。到期或解除的封禁永久保留（C174）。
- 保留公告、跑馬燈、回報與回報公開範圍紀錄的資料表、約束、索引與操作者外鍵。操作者如何記錄由獨立後台規劃時決定。
- `parties.close_reason` 保留 `ADMIN`，讓既有資料仍可讀取，本服務不再寫入。
- 移除系統帳號前先檢查參照。公告與跑馬燈的作者由外鍵設為空值，回報隱藏紀錄仍有參照時中止升版，不改寫稽核紀錄。

## 考慮過的方案（含被拒理由）

| 方案 | 安全性 | 維護性 | 效能 |
|---|---|---|---|
| 只取消掛載管理路由，保留程式與權限欄位 | 管理資格仍綁在玩家 session，重新掛載就恢復全站權限 | 要持續維護沒有呼叫端的程式、測試與契約 | 無差異 |
| 移除路由，保留封禁、關隊等用例供獨立後台日後呼叫 | 沒有呼叫端的高權限入口留在程式內 | 後台要直接寫資料庫或呼叫內部 API 尚未決定，預留的介面可能不合用 | 無差異 |
| 全部移除，只留資料表與封禁檢查（採用） | 玩家 session 不再可能取得管理權，也少了一個略過 Origin 檢查的入口 | 程式與契約只剩玩家功能，管理介面依後台的實際需要再設計 | 少一個每日清理工作 |

## 後果（好處／代價）

- 獨立後台完成前，無法發布公告、處理回報、封禁或強制關閉隊伍與公會。
- 舊版程式依賴 `accounts.is_admin`，不能與新版 schema 並存。升降版步驟見 [framework/09 §6.1](../framework/09-operations.md#61-回滾)。

獨立後台若直接寫入資料庫，須自行處理本服務原本負責的事：

- **封禁**　只寫入 `identity.bans` 不會中斷已登入的連線，要到下一次登入、綁定、解除綁定或升級才撤銷。需要立即登出時，要在同一交易撤銷 session，提交後經 `rt:control` 廣播 `session.revoked`。
- **Discord 封禁**　先以獨立敘述取得 `pg_advisory_xact_lock(1869835589, hashtext(<Discord ID>))`，再鎖定帳號，否則可能與首次登入或綁定同時完成。
- **公告與跑馬燈**　公開內容改變時要在同一交易寫入 outbox（`system.announcements.changed`、`system.notice.updated`），前端才會重讀。兩者最初都可能沒有資料列可鎖，須自行避免並行寫入。
- **關隊與解散公會**　涉及席位、待審申請、通知與訂閱撤銷，不能只改狀態欄位。

## 驗證方式

- `internal/app/admin_removed_test.go` 核對所有組裝方式都沒有管理路由與 webhook，契約沒有 `admin` 存取等級及 `is_admin`。
- `internal/app/account_bans_integration_test.go` 直接寫入封禁，驗證快速登入與 Discord 登入都回 403、撤銷全部 session 與連線、保留公會與隊伍，以及解除或到期後可重新登入。
- `db/migrations/remove_admin_integration_test.go` 在一次性資料庫驗證升降版、作者設為空值、參照阻擋與示範公告的處理。

## 相關文件

- [公開內容與問題回報](../design/06-supporting-modules.md#3-moderation公開內容與問題回報)
- [封禁規則](../design/02-identity-and-session.md#6-封禁)
