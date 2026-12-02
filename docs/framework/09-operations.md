# 框架 09 — 設定、觀測、部署

## 1. 設定（`internal/platform/config`）

- 全部來自環境變數，啟動時解析進一個型別化 struct 並驗證；任何不合法的設定讓程序啟動失敗（不要執行到一半才發現）。
- `APP_ENV`：`local`、`test`、`staging`、`production`。只有 `local` 允許開發端點（`/dev/*`）。`oneshort seed`（示範資料）允許 `APP_ENV=local`，以及 `APP_ENV=staging` 且 `DEPLOY_ENV=demo`（Demo 環境，2026-12-02 Tian 確認）；其他組合（含正式環境與用真實資料演練的 staging）一律拒絕。
- 本機用 `.env.local`（不提交）；`.env.example` 列出所有變數與說明。

| 區塊 | 變數 | 預設 |
|---|---|---|
| 一般 | `APP_ENV`、`HTTP_ADDR`、`GAME_TIMEZONE` | —、`:8080`、`Asia/Taipei` |
| 部署環境標籤 | `DEPLOY_ENV`（`local`、`demo`、`production`；監控標籤 `env` 的值，見 [11 §2](11-observability.md#2-統一標籤所有訊號都必須帶)） | `local`；`APP_ENV` 為 `staging`、`production` 時必填（Phase 7 監控接入時實作） |
| HTTP | `HTTP_ALLOWED_ORIGINS`、`HTTP_TRUSTED_PROXIES`、`HTTP_TRUSTED_PROXY_HOPS`（後兩者擇一，見 [07 §6](07-security.md#6-限流platformratelimit)） | 空、空、`0` |
| 資料庫 | `DB_URL`、`DB_MAX_CONNS` | —、`20` |
| Redis | `REDIS_URL` | — |
| Session | `SESSION_COOKIE_SAMESITE` | `Lax`（Demo 與正式都使用同站的自訂網域，見 [10 §5](10-deployment-environments.md#5-網域與-cookie)；`None` 只保留給無法同站的特殊情況） |
| 機密 | 見 [07 §7](07-security.md#7-機密與加密) | — |
| Discord | `DISCORD_CLIENT_ID`、`DISCORD_REDIRECT_URL` | — |
| Telegram | `TELEGRAM_ENABLED`、`TELEGRAM_ALLOWED_CHAT_IDS`、`TELEGRAM_SYSTEM_ADMIN_ACCOUNT_ID` | `false` |
| 觀測 | `LOG_LEVEL`、`METRICS_BEARER_TOKEN`、`OTEL_EXPORTER_OTLP_ENDPOINT`、`OTEL_EXPORTER_OTLP_HEADERS`（機密）、`OTEL_LOGS_EXPORTER`（`otlp` = log 也以 OTLP 送出，只在 Demo 啟用） | `info`、local／test 以外必填、空 = 不送追蹤、空、空 = log 只輸出 stdout |

**環境變數只用於「部署相關」**：位址、連線字串、機密、外部服務設定、cookie 的 SameSite、日誌與追蹤。**業務與安全參數一律是程式常數**，不做成環境變數，避免不同環境行為不一致；需要調整就改程式並走 review。包括：

| 常數 | 值 | 定義位置 |
|---|---|---|
| 訪客／會員 session 視窗、會員絕對上限、延展節流 | 24 小時／30 天、90 天、10 分鐘 | `internal/identity/domain` |
| 訪客清除等待期 | 隊伍關閉後 72 小時 | `internal/identity/domain` |
| 隊伍閒置提醒、最後提醒、關閉 | 1 小時、再 55 分鐘、再 5 分鐘 | `internal/party/domain` |
| 聊天保留 | 隊伍／大廳 24 小時、公會 30 天、各 100 則 | `internal/messaging/domain` |
| 通知保留 | 建立後 7 天 | `internal/messaging/domain` |
| 限流數值 | 見 [07 §6](07-security.md#6-限流platformratelimit) | `internal/platform/ratelimit` |
| outbox 過期門檻、保留期 | 2 分鐘、3 天 | `internal/platform/outbox` |
| 交易逾時 | 5 秒 | `internal/platform/db` |
| 請求本文上限 | 1 MiB（`MaxBodyBytes`） | `internal/app/http.go` |

## 2. 日誌（slog JSON）

- 根 logger 一律帶 `env`（`DEPLOY_ENV`）與 `service="backend"` 欄位。

- 每個 request 一筆 access log：`request_id`、`method`、`route`（路由樣板，不是實際路徑）、`status`、`duration_ms`、`account_id`（有的話）。
- 錯誤日誌：`request_id`、`code`、`error`（完整 cause 鏈）。
- 工作日誌：`job`、`scheduled_for`、`duration_ms`、`processed`、`failed`。
- 層級：`error` = 需要人處理；`warn` = 退化但可自行恢復（Redis 斷線、限流退回記憶體）；`info` = 生命週期與工作摘要；`debug` 預設關閉。
- 不記錄的內容見 [07 §8](07-security.md#8-日誌與個資)。

## 3. 指標（Prometheus，`/metrics`）

| 指標 | 說明 |
|---|---|
| `http_requests_total{route,method,status}`、`http_request_duration_seconds` | API |
| `db_pool_*` | 連線池使用率 |
| `tx_retries_total{reason}` | 40001／40P01 重試 |
| `outbox_unpublished`、`outbox_oldest_unpublished_seconds`、`outbox_failed_total` | 即時管線健康度（**主要告警**） |
| `ws_connections`、`ws_closed_total{code}`、`ws_send_buffer_full_total` | gateway |
| `job_runs_total{job,status}`、`job_duration_seconds{job}`、`scheduler_is_leader` | 排程；`scheduler_is_leader` 是 0／1，worker 取得 advisory lock 時為 1 |
| `identity_pin_failures_total`、`identity_pin_throttled_total{layer}` | PIN 錯誤與各層節流次數（不帶帳號或 IP 標籤） |
| `ratelimit_rejected_total{class}`、`ratelimit_fallback_total` | 限流 |
| `redis_available`、`postgres_available` | 0／1；`postgres_available` 由背景每 15 秒 ping 一次更新 |

所有指標都以 `env`、`service="backend"` 標籤包裝（見 [11 §2](11-observability.md#2-統一標籤所有訊號都必須帶)）。`/metrics` 以 `METRICS_BEARER_TOKEN` 保護，不經反向代理對外公開。

這些指標送到哪裡、儀表板與告警規則（送 Telegram）見 [11 監控、儀表板與告警](11-observability.md)。

## 4. 健康檢查

| 端點 | 意義 | 檢查 |
|---|---|---|
| `/livez` | 程序活著 | 不檢查依賴 |
| `/readyz` | 可接流量 | PostgreSQL ping、migration 版本等於程式預期；**不檢查 Redis**（Redis 掛掉時仍可服務，只是推播暫停） |

worker 的健康檢查：`/livez` 加上「是否為 leader」資訊（不影響存活判定）。

## 5. 關機

1. 收到 SIGTERM → `/readyz` 立即回 503。
2. api：停止接受新連線；WebSocket 送 close 1001；等待進行中的 HTTP 請求最多 15 秒。
3. worker：取消工作 context；目前處理中的那一筆完成後退出；釋放 advisory lock。
4. 關閉 DB 與 Redis 連線。

部署平台的終止寬限期必須 ≥ 30 秒。

## 6. 部署

- 只有一份正式部署描述：`deploy/compose.yaml`（現階段規模）。CI 部署的就是這份；不得另外維護互相矛盾的 k8s／Render 描述。需要換平台時寫 ADR 並取代，不並存。
- 各環境跑在哪個平台（Demo：Vercel + Render 免費方案 + Supabase 免費專案；正式：Vercel + AWS EC2 + Supabase）見 [10 部署環境規劃](10-deployment-environments.md)。Demo 的 Render 設定只描述 Demo，不是正式部署描述。
- Image：多階段建置，最終 image 只有 `oneshort` 一個執行檔，`ENTRYPOINT ["/app/oneshort"]`，以參數決定子指令（`api`、`worker`、`all`）。
- 發版流程：CI 全綠 → 建 image → `oneshort migrate up` → `oneshort seed-catalog` → 滾動更新 `worker` → 滾動更新 `api`。
- 版本號：Conventional Commits + semantic-release（沿用舊專案）。
- 資料庫備份：每日全量 + WAL 歸檔；每季做一次還原演練並記錄。
