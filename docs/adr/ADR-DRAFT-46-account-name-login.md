---
description: 註冊帳號的存放位置、與 PIN 的約束及申領鎖序
covers:
  - db/migrations/20261222060000_identity_account_name.sql
  - db/queries/identity/quick_login.sql
  - internal/identity/quick_login.go
  - internal/identity/character.go
  - internal/identity/dev.go
  - internal/identity/seed.go
---

# ADR-DRAFT-46　註冊帳號放在帳號資料表，與遊戲角色分開

- 狀態　草稿
- 日期　2026-12-22
- 範圍　identity、HTTP 契約、資料庫鎖

## 背景

快速登入原本以角色的登入代碼識別帳號，註冊會員時必須同時建立遊戲角色，刪改角色也會牽動登入。[C181](../design/08-confirmed-decisions.md) 要求會員註冊與建角分開，登入一律使用註冊帳號與 PIN。目前沒有任何會員，不需要搬移或相容舊代碼。

## 決策

1. 在 `identity.accounts` 新增 `account_name`，以 `accounts_account_name_uq` 保證非空值唯一，並移除 `characters.code`。
2. 以 `accounts_pin_account_name_ck` 要求 `account_name` 與 `pin_hash` 同時存在或同時為空。快速登入可用與否只看 PIN，不需要另外判斷角色。
3. 申領註冊帳號時，依序取得呼叫者帳號鎖、`pg_advisory_xact_lock(1869835591, hashtext(account_name))`、角色鎖、玩家代碼鎖。取得鎖後以獨立敘述查詢占用，理由同 [ADR-DRAFT-45](ADR-DRAFT-45-player-code-lock.md)，避免唯一索引錯誤將註冊帳號寫入資料庫日誌。
4. migration 發現已有 PIN 的帳號就中止，不自行產生註冊帳號。降版時若仍有註冊帳號也中止，避免會員失去登入方式。

## 考慮過的方案

| 方案 | 安全性 | 維護性 | 執行成本 |
|---|---|---|---|
| 在 `accounts` 加欄位（採用） | 約束直接保證註冊帳號與 PIN 成對 | 帳號資料集中，沿用既有帳號鎖 | 登入少一次角色關聯查詢 |
| 另建登入名稱資料表 | 成對關係跨表，無法用單列約束保證 | 每個帳號至多一筆，多一張表與關聯卻沒有對應需求 | 登入與升級多一次讀寫 |
| 沿用角色代碼，另開沒有角色的註冊 | 登入識別仍掛在公開的角色上 | 沒有角色的會員沒有登入識別 | 與現況相同 |

## 後果

註冊帳號與公開的玩家代碼完全分開，角色異動不影響登入。跑過示範資料的環境無法直接升版，須清空重建。註冊帳號目前不能變更，日後若開放改名，需另外處理登入中的查詢與鎖定順序。

## 驗證方式

`TestIdentitySchema_AccountNameMigration` 在一次性資料庫驗證升版、降版及兩種中止條件。`TestIdentityKeyConflict_PendingTransaction` 讓兩筆請求同時申領，確認只有一筆成功、沒有觸發唯一索引錯誤，日誌也沒有註冊帳號。

## 相關文件

- [身分與 Session](../design/02-identity-and-session.md)
- [交易與鎖](../framework/04-data-and-transactions.md)
- [ADR-DRAFT-45](ADR-DRAFT-45-player-code-lock.md)
