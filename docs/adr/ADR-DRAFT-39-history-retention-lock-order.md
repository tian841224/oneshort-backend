---
description: 已關閉隊伍每日整隊刪除時，先刪公會配對對照再由 CASCADE 刪子表的鎖順序例外，以及它與訪客清除的死鎖處理
covers:
  - internal/party/retention.go
  - internal/guild/retention.go
  - db/queries/party/retention.sql
  - db/queries/guild/retention.sql
  - db/queries/identity/cleanup.sql
  - internal/app/history_retention_integration_test.go
---

# ADR-DRAFT-39　歷史資料保留清理的鎖順序例外

- 狀態　草稿
- 日期　2026-12-20
- 範圍　party、guild、identity

## 背景

C174 讓 `party.closed-retention` 每日整隊刪除關團滿 7 天的隊伍。公會配對產生的隊伍被 `guild.guild_match_run_parties` 以 `ON DELETE RESTRICT` 外鍵參照（[ADR-DRAFT-25](ADR-DRAFT-25-match-run-foreign-keys.md)），必須先刪對照才能刪隊伍。全域鎖順序（[design/01 §6](../design/01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則)）把 `party.parties` 與其子表排在 `guild` 之後的葉節點之前，對照屬於較後面的層級，卻要先於隊伍的子表被刪除。

另一個寫入者是 `identity.guest-purge`：`DeleteExpiredGuestAccount` 刪除參與的隊伍都已關閉超過 72 小時的訪客帳號，帳號刪除透過 `ON DELETE CASCADE` 外鍵刪除隊伍的成員、申請、看房紀錄與密碼授權，不先鎖 `party.parties`。

## 決策

- 清理交易先以 `FOR UPDATE SKIP LOCKED` 鎖住 `party.parties`（每批最多 100 支），在同一交易呼叫 `guild.RemoveMatchRunPartyLinks` 刪除對照，再整隊刪除，由 CASCADE 連動刪除子表。這是全域順序的一個明確例外，只限這個清理；不取得公會鎖，因為已關閉的隊伍不會再被配對寫入。
- 已關閉隊伍的子表另有訪客清除這個寫入者。兩邊可能以相反順序等待同一批子表列而死鎖，PostgreSQL 會中止其中一方，排程器依既有規則重試，不會損壞資料。
- 配對紀錄的清理與隊伍刪除分在不同交易，只鎖要刪的紀錄。

## 考慮過的方案

| 方案 | 安全性 | 維護性 | 效能 |
|---|---|---|---|
| 照全域順序，先取公會鎖再鎖隊伍 | 最嚴謹，但清理要為每支隊伍取公會鎖，與公會操作爭鎖 | 需要每支隊伍所屬公會與逐隊處理 | 每日量大時慢，批次小 |
| 把對照的外鍵改成 `ON DELETE CASCADE` | 失去 ADR-DRAFT-25 要求「禁止刪除被參照的隊伍」的保護 | 需要新 migration，推翻既有 ADR | 簡單 |
| 明確例外：鎖隊伍後先刪對照（採用） | 例外限於已關閉隊伍，死鎖由資料庫中止與重試處理 | 例外集中在一個清理，並登記在 design/01 §6 | 單批 100 支，一個交易 |

## 後果

好處：不改既有外鍵與全域順序，清理維持批次與 `SKIP LOCKED`。代價：與訪客清除之間理論上可能死鎖，需要依賴排程重試。

## 驗證方式

`TestHistoryRetention_GuildPartyDeletedWithLinkThenRun` 驗證先刪對照再刪隊伍；`TestHistoryRetention_LockedPartySkippedAndBatchesOfOneHundred` 驗證 `SKIP LOCKED` 與批次大小；`TestHistoryRetention_PartialFailureAndCancellation` 驗證批次失敗回報部分失敗。

## 相關文件

- [資料庫、交易與鎖](../framework/04-data-and-transactions.md)
- [系統架構 §6](../design/01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則)
