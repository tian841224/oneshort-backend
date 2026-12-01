# 端到端資料流程

更新：2026-10-03。所有 HTTP 路徑以下列 `/api/v2` 為根；`/ws` 不在 API group 內。

## 1. HTTP 請求與一致性

1. Gin metrics/logging/recovery、安全 headers、body limit、CORS 處理請求。
2. Public group 不要求帳號；OptionalAuth 只驗現有 access，不消費 refresh；Protected group 驗 access，必要時 rotate refresh。
3. Rate limit 依查詢/寫入/登入/bug-report 類型限制。受信任 proxy 清單決定可否使用 forwarding IP，不能信任任意外部 `X-Forwarded-For`。
4. PrimaryReadStickiness 在寫入後短時間把同一主體後續讀取送 primary，減少 replica lag。
5. Protected mutation 可用 `Idempotency-Key`：actor、目前 character、HTTP method、具體 URL path 與 query、key 共同形成 v2 scope；不能以路由模板合併不同資源。相同 scope 的 body（包含空 body）必須完全相符才 replay，否則 409。取得 Redis lock 後會再讀一次已存的 response（double-checked），避免前一個請求剛寫入結果並釋放鎖時，後到的請求重複執行 handler（hash 不符同樣回 409、鎖一律釋放）。Redis lock 與 24 小時 response replay 為最佳努力（replay 只還原 status、Content-Type 與 body，不還原 Set-Cookie 等其他標頭）；Redis 故障時 middleware 採 fail-open，因此仍需 domain transaction/unique constraint。
6. Handler bind DTO → usecase ownership/business checks → repository DB/Redis。不要依前端 disabled 按鈕保證安全。
7. Party runtime 寫入後的清單版本失效共用單一 Redis key 原子遞增：缺少 counter 時建立 2，跨過讀取端的預設 generation 1；既有 counter 用原生 INCR。版本與後續 5 秒 force-primary marker 仍維持既有分開步驟，各 wrapper 的錯誤處理不變；這不是 SQL/domain write 與 Redis invalidation 的跨儲存原子提交，見 [bootstrap 決策](party-list-cache-bootstrap-review-2026-10-14.md)。

## 2. 登入、refresh、logout 和身份變更

### Quick login

`auth/quick-login/check` 查詢角色代碼狀態；POST `auth/quick-login` 正規化代碼、驗證 4–6 位數字 PIN。新代碼建立 actor+primary character；已存在的代碼驗 bcrypt，配置 pepper 時可相容舊未加 pepper hash。錯誤嘗試以 Redis 做有期限節流。成功建立 access/refresh HttpOnly cookies，回傳 actor 與 optional current_character。

### Discord

`auth/config` 產生 state 與 PKCE verifier cookie，回 client config/challenge，禁止 response cache。Callback 驗 state、用 verifier 換 OAuth token/user，查 auth link 或建立 actor。登入 Discord 不要求已建立遊戲角色，current_character 可以為 null。綁定已由他人 actor 使用的 provider 時先做 merge preflight，回明確 conflict；確認使用有 TTL 的一次性 merge token，重新檢查 blocker 後 transaction 搬移角色/provider/通知/回報等既有範圍。Unlink 不能移除最後可用的登入方法。

### Session family

新 access/refresh JWT 共用 `sid`；refresh 原子 consume 舊 refresh JTI 並保留 sid。平行 refresh 只有一方成功；失敗 response 不送清 cookie headers，避免覆蓋成功方。沒有顯式 `/auth/refresh` API，protected request 可觸發 refresh；前端 bootstrap/重试需协调。

Logout 不進 protected refresh middleware，直接對提交的 cookies/Bearer 撤銷 token 與 sid，清 auth cookies，因此過期 session 也能登出。角色/provider/session 替換保留 sid，以 Redis CAS 遞增 generation，使舊 generation 失效；新登入/其他裝置的不同 sid 不受影響。舊版 JWT 沒 sid，仍可相容至自然過期；部署前已存在的其它舊 access tokens 無法事後推導 family，不承諾全部立即撤銷。

