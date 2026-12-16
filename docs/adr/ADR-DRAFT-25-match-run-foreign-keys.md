---
description: 只允許公會配對來源與隊伍對照兩個外鍵在完整主鍵之外核對歸屬欄位
covers:
  - db/migrations/20261215072858_guild_match_runs.sql
  - db/migrations/guild_match_runs_integration_test.go
  - db/queries/guild/match_runs.sql
  - db/queries/party/create.sql
---

# ADR-DRAFT-25　以兩個複合外鍵約束公會、配對批次與隊伍的歸屬

- 狀態　草稿，例外範圍已由 Tian 於 2026-12-15 確認
- 日期　2026-12-15
- 範圍　guild、party

## 背景

配對紀錄按順序列出生成的隊伍，隊伍也保留來源批次。單欄外鍵能保證被引用的 ID 存在，卻仍允許甲公會的隊伍引用乙公會的批次，或將手動隊和其他批次的隊伍寫進歷史。現有規範限制跨模組外鍵只能指向對方主鍵，這兩處還需核對主鍵以外的歸屬欄位。

## 決策

只允許下列兩個跨模組外鍵在引用對方完整主鍵的同時多核對一個歸屬欄位。兩者皆採 `ON DELETE RESTRICT`。

| 外鍵 | 引用端 | 參照端 | 保證 |
|---|---|---|---|
| `parties_generated_by_match_run_id_fk` | `party.parties(guild_id, generated_by_match_run_id)` | `guild.guild_match_runs(guild_id, id)` | 配對來源必須屬於同一個公會 |
| `guild_match_run_parties_party_id_fk` | `guild.guild_match_run_parties(party_id, run_id)` | `party.parties(id, generated_by_match_run_id)` | 對照只能列出此批次實際生成的隊伍 |

兩張表保留單欄主鍵 `id`。新增 `guild_match_runs_guild_run_uq (guild_id, id)` 與 `parties_match_run_id_uq (generated_by_match_run_id, id)`。後者把批次 ID 放在索引第一欄，供反向查找使用。手動隊伍的來源為 NULL，不受批次外鍵限制，也不能成為配對結果。`parties_match_scope_ck` 限定有來源者必須是公會隊伍。

其他跨模組外鍵仍只指向對方主鍵。模組的讀寫權限、API 的 ID、交易歸屬與鎖順序不變。

## 考慮過的方案

| 方案 | 一致性 | 維護性 | 執行成本 |
|---|---|---|---|
| 保留單欄外鍵，由用例檢查歸屬 | 其他寫入途徑仍可建立錯配 | 每個寫入者都要重做檢查 | 可能多一次讀取 |
| 只在隊伍儲存批次與順序，改由公開查詢回傳 | 減少重複關聯，但同公會限制仍需另行處理 | 必須調整歷史查詢和現有模組邊界 | 歷史分頁要另外取得隊伍順序 |
| 上述兩個具名複合外鍵（採用） | 資料庫拒絕跨公會、跨批次及手動隊錯配 | 保留既有主鍵與對照表，例外限於兩個具名外鍵 | 多兩個唯一索引，寫入時檢查歸屬 |

## 後果

升版增加可空的隊伍來源與預設關閉的公會開關，舊程式仍可建立手動隊伍。建立唯一索引及檢查既有資料時會鎖住相關資料表，應避開大量寫入時段。以隔離 PostgreSQL 16 的一萬支既有手動隊測量，整份 migration 升版約 104 ms，新增的隊伍來源唯一索引占 416 KiB。實際時間取決於資料量、負載與鎖等待。

回退會移除配對紀錄、對照、隊伍來源欄位與公會綁定開關。原有隊伍資料保留，但回退後無法由隊伍重建完整配對歷史。已有正式配對資料時，須在回退前備份，並先停用依賴這些欄位的程式。

## 驗證方式

`TestGuildMatchRunsSchema_PartyOwnership` 以合法關聯為對照，驗證跨公會、手動隊與同公會其他批次都被具名外鍵拒絕。`TestGuildMatchRunsMigration_DownAndUp` 驗證可重複升降版。另用一萬支手動隊完成升版、回退與再次升版，確認既有隊伍保留。

## 相關文件

- [系統架構](../design/01-system-architecture.md)
- [資料庫、交易與鎖](../framework/04-data-and-transactions.md)
- [隊伍](../design/03-party.md) 與[公會配對](../design/04-guild.md)
