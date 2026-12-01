# Auth 模組規格書

更新：2026-10-04。保留現行 master 的 session-family、refresh 競態與 guest 安全修復；行為依 `internal/auth/` 與 `pkg/middleware/auth.go`。

**路徑**：`internal/auth/`（`domain.go` Actor/Session/TokenPair 實體；`usecase.go` QuickLogin/HandleDiscordCallback/LinkDiscord/ConfirmDiscordMerge 核心邏輯；`handler.go` `/auth/*`、`/actors/me/*` API）＋ `pkg/middleware/auth.go`（中間件驗證）
**功能**：Phase 2 actor/current-character auth core、Discord OAuth callback、Quick Login、JWT Token 簽發與撤銷

---

## 領域實體

### Actor

```go
type Actor struct {
    ID              uuid.UUID
    PinHash         *string
    IsAdmin         bool
    IsBanned        bool
    LinkedProviders []string
}
```

### CurrentCharacter

```go
type CurrentCharacter struct {
    ID            uuid.UUID
    ActorID       uuid.UUID
    Name          string
    CharacterCode string
    JobClassID    jobclass.JobClass
    Level         int16
    IsPrimary     bool
}
```

### Claims（JWT Payload，主要欄位節錄；完整型別見 `internal/auth/domain.go`）

```go
type Claims struct {
    ActorID         uuid.UUID `json:"actor_id"`
    CharacterID     uuid.UUID `json:"character_id,omitempty"`
    CharacterCode   string    `json:"character_code,omitempty"`
    DisplayName     string    `json:"display_name,omitempty"`
    JobClassID      jobclass.JobClass `json:"job_class_id,omitempty"`
    Level           int16     `json:"level,omitempty"`
    LinkedProviders []string  `json:"linked_providers"`
    LoginMethod     string    `json:"login_method"`
    IsAdmin         bool      `json:"is_admin"`
    TokenType       string    `json:"token_type"`
    TokenID         string    `json:"jti"`
    SessionID       string    `json:"sid,omitempty"`
    SessionVersion  int64     `json:"sv,omitempty"`
}
```

- `linked_providers` 由 `pin_hash` ＋ `actor_auth_links` 推導（見下方「中間件驗證」）。
- `login_method` 僅供審計與 UI 顯示，**不應作為授權來源**。

---

## 商業邏輯（UseCase）

### QuickLogin

**觸發**：`POST /api/v2/auth/quick-login`

```
1. 正規化 character_code（轉大寫）後查詢既有 actor
2. 若不存在：
   - 驗證 display_name / job_class_id / level
   - 建立 actor + primary character
3. 若存在：
   - actor.pin_hash 不可為 nil
4. 驗證 PIN 為 4-6 位數字；既有帳號以 bcrypt（含可選 pepper 相容邏輯）驗證
5. 更新 actors.last_active_at
6. 簽發 access token + refresh token（actor_id + character_id + linked_providers）
7. 回傳 Session{ actor, current_character }
```

### HandleDiscordCallback

**觸發**：`GET /api/v2/auth/discord/callback`

```
0. 前端先呼叫 GET /api/v2/auth/config 取得 client_id / redirect_uri / state 與 PKCE challenge
   （state 與 PKCE verifier 寫入 HttpOnly cookies；設定回應禁止快取）
1. Handler 驗證 state；使用 code 與 cookie 內的 PKCE verifier 向 Discord 交換 access token
2. 查 Discord user info
3. `actor_auth_links(provider='discord')` 命中 -> 直接登入
4. 若 Discord payload 的 character_code 命中 quick-login actor -> LinkDiscord
5. 否則 CreateDiscordActor
6. 依 primary / created_at 規則選 current character；若沒有 active character，`current_character` 為 `null`
7. 簽發 access token + refresh token；沒有角色時 JWT 只帶 actor 層 claims，不帶 character claims
```

### LinkDiscord / ConfirmDiscordMerge

**觸發**：`POST /api/v2/auth/discord/link`、`POST /api/v2/auth/discord/link/merge`

