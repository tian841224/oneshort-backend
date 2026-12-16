---
description: 後端 OTLP 追蹤與日誌的外送範圍、監控標籤及 Grafana Cloud 接入規劃
covers:
  - internal/platform/observability/
  - internal/platform/httpx/middleware.go
  - internal/platform/db/db.go
  - internal/app/http.go
  - internal/app/wiring.go
---

# 框架 11 — 監控、儀表板與告警（Grafana Cloud）

> 後端監控程式已實作。Grafana Cloud 儀表板、Synthetic Monitoring、Alloy、指標抓取與 Telegram 告警另案處理。下列外部服務與部署說明為規劃，尚未在雲端驗證。見 [ADR-DRAFT-10](../adr/ADR-DRAFT-10-observability-grafana-cloud.md)、[ADR-DRAFT-33](../adr/ADR-DRAFT-33-backend-telemetry.md) 及 [C149](../design/08-confirmed-decisions.md)。
> 服務要輸出什麼（log 欄位、指標名稱、健康檢查）以 [09](09-operations.md) 為準；本文件描述**送到哪裡、怎麼看、怎麼告警**。環境與平台見 [10](10-deployment-environments.md)。

## 1. 目標

- Demo 與正式環境的所有服務（前端、後端、PostgreSQL、Redis）的狀態、錯誤、log 都集中在**同一個 Grafana Cloud stack**。
- 打開一個總覽儀表板，就能看出「哪個環境的哪個服務掛了或變差」。
- 任何服務掛掉或錯誤率異常，Telegram 會收到告警，訊息標明環境與服務。

## 2. 統一標籤（所有訊號都必須帶）

