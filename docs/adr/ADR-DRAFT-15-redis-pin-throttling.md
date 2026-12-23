# ADR-DRAFT-15：PIN 錯誤節流改用 Redis（含單機記憶體退回）

- 狀態：草稿（使用者已確認，2026-12-06）。「預扣沒有獨立 ID」的取捨已由 [ADR-DRAFT-43](ADR-DRAFT-43-pin-attempt-retries.md) 取代。
- 日期：2026-12-06
- 範圍：identity、資料庫 migration、資安測試

## 背景

快速登入的三層 PIN 錯誤節流（`src_acct`、`src`、`global`）原本規劃存於 PostgreSQL 資料表 `identity.auth_throttles`，理由是避免 Redis 重啟或 `allkeys-lru` 清空時重置暴力破解計數。

實際實作（Phase 1 項目 1.5）時發現這個決定帶來不必要的複雜度與營運風險：

1. **寫入交易被倒錯嘗試綁住**：為了在錯誤的 PIN 嘗試後保留 `auth_throttles` 的失敗計數，登入用例被迫開啟 PostgreSQL 寫入交易、依固定順序對兩層與全站列上 `FOR UPDATE` 鎖，並在驗證失敗後「刻意回傳 `nil` 讓交易提交、再由用例改回業務錯誤」。
2. **分散爆破直接打進主資料庫**：當攻擊者以大量不同 IP 進行噴灑或全站爆破時，每一次失敗都會寫入 PostgreSQL 並爭搶 `global` 列鎖，且過期紀錄需要額外排程工作（`identity.auth-cleanup`）清除。
3. **保護效益不成比例**：快速登入端點已有 HTTP 層 `login` 限流（每 IP 每分鐘 5 次，Redis 故障時退回單機記憶體）。即使發生 Redis 重啟的罕見例外，攻擊者也無法在重啟瞬間繞過 HTTP 限流取得無限嘗試次數；相較之下，把「暫時性保護計數」放進主資料庫付出的代價過高。

## 決策

1. **PIN 三層錯誤節流改存 Redis，Redis 不可用時退回單機記憶體**：
   - `internal/identity/throttle.go` 以 Redis Lua 腳本原子更新（預扣、退回、全站失敗各一支） `pin_throttle:src:{ip}`、`pin_throttle:src_acct:{ip}:{account_id}` 與 `pin_throttle:global`，並依視窗與鎖定到期時間設定 `PX` TTL 自動過期。所有時間由注入的 `clock.Clock` 提供，不使用 Redis `TIME`。
   - Redis 連線或呼叫出錯時進入 5 秒冷卻並退回該實例的單機記憶體計算（含過期清理），切換與恢復各寫一筆 `warn`／`info` log；單純瀏覽與合法登入不受 Redis 暫時中斷阻擋。
2. **節流與 PIN 驗證移出 PostgreSQL 寫入交易**：
   - 適用範圍更新（2026-12-22，[C180](../design/08-confirmed-decisions.md)）：以下預扣及驗證只適用於登入既有會員。登入改以註冊帳號識別（[ADR-DRAFT-46](ADR-DRAFT-46-account-name-login.md)），下文的「代碼」即註冊帳號。註冊或訪客原地升級若遇註冊帳號已占用，直接回 409 `IDENTITY_ACCOUNT_NAME_TAKEN`，不預扣 PIN 嘗試、不切換帳號。訪客登入既有帳號依 C84 結束訪客身分，保留下文原始決策以便追溯。
   - `QuickLogin` 先以無鎖讀取確認代碼是否存在，若存在則於交易外先預扣一次嘗試（同一支腳本檢查鎖定並計數，避免並行請求超過門檻）再驗證 PIN，通過後退回預扣；被鎖或 PIN 錯誤時直接回錯，**不開啟 PostgreSQL 寫入交易**。
   - 只有 PIN 驗證通過後才進入單一交易處理鎖帳號／角色、封禁與軟刪除檢查、訪客升級／合併、建立 session；若並發期間 PIN 被變更，交易內重驗失敗會 rollback 並於交易外補記失敗次數。
   - 交易成功後才清除 `src_acct` key，不清除 `src` 與 `global`。