Refresh 使用單次 token，DB/session 載入暫時失敗會做有界重試；若持續故障且 token 已消費，仍可能要求重登。這不是跨 PostgreSQL/Redis 原子 refresh protocol。

### Socket 和 guest

瀏覽器登入/登出/換角色/領取 guest cookie 時需關閉舊 WS、完成 bootstrap 後重連，再重訂閱。Backend 不從建連後 cookie 變化推測身份；每次 inbound/outbound 及閒置 5 秒驗證初始 token/guest session，失效即關閉。

新增 `X-Oneshort-Guest-Session: changed` 表示該 response 寫入或清除 quick_guest_token，包含建立 guest 後遇到業務驗證錯誤的 response。CORS 會 expose 這個不含秘密的 header，前端以它更新 session generation。

## 3. 角色

POST/GET/PATCH/DELETE `characters` 以 actor ownership 限制。active character、職業白名單、等級限制由後端驗證，mutation 的 ownership / active 檢查讀 primary。一般角色更新與 `PUT /actors/me/current-character` 共用事件 helper，在 transaction 產生內部 `character.updated`；projector 更新 party slot/application、chat sender、notification snapshot，再 emit 前端 refresh。刪除/失效角色不能繼續用 stale guild preferences 參加自動配對。

## 4. 隊伍

詳見 [party-lifecycle.md](party-lifecycle.md)。重要分支：