| 標籤 | 值 | 說明 |
|---|---|---|
| `env` | `demo`、`production` | 來自後端的 `APP_ENV`（見 [09 §1](09-operations.md#1-設定internalplatformconfig)）；其他來源由收集端補上 |
| `service` | `frontend`、`backend`、`postgres`、`redis` | 服務名稱，固定這四個值 |

- **後端自己加上標籤**，不依賴收集端：
  - 指標：`/metrics` 的 registry 以 `env`、`service="backend"` 包裝，每條序列都帶這兩個標籤。
  - log：slog 的根 logger 帶 `env`、`service` 欄位。
  - 追蹤與 OTLP log：OpenTelemetry resource 除 `env` 與 `service` 外，另設 `deployment.environment=<env>`、`service.name=oneshort-backend`、`service.namespace=oneshort`。
- 收集端（Alloy、Grafana Cloud 代管抓取、Synthetic Monitoring）在各自設定中加上同樣的 `env`、`service`。
- 儀表板與告警規則一律以 `env`、`service` 篩選與分組。

### 2.1 後端訊號

- 連線設定與驗證見 [09 §1.1](09-operations.md#11-環境變數機密與連線字串)。兩個部署環境啟用 OTLP 後，一般 API 取樣率均為 **100%**。`/livez`、`/readyz`、`/metrics`、`/ws` 排除。外部追蹤標頭不影響後端的取樣與識別碼。
- 每次請求開始新的追蹤。記錄 `request_id`、HTTP 方法、路由樣板、狀態碼與耗時。未命中路由用 `unmatched`，非標準方法用 `_OTHER`。5xx 標為錯誤。取得指定隊伍只記 `GET /api/v3/parties/:partyId`，不帶實際 ID 或查詢參數。
- PostgreSQL 查詢只在有請求追蹤時建立 `PostgreSQL` 子 span，記錄耗時，失敗時標示錯誤。省略 SQL、參數、錯誤原文。背景健康檢查與排程查詢不會各自產生追蹤。
- stdout 保留原有記錄。Demo 另外外送日誌的時間、層級及追蹤識別碼。HTTP 存取與錯誤日誌只帶固定訊息和現有的 `request_id`、`route`、`status`、`duration_ms`。其他日誌的訊息統一為「後端事件」，省略其餘欄位。正式環境不由程式送出日誌。
- 每筆 HTTP 追蹤與日誌各保留最多四個屬性，每個字串屬性最多 256 字元，足以容納路由樣板與請求識別碼。這兩項上限由服務指定，避免 SDK 的環境預設值截短或漏掉欄位。
- 兩種訊號各有容量 2,048 筆的記憶體佇列，在背景分批送出。每次傳送最長 3 秒，不重新導向或重試。收集端不可用時業務請求與 Prometheus 仍可運作。**100% 取樣不保證全部送達**，佇列已滿、匯出錯誤或程序中斷時可能遺失資料。

### 2.2 啟用、核對與回復

1. 在部署環境成對填入基底網址及驗證標頭後重新啟動後端。確認啟動記錄中的 `otlp_enabled` 為 `true`、`/readyz` 回 200，並在有權限的指標端點確認 `postgres_available` 為 1。
2. 呼叫 `GET /api/v3/catalog/maps`，以回應的 `X-Request-ID` 對照 stdout 的 `request_id` 和 `trace_id`。在收集端核對環境、HTTP 與 PostgreSQL 耗時，以及 Demo 日誌的追蹤識別碼。確認正式環境沒有由後端額外送出 OTLP 日誌。
3. 要停用時，同時清除端點與驗證標頭並重新啟動。核對 `otlp_enabled` 為 `false`，確認健康檢查、指標及 stdout 正常。無須調整資料庫。

## 3. 各服務如何接入

| 服務 | 訊號 | Demo | 正式 |
|---|---|---|---|
| 前端（Vercel） | 可用性 | Synthetic Monitoring HTTP 檢查首頁 | 同左 |
| | 瀏覽器錯誤、Web Vitals | Grafana Faro Web SDK（前端重構時加入） | 同左 |
| | 伺服器端（Next.js）錯誤與追蹤 | `@vercel/otel` 以 OTLP 送 Grafana Cloud（需確認 Hobby 方案可用） | 同左 |
| 後端 | 可用性 | Synthetic Monitoring 打 `/readyz` | 同左 |
| | 指標 | Grafana Cloud 代管抓取（Metrics Endpoint）每分鐘以 `METRICS_BEARER_TOKEN` 抓 `https://<demo 後端>/metrics` | EC2 上的 Grafana Alloy 在 compose 內網抓 `/metrics` |
| | log | 程式以 OTLP 送出（slog → OpenTelemetry log bridge），stdout 照常輸出供 Render 後台查看 | Alloy 讀 Docker 容器 stdout（可收到 panic 與啟動失敗），不啟用 OTLP log |
| | 追蹤 | OTLP 直送 Grafana Cloud | 同左 |
| PostgreSQL（Supabase） | 可用性 | 後端指標 `postgres_available` | 同左 |
| | 資料庫指標 | 免費方案**不提供**指標端點，只能靠 `postgres_available` 與 Supabase 後台 | 付費方案（Pro 以上）才有：Grafana Cloud 代管抓取 `https://<project-ref>.supabase.co/customer/v1/privileged/metrics`（Basic auth，使用者 `service_role`，密碼為 secret API key）；該 API 目前為 beta |
| Redis | 可用性 | 後端指標 `redis_available`（Render Key Value 沒有可用的 exporter） | 後端 `redis_available` + Alloy 內建 Redis exporter（記憶體、連線數、evictions） |

說明：

- **Vercel 的 Drains（log、trace）只有 Pro 以上方案提供**，Hobby 沒有，因此前端不走 Drains，改用 Faro 與 `@vercel/otel`。前端尚未重構，前端的接入在重構時實作。
- Demo 的後端在 Render 上無法跑 Alloy，所以指標改由 Grafana Cloud 從外部抓（bearer token 保護），log 與追蹤由程式主動以 OTLP 推送。
- Demo 的 log 走 OTLP，程式崩潰前最後幾筆可能沒送出；遇到這種情況到 Render 後台看 stdout。
- 正式環境在 `deploy/compose.yaml` 加一個 `alloy` 服務，設定檔放 `deploy/alloy/config.alloy`，並以 `external_labels` 補上 `env="production"`。`/metrics` 不對外公開，反向代理不轉送該路徑。

## 4. Synthetic Monitoring（取代 UptimeRobot）

用 Grafana Cloud Synthetic Monitoring 做外部可用性檢查，不另外使用 UptimeRobot：狀態、儀表板、告警都在同一個地方。

| 檢查 | 目標 | 頻率 | 判定 |
|---|---|---|---|
| `demo-frontend` | Demo 前端首頁 | 5 分鐘 | HTTP 200 |
| `demo-backend` | Demo 後端 `/readyz` | 5 分鐘 | HTTP 200（`/readyz` 會 ping PostgreSQL） |
| `production-frontend` | 正式前端首頁 | 2 分鐘 | HTTP 200 |
| `production-backend` | 正式後端 `/readyz` | 2 分鐘 | HTTP 200 |

- 每個檢查從 1 個亞洲區探測點執行，並設定 `env`、`service` 標籤。
- 執行次數估算：Demo 2 × 8,640 + 正式 2 × 21,600 ≈ 每月 6 萬次，在免費額度 10 萬次內（見 §8）。
- `demo-backend` 每 5 分鐘打一次 `/readyz`，同時讓 Supabase 免費專案保持活躍，取代 [10](10-deployment-environments.md) 原本規劃的 GitHub Actions 排程。

### 4.1 Render 免費時數：Demo 後端一直保持喚醒

Render 每個 workspace 每月 750 小時免費時數，每月 1 日重置；用完後**所有免費 Web Service 會停到下個月 1 日**。服務閒置 15 分鐘會休眠，休眠不計時數。

Demo 採用「一直保持喚醒」：每 5 分鐘的外部檢查與每分鐘的指標抓取讓服務不休眠，使用者不會碰到冷啟動，告警約 10～15 分鐘內送達。

| 月份 | 平均每天可用 | 一直喚醒的用量 | 剩餘緩衝 |
|---|---|---|---|
| 31 天 | 750 ÷ 31 ≈ 24.19 小時 | 744 小時 | 6 小時 |
| 30 天 | 750 ÷ 30 = 25 小時 | 720 小時 | 30 小時 |
| 28 天 | 750 ÷ 28 ≈ 26.8 小時 | 672 小時 | 78 小時 |

規則：

- **Demo 的 Render workspace 只能有這一個免費 Web Service**（含暫時性的預覽或測試服務）；時數以 workspace 計算，多一個服務就會超過。
- 每月初到 Render 後台的用量頁確認上月用量與本月剩餘時數。
- 需要第二個免費服務時，先改回「讓 Demo 後端可以休眠」的做法（外部檢查拉長到 1 小時、指標改由程式推送），或把該服務放到另一個 workspace。

- 不需要公開狀態頁；日後需要時再評估（例如 UptimeRobot 免費狀態頁，或 Grafana 公開儀表板）。

## 5. 總覽儀表板「OneShort 總覽」

儀表板 JSON 放 `deploy/observability/dashboards/overview.json`，變更走 PR。

- 變數：`env`（`demo`、`production`、All）。
- **第 1 列：服務狀態**（每個 env × service 一格，綠 UP／紅 DOWN）
  - frontend、backend：Synthetic Monitoring 的 `probe_success`。
  - postgres：`postgres_available`。
  - redis：`redis_available`。
  - 即時管線：`outbox_oldest_unpublished_seconds < 30`。
- **第 2 列：目前觸發中的告警**清單。
- **第 3 列：API**：每秒請求數、5xx 比例、P95 延遲（依 route）。
- **第 4 列：即時與排程**：`ws_connections`、outbox 積壓、`job_runs_total{status=~"FAILED|PARTIAL"}`。
- **第 5 列：資料庫與 Redis**：連線池使用率、交易重試、Supabase 連線數與容量（有 Supabase 指標時）、Redis 記憶體（正式）。
- **第 6 列：錯誤 log**：`level=ERROR` 的 log 串流，可依 `request_id` 點到對應追蹤。
- **第 7 列：前端**：JS 錯誤數、Web Vitals（Faro 接入後）。

## 6. 告警規則（Grafana Alerting → Telegram）

規則定義放 `deploy/observability/alerts.yaml`（Grafana 告警規則的匯出格式），變更走 PR。每條規則都帶 `env`、`service`、`severity`。

| 規則 | 條件 | 持續時間 | 嚴重度 |
|---|---|---|---|
| 服務無法連線 | Synthetic Monitoring `probe_success == 0`（frontend、backend） | 正式 4 分鐘；Demo 10 分鐘（連續 2 次檢查失敗） | critical（正式）／warning（Demo） |
| PostgreSQL 無法連線 | `postgres_available == 0`（含 Supabase 專案暫停） | 2 分鐘 | critical |
| Redis 無法連線 | `redis_available == 0` | 5 分鐘 | warning（推播暫停，在線查詢回 0。暫存遺失可能使尚未彙整的峰值偏低或缺日，已保存的快照不受影響） |
| 5xx 比例過高 | 5 分鐘內 5xx 比例：正式 > 1%，Demo > 5% | 5 分鐘 | critical |
| 即時管線積壓 | `outbox_oldest_unpublished_seconds > 30` | 2 分鐘 | critical |
| 排程工作失敗 | 15 分鐘內 `job_runs_total{status=~"FAILED\|PARTIAL"}` 增加 | 立即 | warning |
| 資料庫連線池吃緊 | 連線池使用率 > 80% | 5 分鐘 | warning |
| API 變慢 | P95 延遲 > 1 秒 | 10 分鐘 | warning |
| 錯誤 log 激增 | 5 分鐘內後端 `level=ERROR` log > 20 筆 | 立即 | warning |
| PIN 登入失敗激增 | `identity_pin_failures_total` 5 分鐘內增加超過 100（與 [design/02 §4.2](../design/02-identity-and-session.md#pin-錯誤節流刻意變更-c482026-12-02-tian-確認) 的全站警戒門檻相同） | 立即 | critical（正式）／warning（Demo） |
| 排程沒有 leader | `scheduler_is_leader` 在該環境所有 worker 的總和為 0 | 2 分鐘 | critical（正式）／warning（Demo） |
| 監控資料中斷 | 後端指標超過 10 分鐘沒有新資料 | 10 分鐘 | critical（正式）／warning（Demo） |
| 前端錯誤激增 | Faro 回報的 JS 錯誤明顯增加（門檻接入後再定） | 10 分鐘 | warning |

### 6.1 Telegram 通知

- 建一個**專用的告警 bot**，不與後端的 `TELEGRAM_BOT_TOKEN` 共用，避免後端 bot 出問題時連告警也收不到。bot token 只存在 Grafana Cloud 的 contact point 設定，不進 repo。
- Demo 與正式先共用一個告警聊天室。保留 `telegram-production`、`telegram-demo` 兩個通知目的地，各自套用以下頻率。
- Notification policy：依 `env` 分流；以 `env`、`service`、`alertname` 分組。
  - 正式：critical 每 1 小時重複提醒，warning 每 4 小時。
  - Demo：每 12 小時重複提醒。
- 訊息標題格式：`[PRODUCTION][backend] 5xx 比例過高`，內文附目前數值與儀表板連結；恢復時發送「已恢復」。

## 7. 機密與個資

- 新增機密（見 [07 §7](07-security.md#7-機密與加密)）：`OTEL_EXPORTER_OTLP_HEADERS`（Grafana Cloud OTLP 驗證）、EC2 上 Alloy 使用的 Grafana Cloud token。
- log 會送到第三方服務，[07 §8](07-security.md#8-日誌與個資) 的「不記錄」規則更要嚴格遵守；Faro 不送使用者輸入內容與 cookie。

## 8. 免費額度（2026-12-02 已對照官方頁面確認）

方案內容可能變動，每次調整規劃時再對照一次。

| 服務 | 項目 | 免費額度（官方） | 本規劃的用量估計 |
|---|---|---|---|
| Grafana Cloud | 指標 | 每月 10k 活躍序列 | 後端 2 環境 + 正式 Redis，預估數千條；route 標籤用樣板，避免序列爆量 |
| | log | 每月 50 GB | 小規模，遠低於額度 |
| | 追蹤 | 每月 50 GB | Demo 與正式均取樣 100%，部署後觀察實際用量 |
| | 保留期 | 指標、log、追蹤皆 14 天 | 足以排查近期問題 |
| | Synthetic Monitoring | 每月 100k 次 API 檢查、10k 次瀏覽器檢查 | 約 6 萬次 API 檢查（§4） |
| | Frontend Observability（Faro） | 每月 50k sessions、10k replay sessions | 視流量 |
| | 使用者 | 3 位活躍使用者 | 1 位 |
| Render | 免費 Web Service 時數 | 每個 workspace 每月 750 小時；用完後所有免費服務停到下個月；每月 1 日重置、不累積 | 一直喚醒：31 天月份 744 小時（剩 6 小時），見 §4.1 |
| | 休眠 | 15 分鐘沒有進站流量即休眠，喚醒約 1 分鐘；休眠不計時數 | — |
| | log stream | 免費 Web Service 支援 | 不使用（Grafana Cloud 不直接收 syslog） |
| Supabase | 專案暫停 | 7 天內活動量低就暫停；每天少量資料庫請求即足夠；暫停後 1 年內可恢復，資料與設定保留 | 每 5 分鐘一次 `/readyz` |
| | 容量與數量 | 每個專案 500 MB 資料庫；最多 2 個活躍專案 | Demo 1 個 |
| | 備份 | 免費方案不含自動備份 | Demo 資料可拋棄 |
| | 指標端點 | 免費方案不提供 | 只用 `postgres_available` |
| Vercel | Drains（log、trace） | 只有 Pro、Enterprise；Hobby 沒有 | 不使用 |
| | Runtime Logs | Hobby 只保留 1 小時 | 前端錯誤改用 Faro |

**仍需確認**：

- Vercel Hobby 方案下，`@vercel/otel` 能否把伺服器端追蹤送到 Grafana Cloud（官方 Drains 頁面未提及，前端重構時實測）。
- Grafana Cloud 免費方案能否使用 Metrics Endpoint 代管抓取（每分鐘抓 Demo 後端 `/metrics`）；不行時改由程式以 OTLP 推送指標（需新增 Prometheus → OpenTelemetry bridge 依賴，並寫 ADR）。

來源：[Render 免費方案](https://render.com/docs/free)、[Grafana Cloud 價格](https://grafana.com/pricing/)、[Supabase 專案暫停](https://supabase.com/docs/guides/platform/free-project-pausing)、[Supabase 價格](https://supabase.com/pricing)、[Supabase Metrics API](https://supabase.com/docs/guides/telemetry/metrics)、[Vercel Drains](https://vercel.com/docs/drains)、[Vercel Hobby 方案](https://vercel.com/docs/plans/hobby)。

## 9. 待決定事項

| 項目 | 說明 |
|---|---|
| 儀表板與規則的部署方式 | 手動匯入，或用 Grafana Terraform provider／API 由 CI 同步 |

Outbox 連續派送滿批次時，每秒於批次之間更新積壓數量與最舊事件年齡；不必等待排空。