3. **移除 `identity.auth_throttles` 資料表**：
   - 新增 migration `20261206030000_drop_identity_auth_throttles.sql` 移除該表（保留已合併的 `20261204030000_identity.sql` 不改）；排程清理工作 `identity.auth-cleanup` 不再需要清理 `auth_throttles`。

## 考慮過的方案

| 方案 | 安全性 | 維護性 | 效能／容量 | 結論 |
|---|---|---|---|---|
| A. 維持 PostgreSQL `identity.auth_throttles` | 高（Redis 重啟不重置，仍受全站列鎖與 DB 連線消耗影響） | 低（交易內需維持節流鎖順序、失敗路徑被迫提交交易、需另建排程清過期列） | 每次錯 PIN 都開啟寫入交易並爭搶 `global` 列鎖 | 拒絕 |
| B. 改用 Redis Lua + TTL（故障時退回單機記憶體，本決策） | 夠高（搭配 HTTP `login` 限流，Redis 重啟屬罕見例外且影響極低；不把可預期誤鎖交給單一交易以外的複雜補丁） | 高（交易內只剩純業務邏輯、零 SQL 清理負擔、與 `platform/ratelimit` 一致） | 錯 PIN 不開資料庫交易、TTL 自動淘汰過期 key | 採納 |

## 後果

**好處**
- `QuickLogin` 的 PostgreSQL 交易回歸單純的成功路徑寫入，不再需要為失敗計數設計特殊的「commit 後回傳錯誤」控制流。
- 錯誤嘗試與爆破流量全部停在 Redis／記憶體層，不消耗 PostgreSQL 寫入與連線池額度，也免除 `auth_throttles` 定期清理任務。
- 節流規則（三層門檻、IPv6 `/64`、全站警戒減半、登入成功不清除 `src`）完全維持不變，不影響既有業務契約與前端行為。

**代價**
- 預扣沒有獨立 ID：Redis 已執行預扣但回應逾時，或退回呼叫失敗時，該次計數會留到視窗結束，正確 PIN 也可能因此累積在來源層。要消除需要預扣 ID 與冪等退回，成本與效益不成比例，接受此限制。
- Redis 資料遺失時，進行中的 PIN 失敗計數與鎖定會重置（正式環境自 [ADR-DRAFT-48](ADR-DRAFT-48-redis-sessions.md) 起開啟 AOF 並設為 `noeviction`，重啟最多約遺失最後 1 秒，也不會被淘汰）；在 Redis 斷線退回期間，多個 `api` 實例各自累計單機記憶體計數（由 HTTP 層 `login` 限流與 `bcrypt` 計算時間共同兜底）。

## 驗證方式

- 單元測試（`throttle_test.go`）：驗證純狀態轉移與單機記憶體模式的三層門檻、`resetSourceAccount` 與過期清理。
- 整合測試（`throttle_integration_test.go`、`quick_login_integration_test.go`、`identity_integration_test.go`）：以真實 Redis 驗證 Lua 腳本、TTL 過期、Redis 清空後不報錯、Redis 不可用時退回記憶體、多實例並發共用計數，以及錯 PIN 不寫入 PostgreSQL；並以 `TestMigrator_DownAndUpAgain` 驗證 `DROP TABLE` migration 的 Up／Down 可逆。

## 相關文件

- [design/02-identity-and-session §4.2](../design/02-identity-and-session.md#pin-錯誤節流刻意變更-c482026-12-02-tian-確認)
- [framework/06-events-and-jobs §4.3](../framework/06-events-and-jobs.md#43-工作清單新增工作要更新此表)
- [framework/07-security §6](../framework/07-security.md#6-限流platformratelimit)
- [framework/12-security-testing §3.3](../framework/12-security-testing.md#33-情境清單第一版必備)