- PUBLIC scheduled 與所有 GUILD parties：PostgreSQL authoritative，slots/application/outbox 同 transaction。
- PUBLIC immediate、quick、guest：Redis authoritative，不能只用 scheduled_at 判定；cached durable party 有 storage marker。保留既有 runtime，不做未經驗證的全量 PG 搬遷。
- Create：驗 target、角色、guild membership、slot shape、password/options；由占用推導初始 ACTIVE／RECRUITING。Durable INSERT 明確保存與 response、cache、created payload 相同的衍生 status，與未來排程無關；既有 party／slots／history／outbox transaction 邊界不變，不回填舊列。見 [建立狀態決策](party-create-status-review-2026-10-14.md)。
- Quick create：已登入且 claims 帶角色時，先從 primary 讀該明確角色的 owner、active 與 profile；usecase 驗證後複製到 request-local viewer，才提供完整 HOST identity。角色不存在/失效/已轉移回既有 400 validation；查詢失敗回 500，兩者都不開始 event/runtime/history/cache 寫入。訪客與原本沒有角色的 actor 維持 fallback，也不新增單一 room 限制。Repository 在同一 per-party lease 內先提交既有 created event，再只發布一次含 HOST 的 Redis snapshot，最後另以 SQL transaction 記錄 history + initial updated events。失敗補償以原始 ciphertext bytes 做 WATCH 比對，只刪自己未被更動的初始 snapshot；較新 roster 必須保留並回報 cleanup error。這不是跨 Redis/PostgreSQL transaction；角色驗證後的並發變更未被 party lease 鎖住，COMMIT acknowledgment 不明時仍可能已有 durable events/history。詳見 [HOST identity 決策](quick-host-identity-review-2026-10-05.md) 及 [quick 初始化決策與驗證限制](quick-create-initialization-review-2026-10-04.md)。
- Quick join／accept：新的 actor-character admission 與 creation 共用 primary resolver。Join 先保留既有 MEMBER 冪等回應及密碼 gates，再驗 exact character 的目前 owner／active、使用 canonical profile。Accept 先驗 HOST 與 PENDING，再以儲存 applicant key（不是 HOST 或舊 profile owner）重驗同一角色；成功佔位後才更新 accepted actor app/member/slot profile。Validation／primary failure 不改 pending/roster/history/outbox/cache；不自動取消，不新增活動排他或 session 撤銷。Guest／原本 characterless actor／多 quick rooms 維持。詳見 [admission 決策](quick-admission-identity-review-2026-10-05.md)。
- Apply：驗自己的角色、活動鎖、等級/職業/slot/password/quick-login policy。approval=true 保持 PENDING，auto-accept 才成 MEMBER。只存在 guest session 或 pending application 不代表已入隊。一般 Redis-only CreateApplication 在 WATCH 下把 list/mapping/actor refs 與完整保留 applicant 的雙向 discovery refs 一起寫入；續租 list 時，所有保留 row 的 mapping/actor lookup 也涵蓋該期限，共享 key 較長或 persistent retention 不縮短。正常 replacement 比對 caller 原始 list，避免回灌已過期 rows；失敗 creation 補償只移除 owned payload，保留 survivors 與剩餘 TTL。後續 profile PATCH 的 projector 可由初始索引找到新 PENDING；source 提交/完成與 HTTP 驗證限制見 [pending profile 決策](pending-application-profile-review-2026-10-06.md)，lookup 身分解析、compensation 與未執行測試見 [retention 決策](application-lookup-retention-review-2026-10-06.md)。
- Standard application list GET：既有管理者／guest leader gates 後讀權威資料；Redis-only LRANGE error 在 repository 保留 cause 並傳到既有 sanitized 500，不回空清單或改讀 SQL。成功空清單、filter／順序／hydration 與 SQL／quick authority 不變。LRANGE error 分支本身不建立 admission／history／semantic outbox mutation；既有 party-load cache／index repair 不變。見 [讀取錯誤決策](party-application-read-error-review-2026-10-14.md)。
- Applicant aggregate GET：先以既有 Reader(ctx) 查 SQL PENDING，再依 actor refs 讀 Redis lists；SMEMBERS／scope 內 LRANGE 失敗以 nil result + preserved cause 回既有 sanitized 500，捨棄累積結果，不增加 fallback/retry。已登入 guest-cancel alias 共用 reader，錯誤時不呼叫 cancellation。成功 SQL-first／filter／summary／hydration 與 party-read housekeeping 不變；見 [聚合讀取決策](applicant-aggregate-read-error-review-2026-10-14.md)。
- SQL standard accept：reviewer 授權及 PENDING 檢查後，在原 acceptance transaction 以 `FOR SHARE` 重讀 applicant 的 primary profile／active。先完成的 deactivation 使新 admission 回 400 validation 且不改 pending/slot/party/history/outbox/cache；先完成 admission 則允許後續 deactivation，不自動退隊。此鎖也阻擋一般 non-key UPDATE，canonical profile 維持至 SQL commit。兩個 actor review route 的 typed mapping 相同；未來排程仍不取得活動排他鎖。詳見 [SQL eligibility 決策](standard-application-eligibility-review-2026-10-05.md)。
- Redis-only standard accept：先以 primary tx `FOR SHARE` 鎖原 applicant C，再取 Redis party lease 並重讀 application/mapping/identity/PENDING；locked canonical profile 用於 slot／event，tx 延續至 Redis publication 後的 history/outbox commit。member display／legacy scope／competing fallback 共用 tx，不另佔第二條 pool connection。inactive 回相同 400、PENDING 與 admission state 不變、已取得的 activity reservation 清除；genuine guest 不查 character。deactivation-first 拒絕，admission-first 允許後續停用；Redis 先可見、SQL 後 commit 仍不是跨 store 原子交易，既有 compensation/crash/lease-loss 限制保留。見 [immediate eligibility 決策](immediate-application-eligibility-review-2026-10-05.md)。
- Accept：重新驗 slot/party、以鎖/transaction 抵抗並發超收；釋放或取消相衝突 pending，刷新應有的活動時間。
- SQL 交易鎖順序：所有碰到隊伍資料的 SQL 交易（party／guild／admin／activity）依 `guilds` → `guild_members` → `parties` → `party_slots` → `party_applications` → `characters`／leaf 表取列鎖（多隊伍依 id 升序、單一語句鎖定；跨隊伍流程先算出受影響隊伍集合再整批鎖定），避免 Kick／DeleteSlot 與 Apply／AddSlot、公會踢人／解散、跨隊自動取消併發死鎖（`40P01`）。僅在 callback 可安全重跑時用 opt-in 的 `WithTxRetry` 做有限次重試。完整順序表與無循環論證見 [specs/party.md](specs/party.md#sql-交易鎖順序與死鎖處理)、[specs/guild.md](specs/guild.md)。
- Slot update/delete/kick：先驗 caller 是 leader，再把 slot 綁在指定 party；不同 party 的有效 UUID 一樣拒絕。
- Standard Redis-only full snapshot replacement：先通過既有 ownership／revision／retained-slot／final identity guards，再依權威舊 roster 的已佔用 guest UUID 投射訪客快照到最終格位；不從 request 或 character lookup 推定訪客。跨格移動保留後續 guest viewer membership／chat capabilities，不 acquire/release reservation；quick 與 SQL 路徑不變。
- SQL-backed full snapshot replacement：在鎖定的 SQL transaction 內完成 retained slot ID 唯一性及既有權威 roster／revision／leader／duplicate occupant 驗證後，先完整規劃所需 order-only blocker staging，在刪除未保留空格後、既有 character identity staging 前執行；只暫移被另一最終格需要其舊 order 的 retained holder，再處理「仍存留但換格」character 並寫入最終 slots；有效 final orders 與身份移動／交換不受 array 順序影響，原 ACCEPTED target provenance／reservation／joined_at 保留。依鎖定的舊／新 roster 身份差集清除真正離隊 character 的本隊 ACCEPTED/PENDING applications 與 scoped activity reservation；先於 pending reassignment，並與 roster、history triggers、既有 updated outbox 同 transaction。Redis-only departure cleanup 不在此保證內。Checked order allocation／affected-row guards 與相容邊界見 [SQL order 決策](party-replace-sql-order-review-2026-10-14.md)。
- Leave/kick/close：清成員與活動 locks、申請/反向索引，保存終止摘要、送適当的個人與 room 事件；不能先刪 Redis 再讀需要的 cleanup 資料。
- Immediate→scheduled 目前明確拒絕，避免只改 schedule 造成 Redis-only 隊伍掉出列表；需要排程時建立新的 scheduled party。
- History：actor 級 ledger，30 天窗口、固定排序、limit/offset；不再從仍然 ACCEPTED 的 application 反推所有歷史。能 backfill 的只有仍存在的 DB/Redis 資料。

## 5. 公會與配對

详見 [guild-workflows.md](guild-workflows.md)。

1. 申請/直接加入依 guild policy；只有 active membership 才能看 private content。
2. Leader/officer 管理公告、join requests、boss configs 和 match draft。離開/踢人/降職發 actor+guild 事件，gateway 撤销已訂閱的相應 room。
3. 偏好按 character 保存 ordered boss IDs 與 336 個半小時 time slots。確認人工參與寫到 server target cycle，不能只存瀏覽器 localStorage。
4. Target cycle 由 Asia/Taipei 下週一 00:00 起算；前端使用 response 的 cycle_start/cycle_end，不能自行假定當前日曆週。
5. Manual preview、dry-run 和週四08:00 cron 共用 eligibility/planner：active guild member、active/owned character、合法偏好、當期 manual participation、既有指派排除。
6. Dry-run 不寫；draft 保存供幹部編輯；generate transaction 再驗 membership/character/slot 和 draft shape 才建立 GUILD parties/outbox。幹部明確人工 override 與自動演算法限制分開，並不是跳過後端會員/slot 驗證。
7. PATCH/PUT nullable guild fields 區分 omitted、null、value；null 真正清除欄位，omitted 保留。

## 6. Guide 和共享 widget state

Admin 對 boss/map upsert guide template，先驗 version、block數、section depth、widget種類/config、widget ID 唯一及 HTML 白名單。普通模板只能讀 published 版本。Party guide 讀寫需當前 party member。

State POST 包含 widget_id/state/base_revision。PostgreSQL 的 revision 0 只允許新增，不存在的非零 revision 不可重建 state；既有 state 用條件 UPDATE，比對成功才寫入並增加 revision。Redis 用 WATCH/retry。衝突回最新 state（不存在時為 null），前端以最新 revision 合併後再提交；party 已不存在仍回 404。Redis-only party 的 state + pending guide event 在同 Redis transaction，outbox flush 成功才 ACK pending queue，有穩定 event ID 做重送去重。

Admin 模板首次建立使用 target-specific ON CONFLICT 保護，兩個同時建立同一 boss/map guide 的請求只有一個成功，另一個回既有 version conflict；只有成功寫入後才清理 orphan state。設計取捨與本輪驗證狀態見 [guide 並行控制修正](guide-concurrency-review-2026-10-04.md)。

`party_member_colors` 與 `widget_sessions` 是系統保留的 state IDs，不能在 guide template 定義成普通 widget；修改或清空模板只刪真正 orphan widget state，不可刪掉這兩個共享資料。Widget session 是前端協調資料，與 HTTP/JWT session 無關。

## 7. Chat、通知與即時事件

Party/lobby chat 驗身份、會員（party）、格式與節流；同一 Redis Lua 寫 history 和 stream。Party/lobby 最近100筆且最久24小時；guild 最近100筆且最久30天。Lobby anonymous profile 透過 guest cookie 同一身份系統建立/更新，不應憑臨時客戶端 ID 當成正式 actor。

Outbox relay 先執行共享投影並提交 SQL projection receipt，才將 unchanged durable envelope 發到 ws_events。Notification insert／guest skip 與 receipt 同 transaction；character 先持久化 retry target journal，再執行安全快取更新與 SQL refresh fan-out。Gateway 僅在確認 receipt 後送本機 socket、標記 per-group delivery、ACK。投影暫時錯誤保留 SQL outbox 重試；gateway 格式錯誤先寫 DLQ，DLQ 失敗也不 ACK。個人通知只對 actor rooms 和事件 metadata 明確允許的類型保存。Chat/online/guide refresh 不是個人通知。

Party list refresh 依 visibility 分流：PUBLIC→parties:global；GUILD→guild:{id}；無法驗證 scope 就不送列表廣播。直接 party room 仍須 subscription 授權。WS delivery 是 invalidation；重連後必須 REST reload，不能把沒有漏過訊息視作持久性保證。

## 8. 其他使用者流程

- Admin announcement：最新 active 公告與 priority 排序列表不同；NoticeBar 為獨立資源。修改 notice 產生 broadcast event。
- Bug report：公開提交、公開最新50筆遮蔽 user/contact；admin 可更新 open/in_progress/completed 和 developer_reply。
- Telegram：設定 enable+webhook secret+allowed chat IDs+system admin actor 才掛載；update_id Redis 去重，回覆做 escape、限長，ack 後非同步送出。
- Stats：WS connection lease 算 online（不是獨立使用者人數），心跳續租；HTTP count/peak 由 Redis 累積，midnight worker 寫 DB。
- OCR：multipart 支援 PNG/JPEG/WEBP、5MB 限制和 magic-byte 驗證；沒有真實 scanner 時503 OCR_SCANNER_UNAVAILABLE。舊 dummy cache namespace 已隔離；presign 仍需真實 R2 配置，並不代表 OCR 已接通。


Guest realtime身份目前沿用actor:前綴，但其UUID沒有actors資料列；notification insert以同一SQL的actor存在檢查跳過guest/已刪actor的持久投影，仍允許即時送達。真正DB錯誤使 SQL receipt 保持未完成，relay 從 outbox 重試，不會將 guest 當成假帳號建立；skip 與 receipt 同 transaction。


## 9. Relay 與 consumer 維運細節

`pkg/worker/outbox_relay.go` 從 PostgreSQL claim outbox，先驗證 contract、執行 injected projector 並確認 receipt，再 XADD 至 `ws_events`，最後寫 processed_at；claim lease 預設 30 秒，狀態轉移以 claim ownership fencing 保護，失敗採 base 2 秒／上限 5 分鐘退避。事件和 stream retention／版本規則見 [event_contract.md](event_contract.md)，容量與 replay 風險見 [operations.md](operations.md)。

`internal/notify/stream_consumer.go` 的处理順序以現行實作為準：

1. 驗證 envelope、schema version、payload。格式無效先寫 DLQ，只有 DLQ 成功才 ACK。
2. Dedupe ID 使用 outbox_id；沒有 outbox 的 ephemeral stream event 使用穩定 stream message ID。
3. 有 outbox_id 的事件必須從 primary SQL 確認 projection receipt；reader 缺失、錯誤或未完成時保留 pending，不依 Redis seen key 推定成功。
4. `system:character:*` 已由 relay 完成，不送 socket 也不重跑 projector；一般事件撤銷受影響 guild subscriptions，再送本機 hub 與經 scope 驗證的列表 room。
5. 完成後寫 per-group delivery marker 並 ACK；每個 gateway 仍為自己的本機連線 delivery。

`notify:outbox:seen:{id}` 不再是共享副作用完成證據；SQL outbox receipt 是唯一權威。`notify:outbox:delivered:{group}:{id}` 只作 24 小時同 group delivery 重送抑制。預設 group 為 instance-scoped，新 group 從 stream `$` 開始；這保證各 gateway 消費新事件，不等於替新 gateway 回放既有全部歷史。Consumer 每 5 秒嘗試 reclaim 超過 30 秒 idle 的 pending，正常 XREADGROUP block 為 2 秒。

Chat 不是「先送事件、後補 history」：party/lobby 的 history 與 stream 由同一 Redis Lua 寫入；disband 清 chat 由 relay 在 receipt 前執行可重試的冪等清理，不代表永久聊天存檔。

Migration 0050 不回填歷史 receipt 或自動 replay；舊未完成 rows 需要先經獨立核准的 cutover 處理，新 relay 的 read-only preflight 不會替它們改狀態。詳見 [durable projection 決策](durable-projection-review-2026-10-05.md)。

## 10. 深入閱讀

- [Auth 規格](specs/auth.md)：Cookie、PIN、PKCE、demo 保留、sid/generation 和 refresh 順序
- [Party 規格](specs/party.md) 與 [生命週期](party-lifecycle.md)：guest pending/password recovery、storage marker、清理和歷史
- [Guild 規格](specs/guild.md) 與 [公會流程](guild-workflows.md)：配對偏好、server cycle、人工確認和並發驗證
- [WebSocket 協定](websocket-protocol.md)：訊息形狀與訂閱授權
- [操作分冊](operations/README.md)：migrator、seed、測試、部署入口
- [歷史演進](history.md)：已被目前行為取代的歷史敘述


### Legacy immediate-party list repair

When a list batch finds an old Redis cache envelope, its detail loader performs the guarded metadata upgrade and history backfill. The list then repairs indexes, membership references and retention through `refreshPartyRedisMetadata`, which reloads the current snapshot under WATCH. It must not persist the previously read whole roster: a concurrent join, close or deletion remains authoritative. Closed runtime bytes and their remaining TTL are preserved; open runtime retains the existing sliding TTL. A list response may still reflect its earlier read, but the read must not roll back a newer mutation. See [the decision and regression coverage](legacy-list-refresh-review-2026-10-05.md).


## Startup ordering boundary

啟用 embedded relay 時，SQL projection cutover preflight 在所有 application workers 前執行。API／gateway 的 WS consumer 先同步確認 `XGROUP CREATE ... $ MKSTREAM` 成功或既有 BUSYGROUP，再只啟動一次消費迴圈，最後開放 listener；初始化失敗向 entrypoint 回傳 error 並使啟動失敗。既有 group 的 cursor／PEL 不重設，runtime retries、SQL receipt、ACK／DLQ 與公開事件 envelope 不變。Liveness 不等於即時投遞 readiness；詳見 [startup lifecycle 決策](startup-lifecycle-review-2026-10-05.md)。
