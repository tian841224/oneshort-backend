---
description: 登入 session 改存 Redis 的資料結構、撤銷順序、中斷時的行為，以及獨立後台讓帳號立刻登出的約定
covers:
  - internal/identity/session_store.go
  - internal/identity/session.go
  - internal/identity/cleanup.go
  - internal/platform/realtime/control.go
  - internal/platform/httpx/session.go
  - internal/app/session_redis_integration_test.go
  - db/migrations/20261223063000_sessions_moved_to_redis.sql
  - db/migrations/sessions_moved_to_redis_integration_test.go
  - deploy/compose.yaml
---

# ADR-DRAFT-48　登入 session 只存 Redis，封禁後立刻登出

- 狀態　草稿（使用者於 2026-12-23 確認範圍與中斷時的行為）。部分取代 [ADR-DRAFT-01](ADR-DRAFT-01-postgresql-single-source-of-truth.md) 決策 2、[ADR-DRAFT-03](ADR-DRAFT-03-sliding-server-side-sessions.md) 決策 1、7、8，以及 [ADR-DRAFT-47](ADR-DRAFT-47-remove-admin.md) 的封禁步驟
- 日期　2026-12-23
- 範圍　identity、platform/httpx、platform/realtime、messaging、guild、party、moderation、stats、部署設定

## 背景

封禁由獨立後台寫入資料庫，但已登入的人要到下一次登入、綁定、解除綁定或升級才會登出。後台若要立即登出，必須直接改 `identity.sessions`，還要等各主機最多 30 秒的 session 快取過期。session 又需要每日排程清理過期資料。

