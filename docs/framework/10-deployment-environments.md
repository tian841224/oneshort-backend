# 框架 10 — 部署環境規劃（Demo 與正式）

> 狀態：規劃中（2026-12-02 記錄使用者規劃）。決策紀錄見 [ADR-DRAFT-08](../adr/ADR-DRAFT-08-deployment-environments.md)。
> 前端（`oneshort-frontend`）尚未開始重構，本文件的前端欄位是預計使用的平台（Demo 與正式都用 Vercel）。
> 設定變數、健康檢查、關機與發版流程仍以 [09 設定、觀測、部署](09-operations.md) 為準；本文件只描述「每個環境跑在哪裡」。

## 1. 環境總覽

| 元件 | Demo 環境（免費） | 正式環境 |
|---|---|---|
| 前端（Next.js） | Vercel | Vercel |
| 後端（`oneshort` image） | Render 免費 Web Service | AWS EC2 |
| PostgreSQL | Supabase 免費專案 | Supabase |
| Redis | Render 免費 Key Value | AWS EC2（與後端同機） |
| `APP_ENV` | `staging` | `production` |
| `DEPLOY_ENV`（監控標籤 `env`） | `demo` | `production` |
| 監控 | Grafana Cloud（見 [11](11-observability.md)） | Grafana Cloud（見 [11](11-observability.md)） |