```
LinkDiscord:
1. 目前 claims.ActorID 視為 target actor；request `state` 必須與 `/auth/config` 簽發的 `oauth_state` cookie 匹配，且須提供對應 PKCE verifier cookie；Handler 驗證並清理 OAuth cookies
2. Discord OAuth code exchange + user info
3. 若 Discord 未綁定或已綁 target actor -> 直接 LinkDiscord 成功
4. 若 Discord 已綁別的 actor -> 該 actor 視為 source actor
5. BuildDiscordMergePreview(target, source)；blocker 條件（target / source 任一方命中即擋）：
   - actor 的有效封禁狀態為 true（有 ban row 時依 `banned_until`；無 row 才相容 legacy `actors.is_banned`）
   - 仍在 `RECRUITING` / `ACTIVE` 隊伍中擔任隊長或隊員
   - 有 `PENDING` party application
   - 有未過期 `activity_presence_locks`
6. blocker 存在 -> 回 `discord_merge_blocked`
7. blocker 不存在 -> 建立一次性 merge token（Redis, TTL 5 分鐘），回 `discord_merge_required`

ConfirmDiscordMerge:
1. 驗證 merge token 存在，且 token.target_actor_id == claims.ActorID
2. `GetDel` 消費 merge token，避免重放
3. 再跑一次 BuildDiscordMergePreview
4. blocker 存在 -> 回 `discord_merge_blocked`
5. MergeDiscordActors transaction:
   - 以固定順序鎖定兩個仍存在的 actor，重驗有效封禁與活動 blocker；Discord link 必須仍屬於 token 的 source，使用條件 UPDATE 轉移，不能以 UPSERT 搶回已轉移或解除的 link
   - source characters -> target actor（搬入角色 `is_primary` 一律設為 false；只有 target 原本沒有 active character 時才補選 primary）
   - source notifications / bug_reports / discord link -> target actor
   - source party_participation_history -> target actor；同隊歷史合併保留較新摘要、最早加入時間與 leader 身分
   - source.pin_hash = null（source actor row 保留，不刪除）
   - target 的 actor id、primary/current character、quick-login PIN 保留；session 替換保留 sid 並遞增 generation
6. 重新載入 Session
7. 以目前 login_method 重簽 access token + refresh token，撤銷被取代的 generation
```

### Demo login（仍保留）

`POST /api/v2/auth/demo-login` 仍由 Handler 註冊；`demo_id` 對應已 seed 的 `DEM%04d` 角色。`validateDemoEnvironment()` 先要求 `APP_ENV` 為空、`development`、`dev`、`test`、`e2e` 或 `local`，再要求 `GIN_MODE` 為 `debug`、`test` 或空值。Production、staging、未知環境一律拒絕，不受 debug logging 或 `ONESHORT_DEMO_MODE` 影響。Dockerfile 預設 `GIN_MODE=release`，因此預設映像不允許這個免 PIN 的開發登入。公開展示站沿用一般 quick-login/PIN 流程，不依賴此端點。成功時驗證 actor 未被封禁並簽發一般 session token pair；seed 行為見 [seed-data.md](../operations/seed-data.md)。

### Logout

**觸發**：`POST /api/v2/auth/logout`（public group，由 Handler 自行撤銷，不先經 protected refresh middleware）

1. 讀取提交的 access cookie（缺少時使用 Bearer）與 refresh cookie。
2. 撤銷相應 token JTI 與 session family；token 過期／不存在時仍可清理登出狀態。
3. 清除 auth cookies，回傳成功。撤銷所需 Redis 發生真正錯誤時不偽裝成功。

### RefreshSession

**觸發**：protected API middleware（當 access token 缺失或過期，但 refresh token 仍有效時）；沒有獨立 `/auth/refresh` API。

1. 驗證 refresh token 簽章、期限、白名單與 family/generation 存活狀態。
2. 在 DB 查詢前原子消費舊 refresh token。重放或平行競態輸家回 `401 unauthorized`。
3. 重新載入 actor + current_character；暫時性 DB/session 錯誤做有界重試，封禁／無效帳號不重試。沒有 active character 時仍可保留 actor session。
4. 簽發新 pair，保留 sid 和 generation；新 pair 驗證成功後才安裝 cookies 並繼續本次請求。
5. 失敗回應不能清除 cookies，避免平行失敗覆蓋另一請求的新 session。持續故障且舊 refresh 已消費時仍可能需要重新登入，不宣稱跨 PostgreSQL/Redis 原子性。

### Session family 與即時連線

- 新 access/refresh 共用 `sid`；refresh 保留 sid，logout 寫 family tombstone。角色／provider／session 替換以 Redis CAS 遞增 `sv`，使同 family 舊 generation 失效；其他 sid 的裝置不受影響。
- 舊 JWT 沒有 sid 時維持相容至到期。舊 refresh 以原 JTI 衍生穩定 family，使 refresh/logout 交錯後的新 token 仍受撤銷限制；未提交的舊 access JTI 無法事後回溯串成同 family。
- WebSocket 建連後每次接收、發送與閒置檢查皆驗 session；身份切換需 bootstrap 後重新建連，不能只依 cookie 改變推測既有 socket 身份。詳見 [WebSocket 協定](../websocket-protocol.md)。
- OptionalAuth 只驗現有 access，不 consume refresh；過期 access 會退成 guest 語意。`quick_guest_token` 為獨立的 Redis guest session，不是 actor JWT。
- 回應中的 `X-Oneshort-Guest-Session: changed` 表示 guest cookie 已建立／清除；它不包含 credential，前端應據此刷新 guest session 與 socket。Guest 驗證不得更新 TTL 或復活失效 token。

---

## 安全設計

### 封禁檢查
- 登入、refresh 與 merge 重驗透過共同 actor 查詢計算有效封禁：有 `admin_banlist` row 時以 `banned_until IS NULL OR banned_until > NOW()` 判斷，到期即失效；沒有 row 才保留 legacy `actors.is_banned` 相容性。
- Discord 與 quick-login 共享同一個封禁結果