[C183](../design/08-confirmed-decisions.md#1-已確認決策) 決定讓 Redis 成為 session 的唯一來源，並拿掉主機快取。

## 決策

1. **資料結構**　兩種 key，讀寫都透過 `internal/identity/session_store.go` 的 Lua 腳本，單一操作不會只做一半。

   | key | 型別 | 內容 |
   |---|---|---|
   | `identity:session:<sessionID>` | HASH | token 的 SHA-256、帳號、身分種類、目前角色、建立與活動時間、會員絕對上限、供稽核的 User-Agent 與 IP |
   | `identity:account-sessions:<帳號ID>` | ZSET | 該帳號的有效 session，分數為到期時間（Unix 微秒） |

   session 是否有效只看 ZSET，因此刪除一個 key 就能登出整個帳號，殘留的 HASH 由 TTL 回收。session ID 由 token 雜湊推導，解析時不需另存對照，並核對完整雜湊。到期判斷使用注入的時鐘，Redis TTL 只負責回收空間。
2. **每個請求直接查 Redis**，不在主機記憶體保留 session。`rt:control` 的通知只用來儘快關閉 WebSocket，漏收時不影響撤銷結果。WebSocket 的寫入操作與私密房間訂閱會先重新解析 session。
3. **session 在交易前檢查**　交易內只重驗資料庫的帳號狀態、種類與角色歸屬。檢查通過後才被撤銷的請求可能完成，之後的全部被擋。
4. **先寫資料庫，再改 Redis**　交易內不呼叫 Redis。變更 PIN 是例外，先撤銷全部 session 再寫入新的 PIN，避免 PIN 已變更而舊裝置仍有效。提交後再撤銷一次，清除這段期間用舊 PIN 登入的 session，失敗時回錯誤。登入先提交資料庫，再以一支腳本建立新 session 並撤銷舊的，接著重查封禁與 PIN。同一個會員 session 只能換發一次，由腳本確認舊 session 仍有效。訪客只能結束或升級一次，由資料庫鎖保證，腳本不檢查舊 session，否則重複送出時兩個請求可能都失敗。若帳號剛好在這段期間被封禁或變更 PIN，就刪除新 session 並拒絕登入。訪客登出先在資料庫結束身分再刪除 session，中途失敗可用同一個 token 重試。
5. **「查不到」與「連不上」分開處理**　查不到視為未登入。任何 Redis 錯誤都回 503 `SYSTEM_SESSION_VERIFYING` 並附 `Retry-After: 1`，不清除 cookie。公開讀取改以未登入身分回應，但結果會綁定呼叫者的 Discord 授權網址除外。`identity.guest-expiry` 遇到錯誤就跳過整輪，不結束也不清除任何訪客。
6. **Redis 必須保存資料**　正式環境開啟 AOF（`appendfsync everysec`）並設為 `noeviction`，記憶體不足時只拒絕新登入，不淘汰既有 session，使用中的登入仍可延展、切換角色與登出。登入前以短效寫入檢查能否建立 session，被拒時不結束訪客身分。能寫入 Redis 就能偽造登入，因此正式環境另要求密碼。Demo 的免費 Redis 不存檔，重啟後所有人須重新登入，列為已知限制。
7. **Discord 升級授權**　`identity.pending_discord_upgrades` 仍以 session ID 為主鍵，但不再有外鍵。確認時由呼叫者目前的 session 核對，過期授權由 `identity.guest-expiry` 清除。

### 獨立後台讓帳號立刻登出

以下名稱與格式是固定約定，只能與後台一起修改。

1. 在 PostgreSQL 提交 `identity.bans`。必須先提交，否則使用者可能在刪除 session 後又登入成功。封禁 Discord ID 時，同一筆交易要先以獨立敘述取得 `pg_advisory_xact_lock(1869835589, hashtext(<Discord ID>))`（[ADR-DRAFT-47](ADR-DRAFT-47-remove-admin.md)），避免進行中的綁定在查詢帳號之後才提交而漏掉登出。
2. 執行 `DEL identity:account-sessions:<帳號ID>`。失敗時要重試，在成功之前該帳號仍可使用。
3. 執行 `PUBLISH rt:control {"type":"account.sessions_revoked","account_id":"<帳號ID>"}`，讓各主機立刻關閉該帳號的 WebSocket。

封禁 Discord ID 時，在提交後查詢 `identity.auth_identities` 目前綁定的帳號，再執行第 2、3 步。沒有綁定帳號就只會阻擋登入。帳號 ID 一律使用小寫、含連字號的 UUID。解除封禁不恢復舊 session，須重新登入。

## 考慮過的方案（含被拒理由）

| 方案 | 安全性 | 維護性 | 效能 |
|---|---|---|---|
| 保留資料表與 30 秒快取，由後台改資料表並廣播 | 漏收通知時，其他主機最多再放行 30 秒 | 要維護快取版本、失效通知與每日清理，後台也依賴資料表細節 | 多數請求不需查詢外部儲存 |
| session 存 Redis，保留短效主機快取 | 仍有放行空窗 | 同時維護兩份狀態 | 每個請求少一次 Redis 往返 |
| 由本服務提供撤銷用的內部 API | 多一個高權限入口，須另做驗證 | 格式由本服務掌握，後台不必知道 key 名稱 | 與採用方案相近 |
| session 只存 Redis，不用快取，後台直接刪除 key（採用） | 刪除後下一個請求立即失效 | 移除快取、清理排程與資料表。key 名稱成為跨服務約定，以整合測試固定 | 每個已登入的請求固定兩次 Redis 往返（解析與延展），`GET /me` 再多一次。同一個 token 同時送出的請求共用解析結果 |

## 後果（好處／代價）

- 封禁、登出與撤銷對下一個請求立即生效，不受通知是否送達影響。
- Redis 中斷時，需要登入的功能與登入本身都無法使用，恢復後不必重新登入。
- Redis 當機重啟最多約遺失最後 1 秒的變更。剛登入的人可能要重新登入，剛撤銷的 session 也可能恢復。後台與本服務都已先寫入資料庫，遭封禁的帳號若因此恢復，須再次執行刪除步驟。
- Redis 資料全部遺失時，會員須重新登入，訪客視為過期。建立滿 30 分鐘的訪客在下一輪排程釋放席位，其餘等建立滿 30 分鐘後的下一輪。
- 登入交易提交後、建立 session 前若 Redis 中斷，請求回 503。已註冊的帳號可直接登入，尚未取得 session 的訪客帳號由排程清除。
- 進行中的請求沿用送出當下的目前角色，不在交易內重讀。
- 訪客離線後要到下一輪排程結束身分，才會從可私訊對象中排除，最多延遲約 5 分鐘。
- 不限制每個帳號的登入數。上限會讓正常使用者被登出，也擋不住改用註冊新帳號的流量。實測每筆約占 1.4 至 2.6 KB，256 MB 至少可存約 10 萬筆。單一來源受每分鐘 5 次的登入限流，約兩週才能填滿，由記憶體告警提早處理，步驟見 [framework/09 §6.3](../framework/09-operations.md#63-redis-記憶體接近上限)。
- 新舊版本不能並存。升版與降版都會讓所有人重新登入，步驟見 [framework/09 §6.1](../framework/09-operations.md#61-回滾)。

## 驗證方式

- `internal/app/session_redis_integration_test.go` 依後台約定封禁帳號與 Discord ID，驗證所有裝置登出、WebSocket 關閉、解禁後須重新登入，另驗證漏收通知、進行中的請求、Redis 中斷與恢復、資料遺失，以及用正式環境的參數驗證 Redis 要求密碼、強制終止後重啟仍保留登入、記憶體用完時只拒絕新登入，既有登入仍可延展。
- `internal/identity/cleanup_integration_test.go` 驗證掃描途中 Redis 中斷時沒有訪客被結束身分。
- `internal/identity/session_integration_test.go`、`session_broadcaster_integration_test.go` 驗證到期、延展、換發、撤銷、重複登入、登入後複查與跨主機行為。
- `db/migrations/sessions_moved_to_redis_integration_test.go` 在一次性資料庫驗證升降版，降版後的結構與原本相同。

## 相關文件

- [身分與 Session](../design/02-identity-and-session.md#3-session)
- [儲存角色](../design/01-system-architecture.md#2-儲存角色)
- [部署與回滾](../framework/09-operations.md#6-部署)
- [正式環境的 Redis](../framework/10-deployment-environments.md#31-拓樸)
