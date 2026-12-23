---
description: 伺服器與維運指令的設定、監控、健康檢查和關閉順序
covers:
  - internal/platform/config/
  - internal/app/commands.go
  - internal/app/run.go
  - .env.example
---

# 框架 09 — 設定、觀測、部署

## 1. 設定（`internal/platform/config`）

設定分三類（2026-12-02 Tian 確認）。原則：**只有機密、連線字串和不能進公開 repo 的值用環境變數**；其他依環境不同但很少改的值寫在 repo 的環境設定表；不因環境改變的值是程式常數。

- 啟動時依子指令模式載入並驗證所需設定（純資料庫指令如 `migrate`、`seed-catalog` 只驗證 `APP_ENV` 與 `DB_URL`；`seed` 使用 `SeedConfig`/`LoadSeed` 驗證 `APP_ENV`、`DB_URL` 與 `PIN_PEPPER`，不要求 `REDIS_URL`、Discord 憑證或監控 token；伺服器模式 `api`、`worker`、`all` 驗證完整設定，見 [ADR-DRAFT-14](../adr/ADR-DRAFT-14-flat-go-modules.md)）；任何不合法的設定讓程序啟動失敗（不要執行到一半才發現）。
- `APP_ENV`：`local`、`demo`、`production`，同時是監控標籤 `env` 的值（見 [11 §2](11-observability.md#2-統一標籤所有訊號都必須帶)）。不認得的值一律啟動失敗。只有 `local` 註冊開發端點（`/dev/*`）。`oneshort seed`（示範資料）只允許 `local` 與 `demo`（2026-12-02 Tian 確認），`production` 一律拒絕。
- 本機用 `.env.local`（不提交）；`.env.example` 列出下表 §1.1 的所有變數與說明。
- **欄位與變數在第一個讀取它的 roadmap 項目加入** `Config`／`Environment`，不預先加入還用不到的欄位（避免沒有實際值的佔位設定）。目前讀取的環境變數列在下表。

### 1.1 環境變數（機密與連線字串）

| 變數 | 說明 | `local` 可省略 |
|---|---|---|
| `APP_ENV` | 選擇環境設定（§1.2） | 否 |
| `ONESHORT_LOCAL_TLS_CERT_FILE`、`ONESHORT_LOCAL_TLS_KEY_FILE` | 僅供 `local` 使用，分別指定 repo 外的 PEM 伺服器憑證與私鑰檔案路徑 | 是 |
| `REDIS_PASSWORD` | 只用於正式環境的 `deploy/compose.yaml`，設定 Redis 的密碼，`REDIS_URL` 須帶同一個值 | 是 |
| `DB_URL`、`REDIS_URL` | 連線字串（含密碼）。`REDIS_URL` 指向的 Redis 存放登入 session，更換或清空會讓所有人重新登入 | 否 |
| `PIN_PEPPER`、`PARTY_PASSWORD_KEYS`、`DISCORD_CLIENT_ID`、`DISCORD_CLIENT_SECRET` | 見 [07 §7](07-security.md#7-機密與加密)；分別由 1.5、3.2、1.7 加入 | 否 |
| `METRICS_BEARER_TOKEN` | 保護 `/metrics`；`demo`、`production` 沒設時啟動失敗 | 是 |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | HTTPS 基底網址，可含路徑，例如 `https://collector.example/otlp` | 是 |
| `OTEL_EXPORTER_OTLP_HEADERS` | 單一 `Authorization=Basic%20<base64>` 或 `Authorization=Bearer%20<token>` | 是 |

本機啟動 `api`、`worker` 或 `all` 時，兩個 TLS 路徑皆空就使用 HTTP，也可成對設定以直接在 `:8080` 提供 HTTPS。API 的 WebSocket 同步改用 WSS。僅設定一項、讀取失敗、格式錯誤或憑證私鑰不相符均拒絕啟動。憑證在啟動時載入一次，更換後需重啟。維運指令不讀取這兩個變數。`demo` 與 `production` 不接受本機憑證設定，沿用各自的 TLS 終止方式。[本機啟動範例](../../.claude/skills/local/SKILL.md#與前端一起使用-https)

`api`、`worker`、`all` 在所有環境都驗證兩個 OTLP 變數。兩者皆空時停用 OTLP，仍提供 stdout 及 Prometheus。只設一項或格式錯誤時拒絕啟動。`local` 即使設定完整也不外送。維運指令不讀取 OTLP。

基底網址不可含帳密、查詢、片段或 `/v1/traces`、`/v1/logs`、`/v1/metrics` 結尾。伺服器自行附加訊號路徑。Basic 的值為 `使用者:密碼` 的標準 Base64，百分比編碼只解碼一次，保留 `+` 與 `=`。啟動只檢查格式，實際權限需在部署環境確認。設定摘要只記錄 `otlp_enabled`。

啟用 OTLP 時建議留空 `OTEL_RESOURCE_ATTRIBUTES`。SDK 會把這些屬性加到每筆資料。服務會覆寫[既定的五個欄位](11-observability.md#2-統一標籤所有訊號都必須帶)，若設定其他欄位就拒絕啟動，避免把環境中的額外資料送出。

整合測試另外用 `ONESHORT_TEST_POSTGRES_URL`、`ONESHORT_TEST_REDIS_URL`，見 [08 §3](08-testing-and-quality.md)。

### 1.2 環境設定表（依 `APP_ENV`，寫在程式裡）

- 位置：`internal/platform/config/environments.go`，一個以 `APP_ENV` 為 key 的 Go 設定表，編譯時檢查型別，不另加 YAML 等依賴。
- **不能被環境變數覆寫**，要改就改這個檔案並走 PR，repo 裡看到的就是各環境實際在跑的設定。
- **結構裡不得有機密欄位**（機密只走 §1.1）；這個檔案會進公開 repo。
- 新增欄位時三個環境都要給值；測試檢查每個環境的設定都能通過驗證。
- 自訂網域是 `environments.go` 的 `siteDomain`（`tian1224.com`，2026-12-03 Tian 提供）；各環境的子網域見 [10 §5](10-deployment-environments.md#5-網域與-cookie)。
- `Strict-Transport-Security` 不是設定欄位：`APP_ENV` 不是 `local` 就加上（[07 §5.1](07-security.md#51-安全標頭與富文字渲染)）。

| 欄位 | `local` | `demo` | `production` |
|---|---|---|---|
| `DB.MaxConns` | 20 | 8 | 依 Supabase 方案的 pool size 計算（[10 §3.4](10-deployment-environments.md)）；預設 pool size 15 時同 Demo 用 8 |
| `HTTP.AllowedOrigins` | `http://localhost:3000`，啟用本機 TLS 時只允許 `https://localhost:3000` | `https://oneshort-demo.tian1224.com` | `https://oneshort.tian1224.com` |
| `HTTP.TrustedProxyHops` | 0 | 1 | 1 |
| `Discord.RedirectURL`（1.7 加入） | `http://localhost:3000/auth/discord/callback`，啟用本機 TLS 時改用 `https://localhost:3000/auth/discord/callback` | `https://oneshort-demo.tian1224.com/auth/discord/callback` | `https://oneshort.tian1224.com/auth/discord/callback` |
| `Log.Level` | `debug` | `info` | `info` |
| `OTel.LogsOTLP` | false | true（OTLP 啟用時另送日誌） | false（保留 stdout，Alloy 另案接入） |

各環境的網域與代理層數為什麼這樣設，見 [10 §5](10-deployment-environments.md#5-網域與-cookie)。

### 1.3 程式常數

不因環境改變的值，包括**業務與安全參數**，一律是程式常數，不放環境變數也不放環境設定表，避免不同環境行為不一致；需要調整就改程式並走 review。包括：

| 常數 | 值 | 定義位置 |
|---|---|---|
| 訪客／會員 session 視窗、會員絕對上限、延展節流 | 30 分鐘／30 天、90 天、訪客 1 分鐘／會員 10 分鐘 | `internal/identity` |
| 訪客清除等待期 | 已無隊伍資格、參與的隊伍都關閉超過 72 小時，且沒有未滿 24 小時的大廳或隊伍訊息 | `internal/identity`、`internal/messaging` |
| 隊伍閒置提醒、最後提醒、關閉 | 1 小時、再 55 分鐘、再 5 分鐘 | `internal/party` |
| 聊天保留 | 隊伍／大廳 24 小時、公會 7 天、各 100 則 | `internal/messaging` |
| 歷史資料保留 | 排程紀錄 7 天，每日分批清除。已關閉隊伍、配對紀錄與封禁永久保留（C174） | `internal/platform/scheduler` |
| 通知保留 | 建立後 7 天 | `internal/messaging` |
| 限流數值 | 見 [07 §6](07-security.md#6-限流platformratelimit) | `internal/platform/ratelimit` |
| outbox 過期門檻、保留期 | 2 分鐘、3 天 | `internal/platform/outbox` |
| 交易逾時 | 5 秒；`oneshort seed` 為 60 秒 | `internal/platform/db`、`internal/app/commands.go` |
| 請求本文上限 | 1 MiB（`MaxBodyBytes`） | `internal/app/http.go` |
| HTTP 監聽位址 | `:8080` | `internal/platform/config` |
| 遊戲時區（所有「每日／每週」計算） | `Asia/Taipei` | `internal/kernel/gamecalendar` |
| Session cookie `SameSite` | `Lax`（各環境前後端同站，見 [10 §5](10-deployment-environments.md#5-網域與-cookie)） | `internal/platform/httpx`（`SetSessionCookie`） |

## 2. 日誌（slog JSON）

- 根 logger 一律帶 `env`（`APP_ENV`）與 `service="backend"` 欄位。
- 啟用追蹤後，帶有追蹤的請求日誌在 stdout 補上 `trace_id` 與 `span_id`。Demo 外送欄位另受 [11 §2](11-observability.md#2-統一標籤所有訊號都必須帶) 限制。

- 每個 request 一筆 access log：`request_id`、`method`、`route`（路由樣板，不是實際路徑）、`status`、`duration_ms`、`account_id`（有的話）。
- 錯誤日誌：`request_id`、`code`、`error`（完整 cause 鏈）。
- 工作日誌：`job`、`scheduled_for`、`duration_ms`、`processed`、`failed`。
- 層級：`error` = 需要人處理；`warn` = 退化但可自行恢復（Redis 斷線、限流退回記憶體）；`info` = 生命週期與工作摘要；`debug` 預設關閉。
- 不記錄的內容見 [07 §8](07-security.md#8-日誌與個資)。

## 3. 指標（Prometheus，`/metrics`）

| 指標 | 說明 |
|---|---|
| `http_requests_total{route,method,status}`、`http_request_duration_seconds`（不含 `GET /ws`） | API |
| `db_pool_*` | 連線池使用率 |
| `tx_retries_total{reason}` | 40001／40P01 重試 |
| `outbox_unpublished`、`outbox_oldest_unpublished_seconds`、`outbox_failed_total` | 即時管線健康度（**主要告警**） |
| `ws_connections`、`ws_closed_total{code}`、`ws_send_buffer_full_total`、`realtime_direct_publish_failed_total` | gateway 與直接發布 |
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
| `/readyz` | 可接流量 | PostgreSQL ping、migration 版本等於程式預期；**不檢查 Redis** |

Redis 中斷時，需要登入的功能、公開寫入與登入回 503，公開讀取以未登入身分顯示，恢復後不必重新登入。`/readyz` 仍回 200，讓公開讀取繼續服務，也避免所有執行個體同時被移出流量。訪客過期排程跳過該輪，推播暫停，在線查詢降級回傳 0。若 Redis 資料遺失，會員須重新登入，訪客視為過期，建立滿 30 分鐘後由下一輪排程釋放席位。尚未彙整的每日在線峰值也可能偏低或缺日。已存入 PostgreSQL 的快照不受影響。

直接部署內嵌 migration 版本與資料庫不同的執行檔，會使 `/readyz` 回 503。保留新表、只回退功能時，依 [§6.1](#61-回滾) 建置相容版本。

worker 的健康檢查：`/livez` 加上「是否為 leader」資訊（不影響存活判定）。

## 5. 關機

1. 收到 SIGTERM → `/readyz` 立即回 503。
2. api：接著**並行**執行兩件事，共用同一個 15 秒期限，兩者都結束（或期限到）才往下：HTTP 伺服器停止接受新連線並等待進行中的請求；WebSocket 對所有連線送 close 1001 並等待清理。WebSocket 是被接管的連線，`http.Server.Shutdown` 不會等它，所以兩者並行而不是循序相加。
3. worker：取消工作 context；目前處理中的那一筆完成後退出；釋放 advisory lock。
4. 關閉 DB 與 Redis 連線。
5. 同時送出剩餘追蹤和日誌，共用獨立的 5 秒期限，逾時不再等待。

部署平台的終止寬限期必須 ≥ 30 秒。

## 6. 部署

- 只有一份正式部署描述：`deploy/compose.yaml`（現階段規模）。CI 部署的就是這份；不得另外維護互相矛盾的 k8s／Render 描述。需要換平台時寫 ADR 並取代，不並存。
- 各環境跑在哪個平台（Demo：Vercel + Render 免費方案 + Supabase 免費專案；正式：Vercel + AWS EC2 + Supabase）見 [10 部署環境規劃](10-deployment-environments.md)。Demo 的 Render 設定只描述 Demo，不是正式部署描述。
- Image：多階段建置，最終 image 只有 `oneshort` 一個執行檔，`ENTRYPOINT ["/app/oneshort"]`，以參數決定子指令（`api`、`worker`、`all`）。
- 升級須知（精簡排程與訪客 30 分鐘期限，C4、C113、C174）：升級前先確認公會幹部知道每週四不再自動配對。新版第一次延展既有訪客 session 時就改用 30 分鐘期限，尚未延展的 session 仍沿用原本的到期時間，最長 24 小時。滾動更新期間，舊版 `api` 仍會把期限延長為 24 小時，舊版 `worker` 也仍會執行已移除的清理與配對，所有執行個體都更新後才完全生效。`20261223020000_drop_history_retention_indexes.sql` 以 `DROP INDEX CONCURRENTLY` 移除四個索引，舊版缺少這些索引仍能運作，只是清理較慢。**回滾風險**：舊版 `worker` 啟動後會補跑 `party.closed-retention`、`guild.match-run-retention` 與 `identity.ban-retention`，刪除所有超過 7 天的隊伍、配對紀錄與封禁，無法還原。
- 升級須知（session 改存 Redis，C183）：`20261223063000_sessions_moved_to_redis.sql` 會刪除 `identity.sessions`，舊版程式讀不到就無法處理登入。先停止所有舊版執行個體，再執行 `migrate up` 並啟動新版，不可滾動更新。所有人都須重新登入，訪客會失去身分，建立滿 30 分鐘的約 5 分鐘內釋放席位，剛建立的最久約 35 分鐘，選在離峰時段並事先公告。更新前在 `.env.production` 加入 `REDIS_PASSWORD`（`openssl rand -hex 32`），`REDIS_URL` 改為 `redis://:<REDIS_PASSWORD>@redis:6379/0`，再以新的 `deploy/compose.yaml` 重建 Redis（`noeviction`、AOF、密碼與 `redis-data` volume）。
- 發版流程：CI 全綠 → 建 image → `oneshort migrate up` → `oneshort seed-catalog` → 滾動更新 `worker` → 滾動更新 `api`。
- 注意：`20261220130000_history_retention_indexes.sql` 以 `CREATE INDEX CONCURRENTLY` 建索引。`oneshort migrate` 的連線池不設 `statement_timeout`（`db.OpenMigration`），不會因語句時間逾時，但等鎖超過 1 分鐘（`lock_timeout`）會失敗，避免 `migrate up` 排在長交易後面無限期等待而讓發版卡住，逾時後重跑即可；上線前仍在 Demo 量測 `migrate up` 的耗時。Up 會先刪除再重建索引，中途失敗留下的無效索引會被清掉；等鎖逾時等短暫失敗重跑即可。
- 版本號：Conventional Commits + semantic-release。
- 資料庫備份：每日全量 + WAL 歸檔；每季做一次還原演練並記錄。

### 6.1 回滾

正式環境的 EC2 以單一 `app` 執行 API 和 worker。替換容器時 API 會短暫中斷，WebSocket 會斷線。

1. 記下目前和目標映像的標籤，用目前版本的 `oneshort migrate status` 核對資料庫版本。
2. 確認目標程式能讀寫現有資料，包含已更新的參照資料。若目標版本仍含已移除的清理排程，先依 [§6 的升級須知](#6-部署) 評估資料會被刪除的影響。即使資料庫版本相同，也不可直接切回無法讀取現有紀錄的舊版。

**平台封禁、回報隱藏與公開 ICON（C175–C177）**　先套用三項 migration，再更新所有提供讀取的執行個體。待舊版退出後才啟用新寫入，避免舊版忽略平台封禁、列出已隱藏的回報或繼續讀取舊網址。前端切換時移除網址欄位與預覽請求，既有網址不會轉存為圖檔。若前端或 CDN 仍留有舊圖，先清除對應快取或等快取到期。

**移除管理功能（C182）**　`20261222151221_remove_admin.sql` 直接刪除 `accounts.is_admin`，舊版程式讀不到這個欄位就無法登入，因此要先停止所有舊版執行個體，再執行 `migrate up` 並啟動新版。執行前先在 Telegram 停止 webhook 投遞，並從環境設定移除 `TELEGRAM_*`。

- 系統帳號仍被回報的隱藏紀錄引用，或已有登入方式、角色等資料時，升版會中止並保留全部資料，須先人工處理這些紀錄。
- 系統帳號發布的公告與跑馬燈保留內容，作者改為空值。內容未修改過的示範公告會刪除。
- 降版只重建欄位、資料表與系統帳號，無法還原原本的管理員名單、更新編號、作者與已刪除的示範公告。

**session 改存 Redis（C183）**　先停止所有新版執行個體，再以新版映像執行 `migrate down` 退回 `20261223020000`，重建空的 `identity.sessions`，然後啟動舊版。Redis 內的 session 不搬回資料庫，所有人須重新登入。舊版只寫入封禁時不會立即登出，獨立後台也要停用刪除 Redis key 的步驟。Redis 設定可維持新版，不必改回。

只要仍有平台帳號封禁紀錄、隱藏回報或其操作紀錄、角色或公會圖檔，對應的降版步驟就會拒絕執行。此時須保留新版資料表與相容的讀取、授權邏輯，不可為降版而刪除紀錄。逐版回退前先檢查所有目標版本的條件，避免只退到中途。

| 資料庫狀態 | 選擇回滾版本 |
|---|---|
| 版本與目標映像內嵌的 migration 相同，資料也相容 | 可直接使用目標映像。 |
| 資料庫已套用較新的 migration | 優先保留資料庫，以回退功能後的程式碼和目前已套用的 migration 建置新映像。先在隔離環境驗證讀寫相容性與 `/readyz`，再使用此映像。 |

**需要降版資料庫時**，先停止所有寫入，包含 `app` 內的排程工作。確認備份可還原，且逐一檢查待撤銷的 `Down` 不會造成資料遺失，才可用包含這些 migration 的新版映像執行 `oneshort migrate down`。每次只退一版，隨即用 `oneshort migrate status` 核對。到達目標版本即停止。若執行失敗、版本與預期不符或無法確認相容性，保持停寫並查明原因。

確認 Redis 正常、資料庫與所選映像相容後，在專案根目錄將環境變數 `ONESHORT_IMAGE` 設為所選映像，僅替換 `app`，避免重新執行 `migrate` 和 `seed-catalog`。

```bash
docker compose -f deploy/compose.yaml --env-file deploy/.env.production up -d --no-deps app
```

核對執行中的映像、確認 `/readyz` 回 200，並驗證登入、建隊與 WebSocket 重連。恢復流量後，依 [監控與告警](11-observability.md) 檢查 5xx 比例與 outbox 積壓是否恢復正常。

### 6.2 獨立後台封禁後讓帳號登出

先在 PostgreSQL 提交封禁，封禁 Discord ID 時須先取得身分鎖（見下方完整約定），再對 Redis 執行下列兩個指令。第一個失敗時要重試，成功後該帳號的所有請求立即失效。第二個讓 WebSocket 立刻斷線。封禁 Discord ID 時，在提交後查出目前綁定的帳號再執行。

```text
DEL identity:account-sessions:<帳號ID>
PUBLISH rt:control {"type":"account.sessions_revoked","account_id":"<帳號ID>"}
```

Redis 只在 compose 內部網路開放，並需要 `REDIS_PASSWORD`。獨立後台上線時須另外規劃連線方式與權限，不可直接對外開放。Redis 當機重啟後最多約遺失最後 1 秒的變更，若剛好在封禁後當機，須再執行一次。完整約定見 [ADR-DRAFT-48](../adr/ADR-DRAFT-48-redis-sessions.md#獨立後台讓帳號立刻登出)。

### 6.3 Redis 記憶體接近上限

每筆登入約占 1.4 至 2.6 KB，會員閒置 30 天後才回收。用完時新登入、註冊、升級與建立訪客都回 503，既有登入不受影響。

1. 以 `redis-cli INFO memory` 確認用量，再以 `redis-cli --bigkeys` 找出 session 最多的帳號。
2. 使用量正常成長時，調高 `deploy/compose.yaml` 的 `--maxmemory`，依 [§6.1](#61-回滾) 設定目前映像的 `ONESHORT_IMAGE` 後重建 Redis 容器，登入會保留。只執行 `restart` 不會套用新設定，完成後以 `INFO memory` 核對 `maxmemory`。
3. 單一帳號異常大量登入時，先依 [§6.2](#62-獨立後台封禁後讓帳號登出) 封禁並登出，再執行下列第二個指令釋放空間。它逐筆比對 session 所屬的帳號，回傳刪除筆數。只刪除帳號的索引不會立刻釋放空間。

```bash
docker compose -f deploy/compose.yaml --env-file deploy/.env.production up -d --no-deps redis
docker exec <Redis 容器名稱> redis-cli EVAL "local c, n = '0', 0 repeat local r = redis.call('SCAN', c, 'MATCH', 'identity:session:*', 'COUNT', 1000) c = r[1] for _, k in ipairs(r[2]) do if redis.call('HGET', k, 'account') == ARGV[1] then redis.call('UNLINK', k) n = n + 1 end end until c == '0' return n" 0 <帳號ID>
```
