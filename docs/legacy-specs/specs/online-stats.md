# Online Stats 模組規格書

> 對應程式碼：`internal/stats/`（model / service / redis_stats / repository / middleware / handler + 測試）、migration `0015_daily_stats`。執行期資料流（端點步驟、廣播時機）見 [data_flow.md](../data_flow.md)；端點請求/回應形狀見自動產生的 [swagger.yaml](../swagger.yaml)。

## 職責

- 即時線上人數：以 WebSocket 連線 presence 追蹤目前同時連線數（含匿名與登入連線；多分頁各自計數，不是去重玩家人數），連線增減時即時廣播。
- 每日流量：統計每日業務 HTTP request 總數（排除 `/metrics`、`/health`、`/healthz`、`/livez`、`/ws` 與 OPTIONS）。
- 每日峰值：記錄每日最高同時在線人數與發生時間。
- 跨日落庫：午夜 worker 把前一天的計數彙整寫入 PostgreSQL 後清除 Redis 當日 key。

非目標（刻意不做）：後台統計頁、每日統計查詢 API（`/admin/stats/daily`、`/admin/stats/today` 均不存在）、UV 等額外欄位、圖表/報表/排行。

## Redis Key 設計（`internal/stats/model.go`）

| Key | 型別 | 說明 | TTL |
|-----|------|------|-----|
| `stats:online_presence` | Sorted Set | 逐連線 lease（`UpsertConnection`/`RemoveConnection`，Lua script 計數並剔除過期 lease），**不是**單一 INCR/DECR 計數器 | lease `onlinePresenceTTL` 2 分鐘；key 本身 `presenceKeyTTL` 4 分鐘 |
| `stats:requests:{YYYY-MM-DD}` | String | 當日業務 HTTP request 總數（`IncrementRequests` 每次 INCR 後刷新 TTL） | `statsKeyTTL` 48 小時 |
| `stats:peak:{YYYY-MM-DD}` | Hash | 當日峰值 `value` + `time`（連線註冊/刷新/註銷時 `UpdatePeak`） | `statsKeyTTL` 48 小時 |

> TTL 48 小時的用意：跨日 worker 延遲執行時仍可補寫前一天資料。

## 服務介面（`Service`）

- `RegisterConnection` / `UnregisterConnection`：維護 presence lease、更新當日峰值，並透過 `PublishOnlineCount` 廣播 `system.online_count` 到 `public:broadcast` room。峰值更新 / 廣播失敗只記錄 warn，不回滾已成功的 presence 寫入。
- `RefreshConnection`：收到 WS pong 時續租並更新峰值，**不**廣播 online count；無定時廣播 worker。Lease 逾期在後續 register / refresh / remove / count 讀取時剔除，並不保證逾期當下立刻推播新數字。
- `RecordHTTPRequest`：由 `stats.HTTPRequestCounter` middleware 呼叫（僅統計 `/api/v2` 前綴的業務端點），累加當日 request 計數。
- `CurrentOnlineCount`：Lua script 讀 presence registry，過期 lease 自動剔除。
- `PersistDayStats(date)`：讀取該日 `requests`/`peak` snapshot → `UpsertDailyStat` UPSERT 進 `daily_stats` → `ClearDaySnapshot` 清除 Redis key。由午夜 worker 於程序本地時間 00:00:30 觸發；下一次排程由目前的本地日期建立次日午夜，而非一律固定增加 24 小時，避免日光節約時間切換日的排程偏移。若次日午夜因時區跳時而不存在，保留原本增加 24 小時的 fallback，不另定跳時政策。Stats 日期鍵使用 `time.Local`；`MIDNIGHT_TIMEZONE` 用於 party 午夜預熱，並未注入此 stats worker。部署時需確認程序時區，不能假設此統計必然按 Asia/Taipei 分日。此修正不改變 stats 日期、持久化、清理、鎖或重試策略；驗證範圍見 [排程決策與回歸](../midnight-stats-calendar-review-2026-10-20.md)。
- `GetPublicSummary`：回傳 `total_users`（`actors` 總數），程序內快取 TTL 1 分鐘。

## 資料庫（migration `0015_daily_stats`）

`daily_stats`：`stat_date DATE UNIQUE`、`total_requests INT`、`peak_concurrent INT`、`peak_time TIMESTAMPTZ`、`created_at`/`updated_at`（trigger 自動更新）；索引 `idx_daily_stats_date (stat_date DESC)`。

## 對外介面

- `GET /api/v2/stats/online` → `{ "count": N }`（頁面初始化 fallback）。
- `GET /api/v2/stats/summary` → `{ "total_users": N }`。
- WS 事件 `system.online_count`（payload `{ "count": N }`）廣播至 `public:broadcast`，供客戶端線上計數顯示；wire event 含 timestamp，Redis transport 含 `schema_version=1`。

## 可靠性限制

Daily rollup 只有 PostgreSQL UPSERT 成功後才清除 Redis snapshot；失敗會回傳並記錄。48 小時 TTL 提供有限保留窗口，但午夜 worker 沒有逐日補跑佇列或同日保證重試，不能把 TTL 描述成自動補帳承諾。Redis 清理與 SQL UPSERT 也不是同一個原子交易。

來源：`internal/stats/model.go`、`service.go`、`redis_stats.go`、`middleware.go` 與 `pkg/worker/midnight_stats.go`。