兩個環境使用**同一個 image、同一份程式碼**，差異只在環境變數（見 [09 §1](09-operations.md#1-設定internalplatformconfig)）。業務與安全參數是程式常數，不因環境改變。

## 2. Demo 環境（免費）

用途：展示與試用。不保證資料保存，不承諾可用性。

### 2.1 拓樸

```text
瀏覽器 ──HTTPS──► Vercel（前端）
   │
   └─HTTPS / WSS──► Render Web Service：oneshort all ×1
                        ├──► Supabase PostgreSQL（免費專案）
                        └──► Render Key Value（免費）
```

- 只有一個免費 Web Service，因此跑 `oneshort all`（api + worker 同一程序）。
- Web Service 與 Key Value 放在同一個 Render region，Redis 使用內部連線字串。
- 資料庫用 Supabase 免費專案，不用 Render 免費 Postgres（後者建立 30 天後到期）。Supabase 專案的 region 選擇與 Render region 相近的地區以降低延遲。
- 連線方式與正式環境相同，使用 Session pooler（見 [§3.2](#32-supabase-連線方式)）。

### 2.2 免費方案的限制與因應

以下依 Render 與 Supabase 官方免費方案說明整理（2026-12-02 對照官方頁面，詳見 [11 §8](11-observability.md#8-免費額度2026-12-02-已對照官方頁面確認)）。

| 限制 | 影響 | 因應 |
|---|---|---|
| Web Service 閒置 15 分鐘會休眠，下一個請求才喚醒（冷啟動約 1 分鐘） | 第一個請求很慢；休眠期間 WebSocket 中斷、排程工作與 outbox 派送都不執行 | 外部檢查每 5 分鐘一次，服務不會休眠（見下一列）；若檢查中斷而休眠，喚醒後 worker 才接續工作，客戶端重連後以 REST 重抓 |
| 每個 workspace 每月 750 小時免費時數，用完後所有免費服務停到下個月 | 一直保持喚醒，31 天的月份用掉 744 小時，只剩 6 小時緩衝 | Demo 採一直喚醒（無冷啟動）；workspace 只能放這一個免費服務，見 [11 §4.1](11-observability.md#41-render-免費時數demo-後端一直保持喚醒) |
| Supabase 免費專案 7 天內活動量低會暫停 | 暫停期間後端連不到資料庫，`/readyz` 回 503；1 年內可在 Supabase 後台恢復，資料與設定保留 | Grafana Cloud Synthetic Monitoring 每 5 分鐘打一次後端 `/readyz`（會 ping PostgreSQL），保持專案活躍，見 [11 §4](11-observability.md#4-synthetic-monitoring取代-uptimerobot) |
| Supabase 免費專案不含自動備份；每個專案 500 MB、最多 2 個活躍專案 | 資料遺失無法還原 | Demo 資料視為可拋棄；需要時重建並重跑 `migrate up`、`seed-catalog`（必要時 `seed`） |
| 免費 Key Value 不持久化、容量小 | 重啟後清空 | 符合 Redis 的定位（可清空，見 [design/01 §2](../design/01-system-architecture.md#2-儲存角色)），不需處理 |
| 免費 Web Service 可能不能使用 pre-deploy 指令（官方免費方案頁面未提及，需確認） | 無法在部署流程中自動跑 `migrate up`、`seed-catalog` | **待決定**：從本機或 CI 以外部連線字串執行，或另行設計（見 §4） |

### 2.3 跨站部署注意事項

前端在 `*.vercel.app`、後端在 `*.onrender.com`，兩者是不同的「site」，session cookie 屬於第三方 cookie：

- `SESSION_COOKIE_SAMESITE=None`（cookie 一律 `Secure`，見 [07 §4](07-security.md#4-session-與-cookie)）。
- `HTTP_ALLOWED_ORIGINS` 要列出 Vercel 的正式網域；Vercel 的 preview 網域每次不同，不列入白名單。
- 部分瀏覽器（例如 Safari）預設封鎖第三方 cookie，登入狀態可能無法維持。**待決定**：Demo 是否接受此限制，或改用自訂網域讓前後端同站（例如 `app.<domain>` 與 `api.<domain>`），此時 `SameSite` 可回到 `Lax`。

## 3. 正式環境

### 3.1 拓樸

```text
瀏覽器 ──HTTPS──► Vercel（前端）
   │
   └─HTTPS / WSS──► AWS EC2
                     ├─ oneshort（deploy/compose.yaml）
                     ├─ Redis（同一份 compose）
                     └─ Grafana Alloy（同一份 compose，送監控資料到 Grafana Cloud）
                              │
                              └──► Supabase PostgreSQL（外部服務）
```

- EC2 上以 [09 §6](09-operations.md#6-部署) 的 `deploy/compose.yaml` 部署；compose 內包含 `oneshort`、Redis 與 Grafana Alloy（監控，見 [11](11-observability.md)），**不包含 PostgreSQL**，`DB_URL` 指向 Supabase。
- 現階段跑 `oneshort all` ×1；需要擴充時依 [design/01 §1](../design/01-system-architecture.md#1-執行拓樸) 拆成 `api` ×N + `worker` ×2。
- Redis 與後端同機，EC2 重啟時 Redis 一起清空，不影響資料正確性。

### 3.2 Supabase 連線方式

| 連線方式 | 是否可用 | 原因 |
|---|---|---|
| Transaction pooler（Supavisor，port 6543） | **不可用** | 每個交易可能換一條後端連線：worker 的 session 層級 `pg_try_advisory_lock` 選主會失效（見 [06 §4.1](06-events-and-jobs.md#41-leader-選舉)），pgx 預設的 prepared statement 也會出錯 |
| Session pooler | 可用 | 一條用戶端連線固定對應一條後端連線；支援 IPv4 |
| Direct connection | 可用 | 預設只有 IPv6；EC2 需設定 IPv6，或購買 Supabase 的 IPv4 附加功能 |

- 建議先用 Session pooler；EC2 與 Supabase 放在相近的 region 以降低延遲。
- `DB_MAX_CONNS` 加上 worker 的 advisory lock 專用連線與 `migrate` 的連線，總數不得超過 Supabase 方案的連線上限。
- 連線層的 `statement_timeout`、`idle_in_transaction_session_timeout`（見 [04](04-data-and-transactions.md)）在 Supabase 上同樣要生效，建置時驗證。

### 3.3 備份

[09 §6](09-operations.md#6-部署) 要求每日全量 + WAL 歸檔、每季還原演練。Supabase 的每日備份與 PITR（時間點還原）依方案而定。**待決定**：正式環境採用的 Supabase 方案是否滿足此要求；不滿足時需另外排程 `pg_dump` 到外部儲存。

## 4. 待決定事項

| 項目 | 說明 |
|---|---|
| 網域與 cookie | 是否使用自訂網域讓前後端同站（影響 `SESSION_COOKIE_SAMESITE` 與 Safari 等瀏覽器的登入）。正式環境前端在 Vercel、後端在 EC2，同樣適用 §2.3 的跨站注意事項，建議正式環境使用自訂網域 |
| Demo 的 migration 執行方式 | 免費 Render 沒有 pre-deploy 指令；決定由誰、在何時執行 `migrate up` 與 `seed-catalog` |
| Demo 部署描述 | 使用 Render Dashboard 手動設定，或另寫 Render Blueprint；任一方式都不得取代正式環境的 `deploy/compose.yaml` |
| EC2 的 TLS 終止 | 反向代理（例如 Caddy、Nginx）或 AWS 負載平衡器；需支援 WebSocket，終止寬限期 ≥ 30 秒（見 [09 §5](09-operations.md#5-關機)） |
| Supabase 方案 | 連線上限、備份與 PITR 是否符合 §3.3 |
| CI 部署目標 | CI 部署正式環境（EC2）的方式；Demo 是否也由 CI 自動部署 |
