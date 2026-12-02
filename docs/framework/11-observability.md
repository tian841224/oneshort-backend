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
| | 指標 | 程式以 OTLP 主動推送（Prometheus registry → OpenTelemetry bridge），**不從外部抓取**，避免喚醒休眠中的服務（見 §4.1） | EC2 上的 Grafana Alloy 在 compose 內網抓 `/metrics` |
| | log | 程式以 OTLP 送出（slog → OpenTelemetry log bridge），stdout 照常輸出供 Render 後台查看 | Alloy 讀 Docker 容器 stdout（可收到 panic 與啟動失敗），不啟用 OTLP log |
| | 追蹤 | OTLP 直送 Grafana Cloud | 同左 |
| PostgreSQL（Supabase） | 可用性 | 後端指標 `postgres_available` | 同左 |
| | 資料庫指標 | 免費方案**不提供**指標端點，只能靠 `postgres_available` 與 Supabase 後台 | 付費方案（Pro 以上）才有：Grafana Cloud 代管抓取 `https://<project-ref>.supabase.co/customer/v1/privileged/metrics`（Basic auth，使用者 `service_role`，密碼為 secret API key）；該 API 目前為 beta |
| Redis | 可用性 | 後端指標 `redis_available`（Render Key Value 沒有可用的 exporter） | 後端 `redis_available` + Alloy 內建 Redis exporter（記憶體、連線數、evictions） |

說明：

- **Vercel 的 Drains（log、trace）只有 Pro 以上方案提供**，Hobby 沒有，因此前端不走 Drains，改用 Faro 與 `@vercel/otel`。前端尚未重構，前端的接入在重構時實作。
- Demo 的後端在 Render 上無法跑 Alloy，所以指標、log、追蹤都由程式主動以 OTLP 推送。推送是對外連線，不算進站流量，不會讓 Render 服務保持喚醒。
- Demo 的 log 走 OTLP，程式崩潰前最後幾筆可能沒送出；遇到這種情況到 Render 後台看 stdout。
- 正式環境在 `deploy/compose.yaml` 加一個 `alloy` 服務，設定檔放 `deploy/alloy/config.alloy`，並以 `external_labels` 補上 `env="production"`。`/metrics` 不對外公開，反向代理不轉送該路徑。

## 4. Synthetic Monitoring（取代 UptimeRobot）

用 Grafana Cloud Synthetic Monitoring 做外部可用性檢查，不另外使用 UptimeRobot：狀態、儀表板、告警都在同一個地方。

| 檢查 | 目標 | 頻率 | 判定 |
|---|---|---|---|
| `demo-frontend` | Demo 前端首頁 | 5 分鐘 | HTTP 200 |
| `demo-backend` | Demo 後端 `/readyz` | **1 小時** | HTTP 200（`/readyz` 會 ping PostgreSQL）；逾時設定要能容忍約 1 分鐘的冷啟動 |
| `production-frontend` | 正式前端首頁 | 2 分鐘 | HTTP 200 |
| `production-backend` | 正式後端 `/readyz` | 2 分鐘 | HTTP 200 |

- 每個檢查從 1 個亞洲區探測點執行，並設定 `env`、`service` 標籤。
- 執行次數估算：Demo 前端 8,640 + Demo 後端 720 + 正式 2 × 21,600 ≈ 每月 5.3 萬次，在免費額度 10 萬次內（見 §8）。
- `demo-backend` 每小時打一次 `/readyz`，同時讓 Supabase 免費專案保持活躍（Supabase 只要求每天有少量資料庫請求），取代 [10](10-deployment-environments.md) 原本規劃的 GitHub Actions 排程。

### 4.1 避免用完 Render 免費時數

Render 每個 workspace 每月 750 小時免費時數；用完後**所有免費 Web Service 會停到下個月 1 日**。服務休眠時不計時數，閒置 15 分鐘就會休眠。如果每 15 分鐘內就有外部請求，服務會一直醒著，一個月約用掉 744 小時，幾乎用滿。因此：

| 做法 | 說明 |
|---|---|
| 外部檢查間隔拉長到 1 小時 | 每次檢查喚醒約 1 分鐘冷啟動 + 15 分鐘閒置，一天約 6.4 小時、一個月約 200 小時（不含真實使用者） |
| Demo 不從外部抓 `/metrics` | 改由程式推送 OTLP；推送只在服務醒著時發生，不會喚醒服務 |
| Demo workspace 只放這一個免費 Web Service | 時數以 workspace 計算，其他免費服務會一起消耗 |
| 加一條時數告警 | 服務醒著時才會推送指標，因此以「本月有收到 Demo 後端指標的分鐘數」估算喚醒時數，超過 600 小時發 warning；同時定期看 Render 後台的用量頁 |
| 時數快用完時 | 暫停 `demo-backend` 檢查，或把間隔再拉長；必要時升級為付費方案 |

