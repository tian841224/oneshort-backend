# ADR-DRAFT-03：伺服器端不透明 session 與滑動到期

- 狀態：草稿（使用者已確認期限與活動定義，2026-12-01）
- 日期：2026-12-01
- 範圍：identity、platform/httpx、platform/realtime

## 背景

舊系統：access JWT + refresh token 在 protected middleware 內輪換 + session 世代號（Redis CAS）+ 撤銷 jti 清單。每次驗證 access token 仍要查 Redis，付出 JWT 的複雜度卻沒有得到無狀態的好處；平行 refresh 有競態需特別處理（失敗不清 cookie）；`AdminOnly` 只看 token 內的 `is_admin`，權限撤銷要等 token 過期。訪客另有一套固定 24 小時、不續期的 Redis session。

## 決策

1. **不透明 token**：32 bytes 隨機值放 HttpOnly cookie `oneshort_session`；PostgreSQL `identity.sessions` 只存 SHA-256。會員與訪客用同一套。
2. **滑動到期**（使用者確認）：
   - 訪客：最後活動 + 24 小時，無絕對上限。
   - 會員：最後活動 + 30 天，絕對上限 90 天（自建立或升級起算）。
3. **活動定義**（使用者確認）：帶 session 的任何 HTTP request，以及 WebSocket 心跳（pong）。
4. **寫入節流**：`last_seen_at` 距今超過 10 分鐘才更新（實際到期最多早 10 分鐘）。
5. **Cookie 期限設長**（訪客 30 天、會員至絕對上限），HTTP 延展時一併重設；伺服器端 `expires_at` 是唯一有效性依據，避免只靠 WebSocket 延展時瀏覽器 cookie 先過期。
6. **輪換**：只在本人的請求中發生——登入、訪客升級、帳號合併時換發新 token、撤銷舊的；切換目前角色不換。
7. **撤銷**：寫 `revoked_at` + 在 Redis `rt:control` 廣播，各 api 實例清快取並關閉相關 WebSocket（4401）。
8. **快取**：每實例記憶體 LRU，TTL 30 秒。他人觸發的變更不換 token：封禁 → 撤銷該帳號所有 session；管理員權限變更 → 廣播 `account.sessions_invalidated` 讓快取失效。管理員判斷改讀 session 快取中的帳號資料。
9. **期限與節流是程式常數**，不是環境變數。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 維持 JWT + refresh + 世代號 | 拒絕：仍需每次查 Redis；refresh 競態、撤銷延遲、middleware 內輪換都是持續的 bug 來源 |
| B. 短效 JWT（5 分鐘）不查狀態 + refresh | 拒絕：撤銷與封禁最多延遲 5 分鐘；仍有 refresh 流程與競態 |
| C. 不透明 token + 伺服器端 session + 程序內快取（本決策） | 採納：撤銷即時（最多 30 秒快取）、沒有 refresh 流程、實作最簡單；每請求一次快取查詢，快取未命中才查 DB |
| D. Session 存 Redis | 拒絕：違反 ADR-DRAFT-01「Redis 可清空」原則；Redis 清空會讓所有人登出 |

## 後果

**好處**
- 刪除 refresh token、middleware 內輪換、平行 refresh 處理、世代號 CAS、撤銷 jti 清單、訪客獨立 session。
- 封禁、登出、權限變更立即生效。
- 前端不需要 refresh 流程：401 就是「需要重新登入或建立訪客」。

**代價**
- 每個 api 實例要維護快取與 `rt:control` 訂閱；Redis 中斷時跨實例撤銷最多延遲 30 秒（快取 TTL）。
- 切換新系統時所有使用者需重新登入（舊 JWT 不相容）。
- 未來若有行動 app 或第三方 API 需要 bearer token，要另寫 ADR 增加 token 端點。

## 驗證方式

- 單元：延展計算（視窗、絕對上限、節流邊界）、cookie 屬性。
- 整合：HTTP 與 WebSocket 心跳都能延展；只有 WebSocket 時 cookie 不會先過期；撤銷後 30 秒內所有實例拒絕；升級與合併換發 token。

## 相關文件

- [design/02-identity-and-session §3](../design/02-identity-and-session.md#3-session)
- [framework/07-security §4](../framework/07-security.md#4-session-與-cookie)
