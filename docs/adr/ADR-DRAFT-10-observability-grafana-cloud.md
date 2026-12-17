# ADR-DRAFT-10：監控集中到 Grafana Cloud，告警送 Telegram

- 狀態：草稿（決策第 5 點的前端監控於 2026-12-17 起改由前端專案自行決定，不再屬於本 ADR 範圍；本 ADR 只管共用的 Grafana Cloud stack 與後端）
- 日期：2026-12-02
- 範圍：platform/observability、部署設定、前端（重構時）

後端的連線設定、取樣與外送欄位由 [ADR-DRAFT-33](ADR-DRAFT-33-backend-telemetry.md) 補充。

## 背景

[framework/09](../framework/09-operations.md) 規定了服務要輸出的 log、指標與健康檢查，但沒有規定送到哪裡、怎麼看、怎麼告警。使用者在 2026-12-02 要求：Demo 與正式環境所有服務（前端、後端、PostgreSQL、Redis）的錯誤與狀態集中到 Grafana Cloud，能清楚分辨哪個環境的哪個服務出問題，告警送 Telegram。兩個環境都以免費或低成本為優先。

## 決策

1. 所有訊號集中到同一個 Grafana Cloud stack，統一帶 `env`（`demo`、`production`）與 `service`（`frontend`、`backend`、`postgres`、`redis`）標籤；後端自己加上標籤，`env` 的值直接用 `APP_ENV`（2026-12-02 起 `APP_ENV` 改為 `local`、`demo`、`production`，不另設 `DEPLOY_ENV`）。
2. 外部可用性檢查使用 Grafana Cloud Synthetic Monitoring，不另用 UptimeRobot；Demo 後端的檢查同時負責讓 Supabase 免費專案保持活躍。
3. 後端指標：Demo 由 Grafana Cloud 代管抓取 `/metrics`（bearer token 保護），正式由 EC2 上的 Grafana Alloy 抓取。Demo 外部檢查每 5 分鐘一次，Demo 後端因此一直保持喚醒（31 天月份用 744 小時，在 750 小時免費額度內），Render workspace 只能放這一個免費服務。
4. 後端 log：Demo 以 OpenTelemetry log bridge 從程式送出 OTLP；正式由 Alloy 讀容器 stdout。
5. 前端（重構時）：Grafana Faro 收瀏覽器錯誤，`@vercel/otel` 送伺服器端追蹤；不使用 Vercel log drain。
6. 新增後端指標 `postgres_available`，與既有的 `redis_available` 對應。
7. 告警規則與總覽儀表板以檔案放在 `deploy/observability/`，透過 PR 變更；告警經專用 Telegram bot 送出。
8. 新增依賴：`go.opentelemetry.io/contrib/bridges/otelslog`、`go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp`（Demo 的 OTLP log）。

細節見 [framework/11](../framework/11-observability.md)。

## 考慮過的方案

| 方案 | 結論 |
|---|---|
| A. 各平台後台各看各的（Render、Vercel、Supabase、AWS） | 未採用：無法一眼看出哪個環境哪個服務出問題，告警分散 |
| B. 集中到 Grafana Cloud（本決策） | 採納：免費額度足夠目前規模；log、指標、追蹤、外部檢查、告警在同一處 |
| C. 自架 Prometheus + Loki + Grafana 在 EC2 | 未採用：要維護監控本身，且 EC2 掛掉時監控也一起掛 |
| D. UptimeRobot 做外部檢查 + Grafana Cloud | 未採用：告警與儀表板分散兩處；Synthetic Monitoring 免費額度已足夠 |
| E. Demo 後端 log 走 Render log stream | 未採用：免費方案雖支援 log stream，但 Grafana Cloud 不直接接收 syslog |
| F. Demo 讓後端休眠：外部檢查每小時一次、指標改由程式推送 | 未採用：掛掉時最慢約 2 小時才告警、使用者會碰到冷啟動、要多 2 個依賴；而一直喚醒在 750 小時內（使用者 2026-12-02 選擇一直喚醒） |

## 後果

**好處**
- 一個儀表板看兩個環境、四個服務；告警訊息直接標明環境與服務。
- 外部檢查兼任 Supabase 保持活躍，不需要另外的排程。

**代價**
- 依賴第三方 SaaS 與其免費額度，額度變動時要調整頻率或升級方案。
- Demo 與正式的 log、指標收集路徑不同，設定要分別維護。
- Demo 後端一直喚醒，31 天月份只剩 6 小時緩衝；Render workspace 不能再放其他免費服務。
- 新增兩個 OpenTelemetry 相關依賴。

## 驗證方式

- 兩個環境部署後，總覽儀表板每一格都有資料，`env` 篩選正確。
- 手動停掉 Demo 後端（或暫停 Supabase）時，Telegram 在規則的持續時間內收到告警，恢復後收到「已恢復」。

## 相關文件

- [framework/09 設定、觀測、部署](../framework/09-operations.md)
- [framework/10 部署環境規劃](../framework/10-deployment-environments.md)
- [framework/11 監控、儀表板與告警](../framework/11-observability.md)
