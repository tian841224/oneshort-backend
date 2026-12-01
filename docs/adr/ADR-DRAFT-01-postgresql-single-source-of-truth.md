# ADR-DRAFT-01：所有隊伍資料統一由 PostgreSQL 管理

- 狀態：草稿（使用者已同意方向，2026-12-01）
- 日期：2026-12-01
- 範圍：party、guide、messaging、platform

## 背景

舊系統依隊伍種類分兩個真實來源：公開即時隊伍、快速隊伍、訪客參與的隊伍以 Redis 為準；預約隊伍與公會隊伍以 PostgreSQL 為準。原始動機是訪客身分是一次性的，不想存進資料庫，而訪客碰得到的隊伍因為沒有外鍵可指向訪客，就整隊放進 Redis。

實際代價：
- party 模組 20.2k 行，13 個 repository 方法內部先探 Redis 再走 SQL，最長方法 799 行，至少 8 條寫入路徑。
- Redis 先寫、SQL 失敗再還原快照的補償；程式註解承認沒有跨儲存原子性；crash 時需人工恢復。
- Redis 必須 noeviction + AOF，不能當快取；migrator 要回填 Redis 索引。
- 列表要把所有 Redis 隊伍讀進記憶體過濾排序；閒置 worker 與訪客認領要全掃。
- 為防舊快照回灌，又加了參與 ledger、快照版本表、PL/pgSQL trigger。
- 34 份修補紀錄中 20 多份在處理這條邊界。
- 「訪客資料不進資料庫」其實沒有達成：含訪客顯示資料的事件 payload 已經經過 PostgreSQL outbox。

## 決策

1. 所有隊伍、席位、成員、申請、快速隊伍訪客、攻略 widget 狀態、聊天訊息都存 PostgreSQL，是唯一真實來源。
2. Redis 只做 pub/sub、限流、在線租約；整個清空不影響業務資料正確性，可用 `allkeys-lru`、不需 AOF。
3. 每個寫入操作是單一 PostgreSQL 交易，以聚合根列鎖（`FOR UPDATE`）序列化；不變量盡量用資料庫約束表達（活動排他用部分唯一索引、席位佔用用可延遲的排除約束）。
4. 參與歷史直接由 `party_members`（不刪除、只寫 `left_at`）查詢，不再有獨立 ledger。
5. 不做列表快取；需要時另寫 ADR 並附量測。

## 考慮過的方案

| 方案 | 內容 | 結論 |
|---|---|---|
| A. 維持雙儲存，持續修補 | 現況 | 拒絕：複雜度與事故風險持續累積，每個新功能都要處理兩套 |
| B. 訪客身分留 Redis，隊伍進 PostgreSQL，訪客在隊伍表中是「參與者型別」（`guest_id` + 顯示快照，無外鍵） | 曾提出 | 拒絕（被 ADR-DRAFT-02 取代）：參與者變三種型別，授權、顯示、排他都要分支 |
| C. 全部進 PostgreSQL，訪客是拋棄式帳號 | 本決策 + ADR-DRAFT-02 | 採納 |
| D. 全部進 Redis（含預約、公會） | | 拒絕：失去關聯查詢、約束與耐久性，公會配對與歷史難以實作 |

## 後果

**好處**
- 刪除：Redis 隊伍快照、索引、反查 refs、租約、WATCH／Lua、補償還原、舊格式升級、讀取時修資料、版本化列表快取、強制讀主庫標記、ledger 與 trigger、`activity_presence_locks`、Redis 訪客鎖。
- 寫入後立即可讀；列表、歷史、認領都是單純查詢。
- Redis 可以隨時清空或短暫失效。

**代價**
- 即時隊伍的寫入壓力落在 PostgreSQL。以目前規模（同時在線數百到數千、隊伍操作頻率低、鎖範圍是單一隊伍）沒有問題；瓶頸出現時依序調整連線池、索引、加讀取副本，而不是回到 Redis 權威。
- 失去舊列表快取帶來的讀取削峰；需要時再加短 TTL 程序內快取。
- 資料搬遷時 Redis 內進行中的即時隊伍無法搬移，切換需凍結建立並等它們自然關閉。

## 驗證方式

- 整合測試：排他約束在並發加入下只有一個成功；整包編輯的換格與交換在延遲約束下成功；隊伍關閉後排他自動解除。
- 壓測：以預期峰值 2 倍的建隊／申請／審核負載，p95 < 200ms、無死鎖告警。
- `outbox_oldest_unpublished_seconds` 在壓測期間 < 5 秒。

## 相關文件

- [design/03-party](../design/03-party.md)
- [design/01 §6 鎖順序](../design/01-system-architecture.md#6-全域鎖順序防死鎖的唯一規則)
- [ADR-DRAFT-02](ADR-DRAFT-02-disposable-guest-accounts.md)
