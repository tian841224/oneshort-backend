---
description: Discord 綁定衝突的處理、移除帳號合併後的歷史資料與降版限制
covers:
  - internal/identity/discord_link.go
  - internal/identity/discord_integration_test.go
  - db/queries/identity/direct.sql
  - db/migrations/20261220120000_identity_drop_merge_intents.sql
---

# ADR-DRAFT-40：移除帳號合併，保留歷史帳號的識別與過濾

- 狀態：草稿。依 2026-12-20 已確認的 [C173](../design/08-confirmed-decisions.md#1-已確認決策) 補記，取代 [ADR-DRAFT-32](ADR-DRAFT-32-member-merge-locks.md)。
- 日期：2026-12-21
- 範圍：identity、guild、party、messaging

## 背景

過去，會員要綁定另一個帳號使用中的 Discord 時，可以預覽並確認合併。合併交易須協調兩個帳號的角色、公會資格、隊伍與通知。C173 改為由原帳號先解除綁定，再由另一個帳號綁定。

## 決策

- 移除合併預覽、`merge_token`、`POST /me/account-merges` 與 `identity.merge_intents`。不再移轉兩個帳號間的資料，原有 Discord 登入流程不變。
- 綁定沿用 [ADR-DRAFT-29](ADR-DRAFT-29-discord-ban-lock.md) 的身分鎖。依提出綁定的帳號目前的狀態處理。
  - 已綁定同一個 Discord 時，通過帳號封禁檢查後直接成功。
  - 已綁定另一個 Discord 時，直接回 409 `IDENTITY_DISCORD_ALREADY_LINKED`，不撤銷 session。
  - 尚未綁定時，先檢查帳號與目標 Discord 的封禁。檢查通過後，若目標 Discord 已綁在其他帳號，回 409 `IDENTITY_DISCORD_TAKEN`，雙方 session 都保留。否則建立綁定。
  - 上述封禁檢查命中時，回 403 `IDENTITY_ACCOUNT_BANNED`，只撤銷提出綁定者的所有 session。
- 保留已合併的來源帳號與 `identity.accounts.merged_into`，讓 session 和私訊查詢繼續排除這些帳號。保留既有的 `identity.direct_peers_v` 檢視表及其過濾條件，避免連帶移除跨模組讀取介面。目前沒有查詢使用這個檢視表，私訊資格由 `FindDirectAccount` 另行重驗。

## 考慮過的方案（含被拒理由）

| 方案 | 安全性 | 維護性 | 效能 |
|---|---|---|---|
| 只隱藏合併入口 | 舊用戶端仍能要求移轉資料，違反 C173 | 仍須維護跨模組鎖順序和重驗規則 | 保留合併交易與清理工作 |
| 移除合併流程並清除歷史標記 | 來源帳號可能重新通過帳號存續檢查 | 需逐一調整查詢與相依檢視表 | 需額外處理歷史資料 |
| 移除合併流程，保留歷史標記（採用） | 由原帳號控制解綁，歷史帳號仍受過濾 | 移除合併專用鎖定流程，保留既有讀取條件 | 綁定衝突不再需要合併預覽或寫入確認憑證 |

## 後果（好處／代價）

會員須能登入原帳號，且解綁後仍須有可用的登入方式。解除綁定不會移轉角色、公會資格或隊伍，也不會拆回過去已合併的帳號。

刪表前須停用仍會存取 `merge_intents` 的舊版程式。若需回復舊版，先降版重建空表、約束及索引。[該筆 migration](../../db/migrations/20261220120000_identity_drop_merge_intents.sql) 無法還原已刪除的確認憑證，舊版使用者須重新發起合併。

## 驗證方式

- 用兩個帳號綁定同一個 Discord，核對原綁定、雙方 session、封禁優先順序及解綁後重新綁定的結果。並行綁定時只能有一個帳號成功。
- 在一次性資料庫執行降版與再升版，確認降版重建約束與索引，再升版後表已移除。

## 相關文件

- [身分與 session](../design/02-identity-and-session.md)
- [私訊房與帳號配對](ADR-DRAFT-34-direct-rooms.md)