### Token 安全
- Access / Refresh Token 以 HttpOnly Cookie 簽發；不對外提供 refresh API
- Access Token 為短效（預設 15 分鐘），只作為目前請求授權依據
- Refresh Token 為滑動 session（預設 7 天）；JTI 白名單：只有明確存在才有效，且同一 JTI 只能成功輪替一次
- HTTP protected middleware 透過 `TokenService` 驗證與續期；logout 與 WebSocket 使用各自的驗證／撤銷入口，不能假設所有路徑都會 refresh。
- PIN 防爆破：Redis `auth:pin_fail:{actor_id}`，15 分鐘窗內連續 5 次失敗回 `429 too_many_attempts`。計數以單一 Lua 腳本原子完成 `INCR` 與 TTL 設定（缺 TTL 時補設），且鎖定檢查遇到已達門檻卻無 TTL 的殘留 key 會補設 15 分鐘 TTL 自我修復，不會永久鎖定；refresh 失敗計數（`auth:refresh_fail:*`）採同一機制
- Discord merge token：Redis `auth:discord_merge:{token}`，TTL 5 分鐘，`GetDel` 一次性消費；過期或重放回 `400 invalid_merge_token`

### 中間件驗證（`pkg/middleware/auth.go`）
```
1. 優先從 Cookie 讀 access_token，回退支援 Authorization: Bearer
2. 解析 JWT，驗證簽章、過期時間、revoked token key 與 sid/generation
3. 注入 claims：actor_id / character_id / linked_providers / login_method / is_admin
4. 向後相容：
   - ContextKeyUserID 仍填 actor_id
   - RequireDiscordUser() 改為檢查 linked_providers 是否包含 discord
5. Quick Login 以 actor + optional current character claims 執行；guest 以 quick_guest_token
   cookie 與專用 guest context 驗證，見 party.md「訪客互通」，不是一般 actor JWT
```

- `linked_providers` 推導：`quick_login` 代表 `actors.pin_hash IS NOT NULL`；`discord` 代表 `actor_auth_links(provider='discord')` 存在

- Redis refresh、revocation 與 session-family keys 是安全狀態；production 必須保留 `noeviction`/AOF 策略，Redis 驗證失敗採 fail closed。耐久與容量限制見 [操作手冊](../operations.md)。

### 敏感資料
- Discord Access Token 不存入資料庫
- JWT Secret 透過環境變數注入；禁止硬編碼
- Quick Login PIN 僅允許 4-6 位數字，儲存為 bcrypt hash；若設定 `QUICK_LOGIN_PIN_PEPPER`，長度至少 16 bytes，新 hash 會混入 server-side pepper，驗證時仍相容舊版未加 pepper 的 hash

---

## API 端點規格

完整 endpoint 清單見 [features.md](../features.md#1-auth)；已記錄的 request/response schema 見 [swagger.yaml](../swagger.yaml)；實際 Handler/DTO 與路由掛載為準，既有註解及覆蓋缺口見 [features.md](../features.md#契約覆蓋與已知差異)。以下僅補充上方商業邏輯未直接寫出的回應細節：

- `POST /api/v2/auth/demo-login` 的成功回應同 Session；僅對已有 demo seed 且 APP_ENV 與 GIN_MODE 雙重 allowlist 允許的本機環境可用。
- `PUT /api/v2/actors/me/current-character` 與一般 character 更新共用 `pkg/character` 的事件格式及 enqueue helper，在同一 SQL transaction 寫入 `character.updated` outbox；enqueue 失敗回滾角色更新。
- `POST /api/v2/auth/quick-login`、`GET /api/v2/auth/me`（及其 canonical path `GET /api/v2/actors/me`）回傳 `Session{ actor, current_character }`；Discord actor 允許沒有 active character，此時 `current_character` 為 `null`，仍視為已登入。
- `POST /api/v2/auth/discord/link` 成功時回傳同 Session；`409 discord_merge_required` 帶 `details.merge_token` / `expires_in` / `target_actor_summary` / `source_actor_summary` / `warnings`；`409 discord_merge_blocked` 帶 `details.blockers[]` / `target_actor_summary` / `source_actor_summary`。
- `POST /api/v2/auth/discord/link/merge` 請求帶 `{ "merge_token": "opaque-token" }`，成功回傳同 Session。
- `GET /api/v2/auth/quick-login/check?code=...`：`character_code` 正規化為大寫後查詢，回傳 `status` ∈ `available` / `requires_pin` / `discord_only`。
- `DELETE /api/v2/auth/discord/link`：若 actor 沒有 quick-login PIN（Discord 是最後一個登入方式），不可解除綁定。

---

## 錯誤碼

| HTTP 狀態 | 說明 |
|----------|------|
| 400 | 缺少或格式錯誤的 Token |
| 401 | Token 無效、已撤銷或過期 |
| 403 | 帳號已被封禁 |
| 409 | Discord merge required / blocked、角色代碼或綁定衝突；actor session 沒有 active character 時更新目前角色會回 `active_character_required`，解除 Discord 會回 `actor_has_no_active_character` |
| 500 | Discord API 呼叫失敗 |
