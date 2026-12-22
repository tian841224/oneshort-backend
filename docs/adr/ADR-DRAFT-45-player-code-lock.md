---
description: 玩家代碼的並行申領、唯一索引與撞碼日誌
covers:
  - db/queries/identity/character.sql
  - internal/identity/character.go
  - internal/identity/login.go
  - internal/identity/quick_login.go
  - internal/identity/dev.go
  - internal/identity/seed.go
  - internal/app/player_code_log_integration_test.go
---

# ADR-DRAFT-45　玩家代碼撞碼時避免資料庫記錄鍵值

- 狀態　草稿。可見範圍依 [C181](../design/08-confirmed-decisions.md) 改為公開，日誌仍不記錄玩家代碼。註冊帳號採用相同做法，見 [ADR-DRAFT-46](ADR-DRAFT-46-account-name-login.md)
- 日期　2026-12-21
- 範圍　identity、資料庫鎖

## 背景

[C178](../design/08-confirmed-decisions.md) 要求玩家代碼全域唯一且僅本人可見。在一次性 PostgreSQL 16 上，兩人使用同一代碼會觸發唯一鍵錯誤，伺服器已在 `DETAIL` 寫入代碼，應用程式只能控制之後的 409 回應。

## 決策

1. 保留非空值唯一索引 `characters_player_code_uq` 與格式約束。只在取得新代碼時，使用正規化後的完整值申領。單純切角、停用、維持原碼或釋放代碼不需要申領。
2. 登入和角色管理沿用原有的 Discord 身分、帳號及既有角色鎖序。在寫入玩家代碼前，以獨立敘述取得 `pg_advisory_xact_lock(1869835590, hashtext(player_code))`，直到交易結束。示範資料會先鎖定帳號，再依鎖鍵升序一次鎖齊所有候選代碼，之後插入角色時沿用 `ON CONFLICT DO NOTHING`。
3. 應用程式在 `READ COMMITTED` 的下一個敘述查詢完整代碼，看見前一筆申領交易提交的結果。雜湊碰撞只會延長等待。已占用時回滾交易，回傳 409 `IDENTITY_PLAYER_CODE_TAKEN`，保留訪客身分與尚未到期的 Discord 授權。若快速升級的註冊帳號也已被搶先註冊，優先回 409 `IDENTITY_ACCOUNT_NAME_TAKEN`。
4. 改碼及刪除提交後立即釋放舊碼。交易尚未提交時，其他申領者仍可能看到原本的占用。

## 考慮過的方案

| 方案 | 取捨 |
|---|---|
| 直接依賴唯一索引 | 能保證唯一，但錯誤日誌可能包含玩家代碼 |
| 先查詢占用，未鎖定再寫入 | 兩筆交易可能都看見尚未使用，仍會觸發唯一鍵錯誤 |
| 依代碼取得交易鎖後重查 | 沿用既有交易機制，避免預期的衝突產生資料庫錯誤。每次新申領多兩個資料庫敘述 |

## 後果

新增代碼寫入入口時須採用相同鎖序。直接對資料庫執行違反約束的 SQL 仍會報錯。唯一索引可阻止重複資料，日誌保護適用於遵守申領流程的寫入端。

## 驗證方式

`TestPlayerCodeConflict_NoDatabaseErrorOrLogValue` 讓兩筆不同帳號的 HTTP 請求同時等鎖，確認只有一方成功、另一方回 409，原持有人改碼後可立即重用。再檢查建角、快速登入註冊與兩種升級的撞碼回應，確認應用程式沒有記錄測試代碼，pgx 沒收到此唯一索引的錯誤。另在隔離資料庫內核對同時段的 PostgreSQL 日誌。

## 相關文件

- [身分與 Session](../design/02-identity-and-session.md)
- [交易與鎖](../framework/04-data-and-transactions.md)
- [安全規範](../framework/07-security.md)
