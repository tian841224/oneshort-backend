# 08 — 刻意行為變更、資料搬遷與切換

## 1. 刻意行為變更清單

**這是唯一可以偏離舊規格的依據。** 實作時遇到與各 design 文件「附錄：業務規則」不同的業務行為，必須能在這張表找到；找不到就照附錄做。只有使用者看得到的業務行為差異需要列入；舊系統的程式設計（資料結構、快取、鎖、補償、流程）本來就不沿用，不需列入。新增項目需要使用者同意並同步更新 ADR。

| # | 領域 | 舊行為 | 新行為 | 前端影響 |
|---|---|---|---|---|
| C1 | API | `/api/v2`，一般／quick／guest 三組路由 | `/api/v3`，一組資源導向端點（見 [07](07-api-surface.md)） | API 層整套換成產生的 client |
| C2 | 錯誤格式 | `{error, code}` 各模組不一 | RFC 9457 problem+json，固定 `code` | 錯誤處理改讀 `code` |
| C3 | 訪客 | Redis 身分、不建帳號 | 拋棄式訪客帳號，`POST /guest-sessions` 建立 | 需要身分時先建立訪客 |
| C4 | 訪客 session | 固定 24 小時、不續期 | 滑動 24 小時，HTTP 與 WebSocket 心跳都算活動 | 無 |
| C5 | 訪客過期 | 留在隊伍直到被踢或關團 | 自動移出；是隊長則關閉隊伍 | 顯示新的 leave／close 原因 |
| C6 | 關閉原因 | `MISSING_CREATOR` 等 | 統一 `LEADER_EXPIRED` 等新列舉（見 [03 §3](03-party.md#3-聚合與狀態機)） | 原因文字對照表更新 |
| C7 | 訪客認領 | `POST /parties/guest-claim` 逐隊盡力處理 | 登入時自動升級或合併，單一交易，結果附在登入回應 | 移除認領呼叫，改讀 `guest_merge` |
| C8 | 會員 session | JWT + refresh token | 不透明 token；滑動 30 天、絕對上限 90 天 | 無 refresh 流程；401 就導向登入 |
| C9 | 通知偏好 | 儲存但從未生效 | 寫通知時套用，對照表見 [design/05 §3](05-realtime-notification-chat.md#3-通知) | 無 |
| C10 | 純文字欄位 | 寫入時 HTML entity 跳脫後儲存，回應也是跳脫後的字串 | 原樣儲存與回應；前端以文字方式渲染 | **必須移除前端的解碼邏輯** |
| C11 | WebSocket 格式 | `{type, room_id, payload, timestamp}` | `{id, room, type, data, ts}`；房間改名（`account:`、`parties:public`、`lobby`、`broadcast`） | 即時層改寫 |
| C12 | 聊天發送 | WS 或 HTTP 皆可 | **只用 WebSocket `chat.send`**，移除 HTTP 發送端點；必帶 `client_msg_id`（重送去重）、以 `ref` 對應 ack／error | 發送改走 WS；斷線時停用輸入或暫存，重連後以同一 `client_msg_id` 重送 |
| C13 | 緩衝滿 | 靜默丟訊息 | 關閉連線（4429），客戶端重連重抓 | 重連邏輯 |
| C14 | 公會配對歷史路徑 | `/me/match-history`（實際是全公會） | `/match-runs?status=GENERATED` | 改路徑 |
| C15 | 每週配對 | 沒有補跑 | 本週期未執行且仍在週期開始前，啟動時補跑 | 無 |
| C16 | 每日統計時區 | 程序本地時區 | 遊戲時區 `Asia/Taipei`（程式常數） | 無 |
| C17 | 列表一致性 | 版本化快取，最多數十秒舊資料 | 寫入後立即可見 | 無 |
| C18 | 冪等鍵 | Redis 盡力而為，故障時放行 | PostgreSQL，同交易保證最多執行一次 | 無 |
| C19 | 大廳聊天訪客 | 以 guest cookie 的匿名 profile 發言 | 必須先建立訪客 session | 發言前先建立訪客 |
| C20 | 隊伍 kick 參數 | 以 slot ID 踢人 | 以 member ID 踢人 | 改參數 |
| C21 | 訪客通知 | 只即時推送 | 也寫入通知表，隨訪客帳號清除 | 訪客也可顯示通知列表 |
| C22 | 公會配對草案版本 | `draft_revision` = `updated_at` 的 RFC3339 字串 | 整數 `revision` | 確認草案改送整數 |
| C23 | 每日統計 | 錯過就沒有 | 當日內可補跑 | 無 |
| C24 | 訪客合併衝突 | 保留 guest cookie 讓使用者重試 | 活動衝突的隊伍移出訪客成員並回報；目標帳號沒有角色時收養訪客角色 | 顯示 `guest_merge` 結果 |
| C25 | session 變更標頭 | `X-Oneshort-Guest-Session: changed` | `X-Oneshort-Session: changed`，只在 token 換發或清除時送 | 改標頭名稱 |
| C26 | （已撤銷）公會聊天內容 | HTML 白名單清洗 | 不變：維持 HTML 白名單清洗（欄位改名為 `body_html`，屬 C1 的 API 改版） | 無 |
| C27 | 全部已讀 | `PATCH /notifications/read-all` | `PATCH /me/notifications` `{read: true}` | 改呼叫 |
| C28 | 接受申請的並發 | 舊系統逐筆處理 | 受影響隊伍集合在鎖定後變大時回 409 `PARTY_CONCURRENT_CHANGE` | 409 時重試 |
| C29 | 公會偏好儲存 | 每使用者一列 JSON | 每角色一列 | 無（API 形狀不變） |
| C30 | 通知保留期限 | 永久保留，直到使用者刪除 | 建立後 7 天自動刪除（不論已讀與否） | 通知列表只會看到 7 天內的通知 |
| C31 | 匿名 WebSocket 連線數 | 沒有限制（只限制已登入帳號） | 同一 IP 最多 50 條沒有 session 的連線（限流類別 `ws_anonymous`，已確認） | 超過時 upgrade 回 429 |
| C32 | Discord 以角色代碼自動綁定 | Discord 回傳資料的角色代碼命中快速登入帳號時自動綁定（實際上 Discord 不回傳代碼，從未執行） | 不做；先用 PIN 登入再綁定 | 無 |
| C33 | 公會聊天長度 | 清洗後 HTML 全長 10000 字（標籤也算） | 可見文字 10000 字，HTML 全長 20000 字 | 字數提示改算可見文字 |
| C34 | 隊伍房間與聊天 | 單一 `party:{id}` 房（狀態＋聊天），只有成員能訂閱；快速隊伍聊天另外鏡射到成員個人房 | 狀態房 `party:{id}` 開放給成員、管理者、快速隊伍 visitor；聊天另開 `party:{id}:chat` 只給成員；不鏡射 | visitor 可訂閱狀態房；聊天改訂 `party:{id}:chat`，成員期間持續訂閱以做房外提示 |
| C35 | `recruit_until` | 存著並隨活動延長，但沒有任何作用 | 移除欄位 | 不再送、不再顯示 |
| C36 | 閒置計時與聊天 | 聊天不算活動 | 隊伍聊天也算活動（由閒置掃描讀聊天時間，發聊天不寫隊伍資料） | 無 |
| C37 | 活動排他範圍 | 一般隊伍「加入當下已開始」才佔用（含已開始的預約隊伍）；快速隊伍可同時加入多個；接受任何申請時取消「已開始 24 小時內」隊伍的待審申請 | 只有即時隊伍佔用，一般與快速都算；預約隊伍完全不受限制；只有被接受進即時隊伍時，才取消其他即時隊伍的待審申請 | 加入第二個即時隊伍時回 409 `PARTY_ACTIVITY_CONFLICT` |
| C38 | 被踢上限 | 被踢後可無限次再申請、再進房、再加入 | 所有種類的隊伍：同一帳號在同一隊被踢滿 3 次後不能再申請、加入；快速隊伍也不能再進房 | 顯示 403 `PARTY_KICK_LIMIT_REACHED` |
| C39 | 帳號合併的公會會員資格 | 不搬；留在無法登入的來源帳號上，等於失去公會身分 | 搬到目標帳號，同公會保留較高職務 | 無 |
| C40 | 離會時的公會隊伍 | 只從招募中（未滿）的公會隊伍移出，滿員的不動 | 從所有未關閉的公會隊伍移出 | 無 |
| C41 | 配對生成隊伍的狀態 | 一律 `RECRUITING`，即使滿員 | 照一般規則，滿員即 `ACTIVE` | 無 |
| C42 | 在線人數推播 | 每次連線增減都立即廣播 | 每 10 秒廣播一次，數字沒變不送 | 人數最多延遲 10 秒 |
| C43 | OCR 截圖辨識 | `POST /ocr/parse-screenshot`（一律回 503）、`POST /ocr/presign` | **移除**整個功能，不實作 `ocr` 模組與物件儲存 | 移除相關畫面 |
| C44 | 地圖地區名稱 | 「時間漩渦」的地區是錯字「路德ers湖」 | 改為「路德斯湖」，代碼 07001 不變 | 地區篩選中不再出現錯字地區 |
| C45 | 公會加入申請審核結果 | 只即時推送，不留存 | 留存為申請人的個人通知，受 `application_status` 偏好控制（已確認 Q25） | 通知列表要能顯示這個類型，點擊導向公會頁面 |
| C46 | 訪客的活動排他期限 | 訪客的佔用 2 小時後自動失效，可能同時掛在兩支即時隊伍 | 不設期限，與登入玩家相同：佔用到離隊、被踢、隊伍關閉或訪客過期（已確認 Q24） | 無 |
| C47 | Telegram 問題回報的聯絡方式 | 回覆中部分遮蔽 | 完整顯示（只在管理員白名單群組；已確認 Q26） | 無 |
| C48 | PIN 錯誤節流 | 同一帳號 15 分鐘內連錯 5 次就鎖住該帳號（任何人都能鎖別人；換 IP 噴灑不會觸發） | 依「來源 IP × 帳號」「來源 IP」「全站失敗次數」三層節流，只擋可疑來源、不鎖本人；全站失敗激增時門檻減半並告警（2026-12-02 Tian 確認，規則見 [02 §4.2](02-identity-and-session.md#pin-錯誤節流刻意變更-c482026-12-02-tian-確認)） | 429 時顯示「嘗試次數過多」並依 `Retry-After` 提示 |
| C49 | 大廳訪客訊息的顯示資料 | 訪客訊息保留發送當下的暱稱、職業、等級 | 與其他聊天相同，顯示角色**最新**資料（讀取時 JOIN）；訪客合併成會員後，舊訊息顯示會員角色的名稱（2026-12-02 Tian 確認） | 無（`chat.message_created` 事件仍帶發送當下的顯示名稱，供即時顯示） |
| C50 | 大廳訪客的職業與等級 | 大廳訪客發言時職業、等級可不填，沒有等級就顯示通用「遊客」 | 大廳訪客也要先建立訪客 session（C19），建立時暱稱、職業、等級都必填，不再有「遊客」顯示（2026-12-04 Tian 確認） | 建立訪客的表單三個欄位都必填 |

## 2. 資料搬遷

新系統是新 schema。用一次性子指令 `oneshort import-legacy --source=<舊 DB URL>` 從**唯讀**的舊 PostgreSQL 匯入。

- **UUID 原樣沿用**：帳號、角色、公會、隊伍、申請、公告等有 UUID 主鍵的資料，新表使用舊的 UUID（不重新產生），讓前端書籤、通知內的連結、Discord／Telegram 訊息中的連結在切換後仍然有效。只附加的流水號紀錄（聊天、outbox）不搬。
- 匯入可重跑：每張表以主鍵 `ON CONFLICT DO NOTHING`，中斷後重跑不會重複。

| 舊 | 新 | 備註 |
|---|---|---|
| `actors` | `identity.accounts(kind=MEMBER)` | 新系統改採 HMAC-SHA256 + bcrypt（不沿用舊系統雜湊格式，2026-12-06 Tian 確認；搬遷前需再確認舊帳號處理方式） |
| `actor_auth_links` | `identity.auth_identities` | |
| `characters` | `identity.characters` | `is_active=false` → `deleted_at` |
| `admin_banlist` | `identity.bans(provider=DISCORD)` | |
| `guilds`、`guild_members`、`guild_join_requests`、`guild_announcements`、`guild_boss_configs`、`guild_weekly_participations`、`guild_match_runs` | `guild.*` | 偏好由「每使用者 JSON」拆成每角色一列；`updated_at` 草案版本 → `revision=1` |
| `parties`、`party_slots`、`party_applications`（SQL 的預約／公會隊伍） | `party.*` | 搬未關閉、72 小時內關閉，以及被 30 天內參與歷史引用的隊伍；`target_name` 內的參照 ID 拆到 `target_raid_id`／`target_map_id` |
| `party_participation_history` | `party.party_members`（已結束的歷史列） | 只搬 30 天內。歷史引用的隊伍若不在舊 `parties` 表（Redis 即時隊伍），以歷史中的顯示資料建立一筆 `status=CLOSED`、`close_reason=EXPIRED` 的最小隊伍列；歷史列沒有對應席位時 `slot_id` 為 NULL |
| `notifications`、`actor_notification_preferences` | `messaging.*` | 通知只搬建立 7 天內的（C30） |
| `admin_announcements`、`admin_notices`、`bug_reports` | `moderation.*` | |
| `guide_templates`、`party_guide_states` | `guide.*` | 只搬有對應隊伍的狀態 |
| `daily_stats` | `stats.daily_stats` | |
| `maps`、`raid_boss_options`、`job_classes` | `catalog.*` | **不匯入**：參照資料一律由 `seed-catalog` 從 `db/catalog/*.json` 寫入，匯入前要先跑過。舊資料中的地圖、目標、職業參照要對應到新的 `maps.id`／`raid_targets.id`／`job_classes.id`（職業改用遊戲職業代碼，舊 id 不同）；對照表與編號規則見 [docs/catalog/](../catalog/README.md)。指到已移除項目的舊資料如何處理，做搬遷工具前要先跟 Tian 確認 |
| 隊伍密碼 ciphertext | `party.parties.password_ciphertext` | 相同金鑰時原樣搬；否則解密後用新 keyring 重新加密 |
| 所有純文字欄位 | 同名欄位 | **反跳脫**（HTML entity → 原文） |

**不搬**：Redis 內的一切（即時／快速／訪客隊伍、session、訪客身分、聊天、限流、去重）、outbox、projection receipts、`activity_presence_locks`、`worker_execution_logs`。

## 3. 切換計畫

1. **準備**：新系統以匯入資料跑完整回歸；前端新版接 `/api/v3`。演練環境用**尚未開放的正式環境**（EC2 + 正式的 Supabase 專案），演練完清空資料再正式匯入；不得把真實使用者資料放進公開的 Demo 環境。
2. **公告**：切換前 24 小時以跑馬燈與系統公告通知，切換後所有人需重新登入。
3. **凍結**（切換前 2 小時）：舊系統停止建立即時／快速隊伍（以設定或維護公告）；既有即時隊伍最長閒置 2 小時會自然關閉。
4. **切換**：舊系統設為唯讀 → 執行 `import-legacy` → 驗證筆數與抽樣 → 前端與 API 同時切到新版 → 開放。切到新版時一併更新：Discord 開發者後台的 redirect URI（新的後端網域與 `/api/v3/auth/discord/callback`）、Telegram 的 webhook URL（`setWebhook` 指到 `/api/v3/webhooks/telegram` 並設定 secret token）、DNS（[framework/10 §5](../framework/10-deployment-environments.md#5-網域與-cookie)）。
5. **驗收**：登入、建隊、申請、審核、聊天、公會配對、管理後台的 smoke test。
6. **回滾條件**：切換後 1 小時內出現無法修復的阻斷問題 → 前端切回舊版，舊系統解除唯讀。新系統在這段期間的寫入不搬回（事先公告）。
7. 舊 DB 保留唯讀至少 30 天。