代價：Demo 後端掛掉時，最慢要等兩次檢查（約 2 小時）才會告警；Demo 的即時狀態以真實使用為準。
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
| 服務無法連線 | Synthetic Monitoring `probe_success == 0`（frontend、backend） | 正式 4 分鐘；Demo 前端 15 分鐘、Demo 後端連續 2 次檢查失敗 | critical（正式）／warning（Demo） |
| PostgreSQL 無法連線 | `postgres_available == 0`（含 Supabase 專案暫停） | 2 分鐘 | critical |
| Redis 無法連線 | `redis_available == 0` | 5 分鐘 | warning（推播暫停，資料不受影響） |
| 5xx 比例過高 | 5 分鐘內 5xx 比例：正式 > 1%，Demo > 5% | 5 分鐘 | critical |
| 即時管線積壓 | `outbox_oldest_unpublished_seconds > 30` | 2 分鐘 | critical |
| 排程工作失敗 | 15 分鐘內 `job_runs_total{status="failed"}` 增加 | 立即 | warning |
| 資料庫連線池吃緊 | 連線池使用率 > 80% | 5 分鐘 | warning |
| API 變慢 | P95 延遲 > 1 秒 | 10 分鐘 | warning |
| 錯誤 log 激增 | 5 分鐘內後端 `level=ERROR` log > 20 筆 | 立即 | warning |
| 監控資料中斷 | 後端指標超過 10 分鐘沒有新資料 | 10 分鐘 | critical；**只用於正式**（Demo 休眠時本來就沒有資料） |
| Render 時數將用完 | Demo 本月估算喚醒時數 > 600 小時 | 立即 | warning（只用於 Demo） |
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

## 8. 免費額度（2026-12-02 已對照官方頁面確認）

方案內容可能變動，每次調整規劃時再對照一次。

| 服務 | 項目 | 免費額度（官方） | 本規劃的用量估計 |
|---|---|---|---|
| Grafana Cloud | 指標 | 每月 10k 活躍序列 | 後端 2 環境 + 正式 Redis，預估數千條；route 標籤用樣板，避免序列爆量 |
| | log | 每月 50 GB | 小規模，遠低於額度 |
| | 追蹤 | 每月 50 GB | 需要時以取樣率控制 |
| | 保留期 | 指標、log、追蹤皆 14 天 | 足以排查近期問題 |
| | Synthetic Monitoring | 每月 100k 次 API 檢查、10k 次瀏覽器檢查 | 約 5.3 萬次 API 檢查（§4） |
| | Frontend Observability（Faro） | 每月 50k sessions、10k replay sessions | 視流量 |
| | 使用者 | 3 位活躍使用者 | 1 位 |
| Render | 免費 Web Service 時數 | 每個 workspace 每月 750 小時；用完後所有免費服務停到下個月；每月 1 日重置、不累積 | 約 200 小時（§4.1） |
| | 休眠 | 15 分鐘沒有進站流量即休眠，喚醒約 1 分鐘；休眠不計時數 | — |
| | log stream | 免費 Web Service 支援 | 不使用（Grafana Cloud 不直接收 syslog） |
| Supabase | 專案暫停 | 7 天內活動量低就暫停；每天少量資料庫請求即足夠；暫停後 1 年內可恢復，資料與設定保留 | 每小時一次 `/readyz` |
| | 容量與數量 | 每個專案 500 MB 資料庫；最多 2 個活躍專案 | Demo 1 個 |
| | 備份 | 免費方案不含自動備份 | Demo 資料可拋棄 |
| | 指標端點 | 免費方案不提供 | 只用 `postgres_available` |
| Vercel | Drains（log、trace） | 只有 Pro、Enterprise；Hobby 沒有 | 不使用 |
| | Runtime Logs | Hobby 只保留 1 小時 | 前端錯誤改用 Faro |

**仍需確認**：

- Vercel Hobby 方案下，`@vercel/otel` 能否把伺服器端追蹤送到 Grafana Cloud（官方 Drains 頁面未提及，前端重構時實測）。
- Synthetic Monitoring 檢查頻率可設定的最長間隔是否涵蓋 1 小時；不行時改用最長允許間隔，並重算 §4.1 的時數。
- Render 免費 Web Service 是否支援 pre-deploy 指令（官方免費方案頁面未提及）。

來源：[Render 免費方案](https://render.com/docs/free)、[Grafana Cloud 價格](https://grafana.com/pricing/)、[Supabase 專案暫停](https://supabase.com/docs/guides/platform/free-project-pausing)、[Supabase 價格](https://supabase.com/pricing)、[Supabase Metrics API](https://supabase.com/docs/guides/telemetry/metrics)、[Vercel Drains](https://vercel.com/docs/drains)、[Vercel Hobby 方案](https://vercel.com/docs/plans/hobby)。

## 9. 待決定事項

| 項目 | 說明 |
|---|---|
| 告警聊天室 | Demo 與正式是否分成兩個 Telegram 聊天室 |
| 儀表板與規則的部署方式 | 手動匯入，或用 Grafana Terraform provider／API 由 CI 同步 |
| 追蹤取樣率 | 正式環境的取樣比例 |
