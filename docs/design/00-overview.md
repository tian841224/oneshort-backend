# 00 — 設計總覽：系統目標與架構原則

狀態：設計定稿（2026-12-01）｜適用：`oneshort-backend`

## 1. 系統概述

OneShort 是遊戲組隊平台。本 repo 提供模組化單體後端，使用 Go、Gin、PostgreSQL 與 Redis；業務資料由 PostgreSQL 持有，Redis 用於即時訊息、限流與在線狀態。各模組的業務規則、API 與事件契約分別記錄於本目錄的設計文件。

## 2. 目標與非目標

**目標**

- 使用者可見功能依各模組設計文件與 [08 已確認決策](08-confirmed-decisions.md) 定義。
- 每一個寫入操作都是單一 PostgreSQL 交易，沒有跨儲存補償。
- 新人或 AI agent 只看文件就能寫出風格一致的程式碼。
- 以「同時在線數百到數千人」的規模設計，保留水平擴充路徑。

**非目標**

- 不在本階段實作未列入 roadmap 的功能，例如封鎖清單（blocklist）與 ready-check。
- 攻略（guide）已於 2026-12-14 移至 [roadmap 後續規劃](../roadmap.md#後續規劃不在目前開發計畫內)，不在目前開發與上線計畫內。
- 不在第一版導入讀取副本、分散式快取、訊息佇列中介軟體。

## 3. 設計原則

1. **單一真實來源**：所有業務狀態存在 PostgreSQL。Redis 只做 pub/sub、限流、在線狀態，清空不會影響業務資料和已保存的快照，但[尚未彙整的在線峰值](../adr/ADR-DRAFT-31-daily-online-peak.md)可能偏低或缺日。
2. **一個指令 = 一個交易**：業務變更、通知、outbox 在同一個交易提交。交易內禁止任何外部 I/O。
3. **種類是規則，不是路由**：一種隊伍聚合，屬性組合推導出規則（`PartyPolicy`）。
4. **訪客是拋棄式帳號**：受限的帳號種類，要操作時才建立，過期自動清除。
5. **讀時 join，不複製**：角色顯示資料一律即時查詢。
6. **模組擁有自己的資料**：每個模組一個 PostgreSQL schema；跨模組只能呼叫公開介面或讀取對方公開的 `_v` view。
7. **Go 程式碼為唯一來源**：HTTP 層用 Gin 手寫（[ADR-DRAFT-12](../adr/ADR-DRAFT-12-gin-handwritten-http.md)），開發期不維護手寫 YAML 契約檔，接前端時再由 Go 程式碼（`Routes()`、struct、`internal/events`）自動匯出規格或 TypeScript 型別（[ADR-DRAFT-13](../adr/ADR-DRAFT-13-code-first-contract-export.md)）。
8. **先簡單、量測後再加**：快取、副本、拆服務都要有量測證據。

## 4. 決策摘要

| # | 決策 | 詳見 |
|---|---|---|
| D1 | 所有隊伍（含即時、快速、訪客參與）資料統一存 PostgreSQL | [ADR-01](../adr/ADR-DRAFT-01-postgresql-single-source-of-truth.md)、[03-party](03-party.md) |
| D2 | 訪客 = 拋棄式訪客帳號（`kind=GUEST`），操作時才建立 | [ADR-02](../adr/ADR-DRAFT-02-disposable-guest-accounts.md)、[02-identity](02-identity-and-session.md) |
| D3 | 訪客 session 滑動 24 小時；HTTP 與 WebSocket 心跳都算活動 | [ADR-03](../adr/ADR-DRAFT-03-sliding-server-side-sessions.md) |
| D4 | 訪客登出、到期或登入既有會員時離隊，取消所有訪客申請。隊長交給席位最前的其他玩家，無人接任才關團 | [ADR-23](../adr/ADR-DRAFT-23-guest-lifecycle.md) |
| D5 | 訪客升級成會員時，訪客角色直接成為主角色 | [ADR-02](../adr/ADR-DRAFT-02-disposable-guest-accounts.md) |
| D6 | 會員 session 滑動 30 天、絕對上限 90 天；不透明 token、伺服器端儲存 | [ADR-03](../adr/ADR-DRAFT-03-sliding-server-side-sessions.md) |
| D7 | 模組化單體，單一 binary 兩種角色（`api`／`worker`） | [ADR-04](../adr/ADR-DRAFT-04-modular-monolith-single-binary.md) |
| D8 | 即時管線：outbox → 單一派送者 → Redis Pub/Sub → gateway；通知在指令交易內同步寫入 | [ADR-05](../adr/ADR-DRAFT-05-simplified-realtime-pipeline.md) |
| D9 | OpenAPI 契約優先、problem+json 錯誤格式 | [ADR-06](../adr/ADR-DRAFT-06-contract-first-openapi.md) |
| D10 | 不複製角色資料；純文字原樣儲存、輸出時由前端跳脫 | [ADR-07](../adr/ADR-DRAFT-07-read-time-join-and-raw-text.md) |
| D11 | 聊天只以 WebSocket 發送（不做 HTTP 備援）；聊天事件 commit 後直接發布（聊天快速通道，不經 outbox）；歷史以 HTTP 讀取 | [ADR-05](../adr/ADR-DRAFT-05-simplified-realtime-pipeline.md)、[05 §4](05-realtime-notification-chat.md#4-聊天) |
| D12 | 通知（會員與訪客）全部存 PostgreSQL，與業務變更同一交易寫入；每則通知建立後保留 7 天 | [ADR-05](../adr/ADR-DRAFT-05-simplified-realtime-pipeline.md)、[05 §3](05-realtime-notification-chat.md#3-通知) |
| D13 | 訪客註冊新會員時原地升級，登入既有會員時只保留會員自己的資料。登入回應以 `guest_ended` 提示一次 | [02 §5.3](02-identity-and-session.md#53-訪客登入既有帳號)、[08 C84–C86](08-confirmed-decisions.md#1-已確認決策) |
| D14 | 公會聊天保留 HTML（白名單清洗，欄位 `body_html`）；隊伍與大廳聊天是純文字 | [ADR-07](../adr/ADR-DRAFT-07-read-time-join-and-raw-text.md)、[05 §4](05-realtime-notification-chat.md#4-聊天) |
| D15 | 已登入會員再登入 = 切換帳號；代碼登入的目前角色 = 代碼的角色，主角色不變。不做 Discord 以角色代碼自動綁定 | [02 §4.2–§5.3](02-identity-and-session.md#42-快速登入post-apiv3authquick-login角色代碼--pin) |
| D16 | 通知偏好生效（對照表）；公會聊天以可見文字計 10000 字；資格消失時依範圍撤銷房間訂閱；隊伍聊天另開 `party:{id}:chat` 只給成員，狀態房開放給 visitor，不做聊天鏡射 | [05 §2.2–§4](05-realtime-notification-chat.md#3-通知) |
| D17 | 隊伍：聊天也算閒置活動（掃描時讀聊天時間，不加寫入）；移除 `recruit_until`，`active_until` 只做列表篩選；只有即時隊伍（一般與快速）互相排他，預約隊伍不受限；整包編輯不能加入新的人；快速隊伍同一帳號被踢 3 次後不能再進 | [03 §1.1、§3、§4](03-party.md#3-聚合與狀態機) |
| D18 | 被踢 3 次上限適用所有隊伍；離會從所有未關閉的公會隊伍移出；配對生成隊伍滿員即 ACTIVE；帳號合併時公會會員資格搬到目標帳號；在線人數每 10 秒推播；不提供 OCR；地圖錯字已修正；匿名 WebSocket 同 IP 50 條 | [08 C38–C44](08-confirmed-decisions.md#1-已確認決策) |
| D19 | 預約隊伍可改成「現在」開始，即時改預約仍不行（Q23）；公會加入申請審核結果留存為個人通知（Q25）；訪客佔用不設 2 小時期限（Q24）；Telegram 只在管理員本人的私訊中完整顯示聯絡方式（Q26、C134） | [03 §3](03-party.md#3-聚合與狀態機)、[08 C45–C47](08-confirmed-decisions.md#1-已確認決策) |
| D20 | 2026-12-02 設計審查後的決定：Demo 與正式都用自訂網域、前後端同站（`SameSite=Lax`）；PIN 錯誤依來源 IP 與全站失敗次數節流、不鎖本人（C48）；密碼隊伍驗證成功後給 24 小時檢視授權；大廳訪客訊息顯示最新資料（C49）；Demo 可跑 `seed` 示範資料；撤銷訂閱加上快速通道與 resync 時收回私密訂閱 | [framework/10 §5](../framework/10-deployment-environments.md#5-網域與-cookie)、[02 §4.2](02-identity-and-session.md#42-快速登入post-apiv3authquick-login角色代碼--pin)、[03 §9](03-party.md#9-密碼)、[05 §2.2](05-realtime-notification-chat.md#22-房間)、[08 C48–C49](08-confirmed-decisions.md#1-已確認決策) |

## 5. 待確認事項

由設計推導、尚未經使用者確認的商業規則。**擋住的階段開工前必須確認**（見 [roadmap](../roadmap.md)）；確認後把結論寫進對應設計文件、決策摘要或 design/08 已確認決策，並刪除該列。

2026-12-01 設計審查提出的 Q6–Q22 已在 2026-12-02 全部確認，結論見上方決策摘要 D15–D18 與 [design/08 已確認決策](08-confirmed-decisions.md#1-已確認決策)。Q23–Q26 也已於同一天確認（D19）。以下為 YouTrack A.4 需求中尚處於「設計草稿／待討論」的項目，實作前須先確認：

| # | 事項 | 目前預設／草案方向 | 擋住 |
|---|---|---|---|
| Q27 | `OS-31` 一般與快速房加入方式三選一 | 開放、密碼、審核強制互斥（不允許密碼與審核並存），建立與局部編輯皆驗最終狀態；隱藏為獨立可見性；開發階段不轉換舊資料 | `party`（OS-31） |
| Q28 | `OS-32` 開放房公開頻道與跨房快速加入 | 符合開放條件（免密碼且免審核）的一般與快速房皆於公開卡片顯示頻道（不再依賴 `show_channel_on_card`）；大廳跨房快速加入依「在隊人數多 → 剩餘開放空位少 → 建立時間早」自動入席；具體 API 契約待定 | `party`（OS-32） |
| Q29 | `OS-33` 單一位置開關、移除一般房必要位置與指定席位加入 | 房主可切換未占用席位招募開關（保留順序與條件、不刪除席位；全關不解散）；一般房移除 `is_required` 優先權，系統自動分配依「有職業限制 → 等級區間較窄 → 席次較前」；開放房與密碼房驗證後可直接加入指定席位（含一般房密碼驗證後直入授權） | `party`（OS-33） |
| Q30 | `OS-34` 站內通知全部接收 | 移除依偏好篩除站內通知的行為，停用 `/me/notification-preferences` 讀寫與送達篩選，舊帳號與訪客一律接收所有應收站內通知 | `messaging`（OS-34） |
| Q31 | `OS-37` 角色頭像連結與圖片 512 KB 內容驗證 | 角色新增頭像連結欄位（HTTPS、≤ 512 字元、`null` 清除）；角色與公會圖片連結均須驗證實際圖片解碼與 ≤ 512 KB（524,288 位元組）容量並防範非公開位址存取，具體伺服器驗證或代理讀取契約待前後端確認 | `identity`、`guild`（OS-37） |
