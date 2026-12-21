# 框架 10 — 部署環境規劃（Demo 與正式）

> 狀態：規劃中（2026-12-02 記錄使用者規劃）。決策紀錄見 [ADR-DRAFT-08](../adr/ADR-DRAFT-08-deployment-environments.md)。
> 本文件的前端欄位只記錄前端站台所在的平台與網域，供規劃後端的網域、cookie 與 Origin 白名單使用；前端本身的部署方式不在本文件範圍。
> 設定變數、健康檢查、關機與發版流程仍以 [09 設定、觀測、部署](09-operations.md) 為準；本文件只描述「每個環境跑在哪裡」。

## 1. 環境總覽

| 元件 | Demo 環境（免費） | 正式環境 |
|---|---|---|
| 前端站台 | Vercel | Vercel |
| 後端（`oneshort` image） | Render 免費 Web Service | AWS EC2 |
| PostgreSQL | Supabase 免費專案 | Supabase |
| Redis | Render 免費 Key Value | AWS EC2（與後端同機） |
| `APP_ENV`（也是監控標籤 `env`） | `demo` | `production` |
| 監控 | Grafana Cloud（見 [11](11-observability.md)） | Grafana Cloud（見 [11](11-observability.md)） |

兩個環境使用**同一個 image、同一份程式碼**，差異只在 `APP_ENV` 選到的環境設定，以及各環境自己的連線字串與機密（見 [09 §1](09-operations.md#1-設定internalplatformconfig)）。業務與安全參數是程式常數，不因環境改變。

後端程式已支援選填的 OTLP 連線。Render 與 EC2 分別設定 [兩項連線資料](09-operations.md#11-環境變數機密與連線字串)，不要傳給前端。Demo 送出追蹤與日誌，正式僅送追蹤。以下監控拓樸為部署目標，Alloy、儀表板、外部檢查與告警待另案設定及實測。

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
| Supabase 免費專案不含自動備份；每個專案 500 MB、最多 2 個活躍專案 | 資料遺失無法還原 | Demo 資料視為可拋棄；需要時重建並重跑 `migrate up`、`seed-catalog`、`seed`（示範資料） |
| 免費 Key Value 不持久化、容量小 | 重啟後清空 | 已保存的 PostgreSQL 快照不受影響。未彙整的在線峰值可能偏低或缺日，見 [design/01 §2](../design/01-system-architecture.md#2-儲存角色) |
| 免費 Web Service 不能跑一次性工作、不能開 shell；pre-deploy 指令官方免費方案頁面未提及 | 無法在 Render 上跑 `migrate up`、`seed-catalog` | 由 GitHub Actions 以外部連線字串執行，再觸發 Render 部署（§2.5） |

### 2.3 示範資料

Demo 以 `oneshort seed` 建立示範資料（2026-12-02 Tian 確認；2026-12-07 Tian 調整為包含管理員、一般會員與訪客三種身分；允許條件見 [09 §1](09-operations.md#1-設定internalplatformconfig)）。規則：

- 帳號、角色、公會、初始成員、隊伍與公告在同一交易寫入，重複執行不會產生重複資料。訪客僅在首次建立時寫入 24 小時有效的 session，避免立刻被清理排程標記過期。
- 建立三種身分示範帳號：管理員（`ADMIN01`、PIN `1234`）、一般會員（雙角色 `DEMO01`／`DEMO01B`、PIN `1234`）與訪客；Demo 環境資料視為可拋棄，開放示範管理員方便試用管理功能。
- 「示範公會」採開放加入（`OPEN`），由 `ADMIN01` 所屬帳號擔任會長，`DEMO01` 所屬帳號擔任一般成員（C115）。`seed` 不加入訪客，也不代填成員的配對偏好。兩個指定角色都須啟用，且角色 ID、代碼與所屬帳號須符合示範資料。任一身分不符就略過建會，使用示範代碼的其他玩家也不會被加入。
- 以固定 ID `01900000-0000-7000-8000-000000000301` 辨識示範公會，同名的玩家公會不受影響。既有環境首次補建後，重跑保留公會設定、職務及成員異動，不加回已離會的成員，也不重建已解散的公會。輸出 `guilds` 是這次新建的公會數（0 或 1）。
- `ADMIN01` 建立公開快速房，`DEMO01` 建立需審核的公開預約團，開打時間為建立時的隔天同一時間（遊戲時區）。兩隊各六席，允許未綁定 Discord 的角色加入。
- `party.demo_parties` 記錄兩種示範隊伍的 ID。再次執行只補缺少或已關團的類型。隱藏、改名或更動設定的隊伍都保留，原隊照常走閒置與關團流程。輸出 `parties` 是這次新建的隊數。
- 示範角色已停用、改代碼或移轉時跳過該隊。管理員帳號若已有即時隊伍或待審中的即時申請，先略過快速房，避免取代玩家的操作。只使用固定示範身分，不依名稱認領其他隊伍。
- `ADMIN01` 的帳號、管理權、角色 ID、代碼與歸屬符合且角色啟用時，首次建立一則有效且未置頂的歡迎公告（固定 ID `01900000-0000-7000-8000-000000000401`），不建立跑馬燈。`moderation.demo_announcement_seed` 保留首次建立紀錄，重跑不影響編輯、停用或刪除結果。輸出 `announcements` 是本次新增公告數（0 或 1）。
- 回滾示範隊伍的 migration 前，先保存 `party.demo_parties` 對照。回滾會移除對照表並保留隊伍。重新套用後先還原仍存在的隊伍對照，再執行 `seed`，以免重複建隊。

### 2.4 網域

Demo 也使用自訂網域，規則見 [§5](#5-網域與-cookie)。

### 2.5 部署流程（`demo` 分支 → Demo 環境）

> 2026-12-03 Tian 決定：Demo 從獨立的 `demo` 分支部署，合併進 `demo` 就自動部署。

**分支**：平常的開發照舊合併進 `develop`；要更新 Demo 時，開一個 `develop` → `demo` 的 PR，CI 通過後合併。`demo` 與 `master` 只能透過 PR 合併（GitHub ruleset，Tian 在後台設定）。

**流程**（`.github/workflows/deploy-demo.yml`，push 到 `demo` 時觸發，也可以手動重跑）：

1. GitHub Actions 先編譯一次 `oneshort`，再以 `APP_ENV=demo` 執行 `migrate up`、`seed-catalog` 與 `seed`，都連線到 Supabase 的 session pooler。migration 一定要在新版程式上線前跑：`/readyz` 會比對資料庫版本與程式預期版本，不一致就回 503。`migrate` 與 `seed-catalog` 只載入資料庫設定（`APP_ENV`、`DB_URL`）；`seed` 另需 `PIN_PEPPER`。
2. 呼叫 Render deploy hook，加上 `ref=<commit SHA>` 指定部署這次的 commit。Render 的 Auto-Deploy 要關掉，只由這個 workflow 觸發，才能保證 migration 先跑。
3. 每 15 秒打一次 `<DEMO_BACKEND_URL>/readyz`，15 分鐘內回 200 就算成功。

限制：

- 這次部署沒有新 migration 時，舊版程式的 `/readyz` 本來就回 200，第 3 步無法分辨新舊版本，只能確認服務正常；要確認新版上線請看 Render 後台的部署紀錄。
- migration 必須相容舊版程式（先加後刪），因為 migration 跑完到新版上線之間，舊版程式仍在服務。

**GitHub 設定**（Settings → Environments → 新增 `demo`，Deployment branches 只允許 `demo`）：

| 名稱 | 種類 | 內容 |
|---|---|---|
| `DB_URL` | Secret | Supabase Demo 專案的 **Session pooler** 連線字串（port 5432），結尾加 `?sslmode=require` |
| `PIN_PEPPER` | Secret | 與 Render 上的值相同；`oneshort seed` 雜湊示範帳號 PIN 使用 |
| `METRICS_BEARER_TOKEN` | Secret | 與 Render 上的值相同；`APP_ENV=demo` 的設定驗證要求它存在 |
| `RENDER_DEPLOY_HOOK_URL` | Secret | Render 服務 Settings → Deploy Hook 的網址（網址內含金鑰） |
| `DEMO_BACKEND_URL` | Variable | Demo 後端網址，例如 `https://oneshort-demo-api.tian1224.com`，不加結尾斜線；沒設時略過第 3 步 |

**Render 設定**（Dashboard 手動建立，不使用 Blueprint）：

| 項目 | 值 |
|---|---|
| 類型 | Web Service，Free，從 GitHub repo 建立 |
| Branch | `demo` |
| Language／Runtime | Docker；Dockerfile Path `deploy/Dockerfile`，Docker Build Context `.` |
| Auto-Deploy | Off |
| Health Check Path | `/livez`（Supabase 暫停時 `/readyz` 會回 503，用 `/readyz` 會讓 Render 判定服務不健康；資料庫狀態由 Synthetic Monitoring 打 `/readyz` 監看） |
| 環境變數 | `APP_ENV=demo`、`DB_URL`（同上）、`REDIS_URL`（同一個 region 的 Render Key Value 內部連線字串，1.1 起必填）、`PIN_PEPPER`（Secret，缺少時服務啟動失敗；更換後既有 PIN 全部無法驗證）、`PARTY_PASSWORD_KEYS`（Secret，3.2 起必填，缺少或格式不正確時服務啟動失敗；格式 `<keyId>:<base64 的 32 位元組>`，用 `openssl rand -base64 32` 產生；輪替時把新金鑰放在最前面，舊金鑰留在後面，仍可解密用它加密的隊伍密碼）、`DISCORD_CLIENT_ID`、`DISCORD_CLIENT_SECRET`（1.7 起必填）、`METRICS_BEARER_TOKEN`、`PORT=8080`（程式固定聽 8080） |
| Custom Domain | `oneshort-demo-api.tian1224.com` |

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

- EC2 上以 [09 §6](09-operations.md#6-部署) 的 `deploy/compose.yaml` 部署；目標配置包含 `oneshort`、Redis 與 Grafana Alloy（監控另案接入，見 [11](11-observability.md)），**不包含 PostgreSQL**，`DB_URL` 指向 Supabase。
- 現階段跑 `oneshort all` ×1；需要擴充時依 [design/01 §1](../design/01-system-architecture.md#1-執行拓樸) 拆成 `api` ×N + `worker` ×2。
- 單機單一容器時，[09 §6](09-operations.md#6-部署) 的「滾動更新」實際上是重啟：更新期間 API 中斷數秒、所有 WebSocket 斷線後重連。現階段接受這個中斷，發版選在離峰時段；需要不中斷時再改成兩個容器輪替或拆成多實例。
- Redis 與後端同機，EC2 重啟時 Redis 也會清空。PostgreSQL 的業務資料和已保存的快照不受影響。尚未彙整的在線峰值可能偏低或缺日，見 [design/01 §2](../design/01-system-architecture.md#2-儲存角色)。

### 3.2 Supabase 連線方式

| 連線方式 | 是否可用 | 原因 |
|---|---|---|
| Transaction pooler（Supavisor，port 6543） | **不可用** | 每個交易可能換一條後端連線：worker 的 session 層級 `pg_try_advisory_lock` 選主會失效（見 [06 §4.1](06-events-and-jobs.md#41-leader-選舉)），pgx 預設的 prepared statement 也會出錯 |
| Session pooler | 可用 | 一條用戶端連線固定對應一條後端連線；支援 IPv4 |
| Direct connection | 可用 | 預設只有 IPv6；EC2 需設定 IPv6，或購買 Supabase 的 IPv4 附加功能 |

- 建議先用 Session pooler；EC2 與 Supabase 放在相近的 region 以降低延遲。
- 設定載入時會拒絕主機以 `.pooler.supabase.com` 結尾且 port 為 `6543` 的 `DB_URL`（Transaction pooler），啟動與 `migrate` 都直接失敗；選主的 advisory lock 與 outbox 的 `LISTEN` 都需要 session 模式。
- 連線層的 `statement_timeout`、`idle_in_transaction_session_timeout`（見 [04](04-data-and-transactions.md)）在 Supabase 上同樣要生效，建置時驗證。

### 3.3 Supabase 專案設定

- **關閉 Data API**（REST／GraphQL）：本專案只透過後端連線存取資料庫，不使用 Supabase 的自動 API。建立專案時就在後台關閉；不關閉時至少確認暴露的 schema 不含任何業務 schema（本專案不使用 `public` schema）。
- anon key、service role key 不放進前端或後端設定（後端只用資料庫連線字串）。
- Demo 與正式各自一個專案，連線字串與密碼不共用。

### 3.4 連線預算

官方數字（2026-12-02 查閱 Supabase 文件）：

| Compute | 資料庫最大連線（`max_connections`） | Pooler 最大用戶端 | 預設 pool size |
|---|---|---|---|
| Nano（免費方案） | 60 | 200 | 15 |
| Micro | 60 | 200 | 15 |

- Pool size 是 pooler 對 PostgreSQL 開的後端連線數上限，**以資料庫使用者（role）計**，不是整個專案的總數；可在後台 Database Settings 的「Connection pooling」調整。官方建議：沒有大量使用 PostgREST（本專案不用）時，pool size 最多可用到資料庫最大連線的 80%。
- Session mode 下一條用戶端連線在連線期間獨佔一條後端連線（Supavisor session mode 的運作方式；官方頁面沒有逐字寫出），所以本服務能同時開的連線數實際上受 **pool size** 限制，不是 200。達到上限時 pooler 不再接受新連線，直到既有連線關閉，表現是隨機的連線失敗與 500。
- Session mode 支援 `LISTEN`／`NOTIFY`、session 層級 advisory lock 與 prepared statement（transaction mode 不支援）。
- 免費方案的直接連線只有 IPv6；session pooler 是 IPv4。Render 與預設的 EC2 走 session pooler。
- Supabase 自己的服務也會佔用部分連線，不要把預算排到滿。

來源：[Compute and Disk](https://supabase.com/docs/guides/platform/compute-and-disk)、[Connecting to Postgres](https://supabase.com/docs/guides/database/connecting-to-postgres)、[Pooling and limits](https://supabase.com/docs/guides/database/connecting-to-postgres/pooling-and-limits)、[Connection management](https://supabase.com/docs/guides/database/connection-management)、[How to change max database connections](https://supabase.com/kb/troubleshooting/how-to-change-max-database-connections-_BQ8P5)。免費方案的 compute 資源官方註明可能變動，部署前再對照一次。

每個程序實際用到的連線：

| 用途 | 條數 |
|---|---|
| 連線池 | 環境設定 `DB.MaxConns` |
| worker 的 advisory lock 選主 | 1（`worker`、`all`） |
| outbox 派送者的 `LISTEN` | 1（只在 leader） |
| 手動或 CI 執行 `migrate`、`seed-catalog` | 執行期間約 1–2 |

規則：所有程序的總和 ≤ pool size × 0.8。

| 環境 | 部署 | `DB.MaxConns` | 備註 |
|---|---|---|---|
| Demo | `oneshort all` ×1 | 8 | 使用預設 pool size 15：8 + 選主 1 + LISTEN 1 + migrate 2 = 12 ≤ 15 × 0.8。若在後台把 pool size 調到 30，可改成 20（20 + 1 + 1 + 2 = 24 ≤ 24）；pool size 不要超過 `max_connections` 60 的 80%（48） |
| 正式 | `oneshort all` ×1 | 依選定方案的 pool size 計算 | 拆成 `api` ×N + `worker` ×2 時，N 個 api 加 2 個 worker 一起計算 |

部署前到 Supabase 後台確認 pool size 與該環境的 `DB.MaxConns` 一致，有調整時同時更新環境設定與本表。指標 `db_pool_*` 與「資料庫連線池吃緊」告警（[11 §6](11-observability.md#6-告警規則grafana-alerting--telegram)）用來觀察。

### 3.5 備份

[09 §6](09-operations.md#6-部署) 要求每日全量 + WAL 歸檔、每季還原演練。Supabase 的每日備份與 PITR（時間點還原）依方案而定。**待決定**：正式環境採用的 Supabase 方案是否滿足此要求；不滿足時需另外排程 `pg_dump` 到外部儲存。

## 4. 待決定事項

| 項目 | 說明 |
|---|---|
| EC2 的 TLS 終止 | 反向代理（例如 Caddy、Nginx）或 AWS 負載平衡器；需支援 WebSocket，終止寬限期 ≥ 30 秒（見 [09 §5](09-operations.md#5-關機)） |
| Supabase 方案 | 連線上限、備份與 PITR 是否符合 §3.5 |
| CI 部署目標 | CI 部署正式環境（EC2）的方式（Demo 已決定，見 §2.5） |
| Cloudflare 代理與來源 IP | 後端網域已改經 Cloudflare 代理（2026-12-20 Tian 表示環境已處理，部署細節之後再整理）。待補：記錄實際的 `HTTP.TrustedProxyHops` 或限制只接受 Cloudflare 連線的方式並更新 [§5.1](#51-來源-ip)；或改讀 `CF-Connecting-IP`（屬安全邊界變更，需先確認規格）。驗收：同一角色代碼在兩個不同網路各自連錯 PIN，不應互相鎖定 |
| 頭像與公會圖示的 CDN 快取 | 待在 Cloudflare 建立 Cache Rule：host 為 Demo 與正式的後端網域，路徑 `/api/v3/characters/{characterId}/avatar`、`/api/v3/guilds/{guildId}/icon`；Eligible for cache；Edge TTL 選「有 Cache-Control 時依其指示，沒有時不快取」（沿用 1 小時，404 的 `no-store` 不快取）；Browser TTL 依 origin；cache key 保留查詢字串（版本參數）；不啟用 Vary（回應一律帶 `Vary: Origin`，啟用會依來源分散快取）。圖片回應已移除 `Set-Cookie`，但 Origin 在白名單內時仍帶 `Access-Control-Allow-Origin` 與 `Access-Control-Allow-Credentials`；不依 Origin 分開快取時，第一個請求的 CORS 標頭會發給之後所有人，所以前提是前端只用不帶 `crossorigin` 的 `<img>` 載入這兩條路徑（不用 `fetch` 讀取）。驗收：同一網址連打兩次，`cf-cache-status` 由 `MISS` 變 `HIT`，且沒有 `set-cookie`；先送一次不帶 `Origin` 的請求讓它進快取，再以前端頁面的 `<img>` 載入同一網址，確認仍能正常顯示 |

## 5. 網域與 cookie

> 2026-12-02 Tian 確認：Demo 與正式都使用自訂網域，前後端放在同一個可註冊網域下。2026-12-03 Tian 提供網域 `tian1224.com`，並決定子網域一律以 `oneshort-` 開頭（主網域不叫 oneshort，用前綴才分得出專案）。程式裡只有 `internal/platform/config/environments.go` 的 `siteDomain` 與各環境的網址欄位寫到網域。

**為什麼**：`*.vercel.app` 與 `*.onrender.com` 都在 Public Suffix List 上，彼此是不同 site，session cookie 會變成第三方 cookie。Safari（以及 iOS 上所有瀏覽器）預設封鎖第三方 cookie：登入後拿不到 session、WebSocket 握手不帶 cookie、Discord OAuth 的 state／PKCE cookie 設不進去。前後端同站後這些都不是問題。

| 環境 | 前端（Vercel） | 後端 | Cookie `SameSite` | `HTTP.AllowedOrigins` |
|---|---|---|---|---|
| Demo | `oneshort-demo.tian1224.com` | `oneshort-demo-api.tian1224.com`（Render 自訂網域） | `Lax` | `https://oneshort-demo.tian1224.com` |
| 正式 | `oneshort.tian1224.com` | `oneshort-api.tian1224.com`（EC2 的反向代理） | `Lax` | `https://oneshort.tian1224.com` |

規則：

- Session cookie **不設 `Domain` 屬性**（host-only），只送回發出它的後端主機，Demo 與正式的 cookie 不會互相混用。
- Demo 與正式同屬一個 site，`SameSite` 擋不住兩者之間的請求；CSRF 防線是 Origin 白名單（[07 §5](07-security.md#5-csrf-與-cors)），每個環境只列自己的前端網域。
- 前端的預覽網域（例如 Vercel preview）不列入白名單。
- 兩個環境的 Discord app `DISCORD_CLIENT_ID`／`DISCORD_CLIENT_SECRET` 由環境變數注入，`Discord.RedirectURL` 寫在各環境設定；Discord 開發者後台的 redirect URI 要分別登記兩個環境的**前端**回呼網址（`https://oneshort-demo.tian1224.com/auth/discord/callback`、`https://oneshort.tian1224.com/auth/discord/callback`）。
- 前端以 `https://<後端網域>/api/v3` 與 `wss://<後端網域>/ws` 連線，`fetch` 帶 `credentials: 'include'`。
- 本機前後端使用同一協定與 `localhost`，不同 port 仍是同站。啟用[本機 TLS](09-operations.md#11-環境變數機密與連線字串) 時，前端與 API 都用 HTTPS，WebSocket 用 WSS。Session cookie 維持 `Secure`、`HttpOnly`、`SameSite=Lax`。

### 5.1 來源 IP

限流與 PIN 節流依來源 IP 計算（[07 §6](07-security.md#6-限流platformratelimit)），每個環境的設定要寫對代理層數（local 為 0），否則所有人會共用同一個 IP（限流互相干擾），或 IP 可以被偽造：

| 環境 | 設定 | 說明 |
|---|---|---|
| Demo（Render） | `HTTP.TrustedProxyHops = 1` | Render 的負載平衡器把真實 IP 加在 `X-Forwarded-For` 最右邊；部署後以實測確認 |
| 正式（EC2） | `HTTP.TrustedProxyHops = 1` | 同機反向代理（或 AWS 負載平衡器）加一層；若前面再加 CDN，層數要跟著改 |

Redis 容器明確以 redis 使用者啟動並移除全部 capabilities，避免啟動時切換身分需要額外權限。
