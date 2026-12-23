---
description: 訪客透過 Discord 升級時，如何分開辨認、確認及一次性消費授權
covers:
  - internal/identity/discord_upgrade.go
  - internal/identity/discord_login.go
  - internal/identity/oauth_state.go
  - internal/identity/http_discord.go
  - internal/app/discord_upgrade_integration_test.go
  - db/migrations/20261221141817_pending_discord_upgrade.sql
---

# ADR-DRAFT-44　Discord 先辨認身分，再由原訪客確認角色並升級

- 狀態　草稿。session 改存 Redis 後，第 3 點的 session 在交易前核對，提交後才撤銷舊 session 並換發（[ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md)）
- 日期　2026-12-21
- 範圍　identity、HTTP 契約

## 背景

依 [C178、C179](../design/08-confirmed-decisions.md)，訪客登入既有會員應直接切換帳號，只有升級原帳號時才需確認角色並補上玩家代碼。Discord 回呼前尚不知道帳號歸屬。玩家代碼若已被占用，使用者需要在保留訪客身分的情況下修改重送。

## 決策

1. 發起登入時把原訪客 session ID 簽入 OAuth 狀態 cookie，OAuth URL 繼續只送隨機 state 與 PKCE challenge。交易外完成一次 Discord 交換。已綁定的登入及非訪客註冊仍回 200。
2. 未綁定且為原訪客才回 202。以 session ID 為鍵，資料庫暫存 Discord 識別、授權編號、一次性隨機權杖的雜湊與 5 分鐘期限。回應只給授權編號、期限與訪客摘要。權杖只放在升級端點專用的 Secure、HttpOnly、SameSite=Lax cookie。後續新授權取代同一 session 的舊授權。
3. 分頁送回原授權編號，搭配兩個 cookie 共同核對。確認請求先依 [ADR-DRAFT-29](ADR-DRAFT-29-discord-ban-lock.md) 取得 Discord 身分鎖，再取得帳號與角色鎖，重驗 session、授權期限、綁定歸屬與封禁。帳號與訪客主角色都使用 `FOR NO KEY UPDATE`，確認遭封禁而等待隊伍鎖時，允許隊伍交易檢查通知收件人與發動角色的外鍵。消費授權、更新原帳號和角色、綁定 Discord、撤銷全部舊訪客 session 並換發會員 session 都在同一交易完成。
4. 角色資料或玩家代碼衝突回滾，保留剩餘授權時間。取消後由使用者停止送出確認，原訪客與席位保留。過期授權即時失效，`identity.guest-expiry` 分批清理。成功回 200 時才切換為會員，確認請求不重放冪等回應。
5. Discord 綁定用唯一約束判斷歸屬。若確認時發現有效封禁，在同一把身分鎖下再次確認歸屬。其他帳號已綁定時一律只消耗授權，回 409 並保留訪客，對方稍後解除綁定也不恢復舊授權。Discord 仍未綁定且遭封禁時，依 C176 在同一筆交易消耗授權、結束訪客並釋放隊伍資格，優先於玩家代碼衝突。回呼及確認只有在封禁確實結束原訪客時才於 403 清除兩個 cookie 並送出身分變更標頭。

## 考慮過的方案

| 方案 | 安全性 | 維護性 | 執行成本 |
|---|---|---|---|
| 回呼立刻綁定，登入後才補資料 | 確認前就取得會員權限，違反 C179 | 所有會員權限入口都須辨認未完成升級狀態 | 一次登入後還要寫入角色資料 |
| 將 Discord 識別與時效全放入簽章 cookie | 只靠簽章不能判斷是否已被取代，也無法與角色異動原子提交 | 需要另一套重放及失效機制 | 仍須儲存消費紀錄 |
| 以資料庫暫存授權並由原分頁確認（採用） | session、cookie 和授權編號一起核對，避免同瀏覽器跨分頁誤綁。玩家代碼不經 OAuth | 沿用交易、角色升級、授權雜湊及排程清理 | 每個待確認訪客至多一筆暫存，每次確認增加一次短交易 |

## 後果

回呼增加 202 分支。分頁遺失授權編號、授權逾期或降版清除暫存時可重新發起登入。玩家代碼衝突不用重做 OAuth，舊的訪客 session 在確認成功後失效。

## 驗證方式

`internal/app/discord_upgrade_integration_test.go` 驗證跨 session、跨分頁、重試、重放、到期清理、封禁與併發。契約測試核對 202 不宣告身分變更，200 換發及 403 實際清除 session 時宣告身分變更。玩家代碼改為公開後（[C181](../design/08-confirmed-decisions.md)），待確認回應的訪客角色固定為 `player_code: null`。

## 相關文件

- [身分與 Session](../design/02-identity-and-session.md)
- [API 全覽](../design/07-api-surface.md)
- [安全規範](../framework/07-security.md)
