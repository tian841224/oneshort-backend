# 框架 11 — 監控、儀表板與告警（Grafana Cloud）

> 狀態：規劃中（2026-12-02 使用者確認方向：集中到 Grafana Cloud，告警送 Telegram）。決策紀錄見 [ADR-DRAFT-10](../adr/ADR-DRAFT-10-observability-grafana-cloud.md)。
> 服務要輸出什麼（log 欄位、指標名稱、健康檢查）以 [09](09-operations.md) 為準；本文件描述**送到哪裡、怎麼看、怎麼告警**。環境與平台見 [10](10-deployment-environments.md)。

## 1. 目標

- Demo 與正式環境的所有服務（前端、後端、PostgreSQL、Redis）的狀態、錯誤、log 都集中在**同一個 Grafana Cloud stack**。
- 打開一個總覽儀表板，就能看出「哪個環境的哪個服務掛了或變差」。
- 任何服務掛掉或錯誤率異常，Telegram 會收到告警，訊息標明環境與服務。

## 2. 統一標籤（所有訊號都必須帶）

| 標籤 | 值 | 說明 |
|---|---|---|
| `env` | `demo`、`production` | 來自後端設定 `DEPLOY_ENV`（見 [09 §1](09-operations.md#1-設定internalplatformconfig)）；其他來源由收集端補上 |
| `service` | `frontend`、`backend`、`postgres`、`redis` | 服務名稱，固定這四個值 |

- **後端自己加上標籤**，不依賴收集端：
  - 指標：`/metrics` 的 registry 以 `env`、`service="backend"` 包裝，每條序列都帶這兩個標籤。
  - log：slog 的根 logger 帶 `env`、`service` 欄位。
  - 追蹤與 OTLP log：OpenTelemetry resource 設 `deployment.environment=<env>`、`service.name=oneshort-backend`、`service.namespace=oneshort`。
- 收集端（Alloy、Grafana Cloud 代管抓取、Synthetic Monitoring）在各自設定中加上同樣的 `env`、`service`。
- 儀表板與告警規則一律以 `env`、`service` 篩選與分組。

## 3. 各服務如何接入

| 服務 | 訊號 | Demo | 正式 |
|---|---|---|---|
| 前端（Vercel） | 可用性 | Synthetic Monitoring HTTP 檢查首頁 | 同左 |
| | 瀏覽器錯誤、Web Vitals | Grafana Faro Web SDK（前端重構時加入） | 同左 |
| | 伺服器端（Next.js）錯誤與追蹤 | `@vercel/otel` 以 OTLP 送 Grafana Cloud（需確認 Hobby 方案可用） | 同左 |
| 後端 | 可用性 | Synthetic Monitoring 打 `/readyz` | 同左 |
| | 指標 | Grafana Cloud 代管抓取（Metrics Endpoint）以 `METRICS_BEARER_TOKEN` 抓 `https://<demo 後端>/metrics` | EC2 上的 Grafana Alloy 在 compose 內網抓 `/metrics` |
| | log | 程式以 OTLP 送出（slog → OpenTelemetry log bridge），stdout 照常輸出供 Render 後台查看 | Alloy 讀 Docker 容器 stdout（可收到 panic 與啟動失敗），不啟用 OTLP log |
| | 追蹤 | OTLP 直送 Grafana Cloud | 同左 |
| PostgreSQL（Supabase） | 可用性 | 後端指標 `postgres_available` | 同左 |
| | 資料庫指標 | Grafana Cloud 代管抓取 Supabase 的 Prometheus 指標端點（需確認免費專案是否提供） | 同左 |
| Redis | 可用性 | 後端指標 `redis_available`（Render Key Value 沒有可用的 exporter） | 後端 `redis_available` + Alloy 內建 Redis exporter（記憶體、連線數、evictions） |

說明：

- **Vercel 的 log drain** 需要付費方案（需確認），因此前端不走 log drain，改用 Faro 與 `@vercel/otel`。前端尚未重構，前端的接入在重構時實作。
- Demo 的後端在 Render 上無法跑 Alloy，所以指標改由 Grafana Cloud 從外部抓（有 bearer token 保護），log 改由程式主動送出。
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
- 執行次數估算：Demo 2 × 8,640 + 正式 2 × 21,600 ≈ 每月 6 萬次，需在免費額度內（見 §8）。
- `demo-backend` 每 5 分鐘打 `/readyz`，同時讓 Supabase 免費專案保持活躍，取代 [10](10-deployment-environments.md) 原本規劃的 GitHub Actions 排程。
- Demo 後端會因檢查與指標抓取而一直保持喚醒，用掉 Render 每月約 744 小時免費時數（額度約 750 小時，只能有這一個常駐的免費服務）。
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
- **第 4 列：即時與排程**：`ws_connections`、outbox 積壓、`job_runs_total{status="failed"}`。
- **第 5 列：資料庫與 Redis**：連線池使用率、交易重試、Supabase 連線數與容量（有 Supabase 指標時）、Redis 記憶體（正式）。
- **第 6 列：錯誤 log**：`level=ERROR` 的 log 串流，可依 `request_id` 點到對應追蹤。
- **第 7 列：前端**：JS 錯誤數、Web Vitals（Faro 接入後）。

## 6. 告警規則（Grafana Alerting → Telegram）

規則定義放 `deploy/observability/alerts.yaml`（Grafana 告警規則的匯出格式），變更走 PR。每條規則都帶 `env`、`service`、`severity`。

| 規則 | 條件 | 持續時間 | 嚴重度 |
|---|---|---|---|
| 服務無法連線 | Synthetic Monitoring `probe_success == 0`（frontend、backend） | 正式 4 分鐘；Demo 15 分鐘（容忍冷啟動） | critical |
| PostgreSQL 無法連線 | `postgres_available == 0`（含 Supabase 專案暫停） | 2 分鐘 | critical |
| Redis 無法連線 | `redis_available == 0` | 5 分鐘 | warning（推播暫停，資料不受影響） |
| 5xx 比例過高 | 5 分鐘內 5xx 比例：正式 > 1%，Demo > 5% | 5 分鐘 | critical |
| 即時管線積壓 | `outbox_oldest_unpublished_seconds > 30` | 2 分鐘 | critical |
| 排程工作失敗 | 15 分鐘內 `job_runs_total{status="failed"}` 增加 | 立即 | warning |
| 資料庫連線池吃緊 | 連線池使用率 > 80% | 5 分鐘 | warning |
| API 變慢 | P95 延遲 > 1 秒 | 10 分鐘 | warning |
| 錯誤 log 激增 | 5 分鐘內後端 `level=ERROR` log > 20 筆 | 立即 | warning |
| 監控資料中斷 | 後端指標超過 10 分鐘沒有新資料 | 10 分鐘 | critical（正式）／warning（Demo） |
| 前端錯誤激增 | Faro 回報的 JS 錯誤明顯增加（門檻接入後再定） | 10 分鐘 | warning |

### 6.1 Telegram 通知

- 建一個**專用的告警 bot**，不與後端的 `TELEGRAM_BOT_TOKEN` 共用，避免後端 bot 出問題時連告警也收不到。bot token 只存在 Grafana Cloud 的 contact point 設定，不進 repo。
- Contact point：`telegram-production`、`telegram-demo`。可先指向同一個聊天室，日後再拆開。
- Notification policy：依 `env` 分流；以 `env`、`service`、`alertname` 分組。
  - 正式：critical 每 1 小時重複提醒，warning 每 4 小時。
  - Demo：每 12 小時重複提醒。
- 訊息標題格式：`[PRODUCTION][backend] 5xx 比例過高`，內文附目前數值與儀表板連結；恢復時發送「已恢復」。

## 7. 機密與個資

- 新增機密（見 [07 §7](07-security.md#7-機密與加密)）：`OTEL_EXPORTER_OTLP_HEADERS`（Grafana Cloud OTLP 驗證）、EC2 上 Alloy 使用的 Grafana Cloud token。
- log 會送到第三方服務，[07 §8](07-security.md#8-日誌與個資) 的「不記錄」規則更要嚴格遵守；Faro 不送使用者輸入內容與 cookie。

## 8. 免費額度（需確認）

以下是撰寫時（2026-12）對各服務免費方案的理解，**建置前必須到官方頁面再確認**：

| 服務 | 項目 | 理解中的免費額度 | 本規劃的用量估計 |
|---|---|---|---|
| Grafana Cloud | 指標 | 約 10,000 條活躍序列 | 後端 2 環境 + Supabase + Redis，預估數千條；route 標籤用樣板，避免序列爆量 |
| | log | 約 50 GB／月 | 小規模，遠低於額度 |
| | 追蹤 | 約 50 GB／月 | 需要時以取樣率控制 |
| | 保留期 | 約 14 天 | 足以排查近期問題 |
| | Synthetic Monitoring | 約 100,000 次執行／月 | 約 6 萬次（§4） |
| | Frontend Observability（Faro） | 有免費 session 額度 | 視流量 |
| | Metrics Endpoint 代管抓取 | 免費方案是否可用、抓取間隔 | 2 個後端 + 2 個 Supabase 專案 |
| Supabase | Prometheus 指標端點 | 免費專案是否提供 | — |
| Vercel | log drain | 可能只有付費方案提供 | 不使用 |
| Vercel | `@vercel/otel` 自訂 OTLP 目的地 | Hobby 方案是否可用 | — |
| Render | 免費 Web Service 時數 | 約 750 小時／月 | 約 744 小時（一直喚醒） |

## 9. 待決定事項

| 項目 | 說明 |
|---|---|
| 告警聊天室 | Demo 與正式是否分成兩個 Telegram 聊天室 |
| 儀表板與規則的部署方式 | 手動匯入，或用 Grafana Terraform provider／API 由 CI 同步 |
| 追蹤取樣率 | 正式環境的取樣比例 |
