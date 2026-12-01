# 全域欄位範圍規範（Field Range Constraints）

> 跨 `user` / `party` / `guild` 模組的共用欄位範圍規則；單一模組的規則請寫進各自的規格書，只有真正跨模組的範圍約束才放這裡。

## 角色等級範圍：1～200

Artale 遊戲角色等級上限為 **200**，角色與隊伍等級欄位的有效值為 **1～200**；nullable 欄位以 `null` 表示不限，公會設定另允許 `0` 作為無等級需求哨兵值。這是輸入與儲存範圍，並不代表所有欄位都已成為加入資格限制：

| 欄位 | 所在資料表/型別 | 範圍 |
|---|---|---|
| 角色等級 | `characters.level`（`CreateCharacterInput.Level` / `UpdateCharacterInput.Level`） | 1～200 |
| 隊伍最低等級 | `parties.min_level`（`CreatePartyInput` / `ReplacePartyInput` / `UpdatePartyInput` 的 `MinLevel`） | 1～200（可為 `null` 代表不限） |
| 席位等級區間 | `party_slots.min_level` / `max_level`（`CreateSlotInput` / `ReplaceSlotInput` / `ReplaceSlotBaseInput` / `UpdateSlotInput`） | 1～200（可為 `null` 代表不限） |
| 公會 BOSS 設定最低等級 | `guild_boss_configs.min_level`（`BossConfigInput.MinLevel`） | 1～200 |
| 公會加入門檻 | `guilds.min_level`（`CreateGuildInput` / `UpdateGuildInput` 的 `MinLevel`） | **0**～200（`0` 為「無等級需求」哨兵值；其餘欄位下限固定為 1，不可用 0 代表不限） |

## 雙重把關（缺一不可）

- **API 層**：以 gin `binding` tag 驗證（例如 `binding:"omitempty,min=1,max=200"`），見 `internal/user/domain.go`、`internal/party/domain.go`、`internal/guild/domain.go`。
- **DB 層**：以 `CHECK` constraint 驗證，見 `migrations/0023_unify_character_profile_constraints.up.sql`（角色與訪客快照欄位）與 `migrations/0046_unify_level_upper_bound.up.sql`（`guild_boss_configs` / `guilds` / `parties` / `party_slots`）。
- 未來新增任何等級相關欄位，**必須同時補齊這兩層驗證**，範圍必須與本檔一致；不得只做其中一層，或各自寫死不同數字（曾發生過 `300`、`999`、完全無上限）。
- **前端契約**：輸入框、篩選器、顯示 fallback 應與上表對齊並集中管理共用常數；後端仍必須自行驗證，不能以 UI 限制取代授權或資料約束。
- `guilds.min_level` 目前供儲存／顯示，加入公會不強制該等級門檻；公會配對／隊伍席位的等級驗證仍另行適用，見 [guild.md](guild.md) 與 [公會流程](../guild-workflows.md)。

## 文字欄位長度：以原文字元數計，儲存欄位為其 5 倍

經 `middleware.SanitizeText*` 的文字以 HTML entity 儲存（`&`→`&amp;`、`'`→`&#39;`、`"`→`&#34;` 各 5 字元，`<`→`&lt;`、`>`→`&gt;` 各 4 字元；不改的儲存契約，前端在 API 層解碼）。因此：

- **使用者可見的上限一律以「原文」字元（rune，不是 byte、也不是跳脫後長度）計**，在 sanitize 之前檢查。gin `binding:"max=N"` 對字串計 rune；巢狀的 slot note 沒有 `dive`，由 usecase 邊界的 `validate*TextLengths`（`internal/party/field_limits.go`）檢查；快速隊伍的 title／暱稱／note 同樣以原文 rune 計。超過上限回 `400`（binding 錯誤為 `PARTY_INVALID_REQUEST`，usecase 錯誤為 `PARTY_APPLICATION_VALIDATION_FAILED`，bug report 為 `BUGREPORT_INVALID_REQUEST`）。
- **儲存欄位寬度 = 上限 × 5**（`maxEscapeExpansion`；`pkg/middleware/sanitize_expansion_test.go` 驗證單一原文字元跳脫後最多 5 字元），所以任何通過驗證的輸入都放得進欄位，不會因跳脫膨脹觸發 PostgreSQL `22001`（`value too long`）。migration `0052_widen_escaped_text_columns` 套用此規則。
- 若 `22001` 仍因上限與 schema 不同步而出現，handler 將其對應為 `400`（回應 `text value is too long`，不含 driver 訊息）並記 warning，不再回 `500`。`field_limits_test.go` 會比對 binding tag、usecase 常數與 migration 欄位寬度，三者不一致即測試失敗。

| 欄位 | 使用者可見上限（原文字元） | DB 欄位 |
|---|---|---|
| `parties.title`（`title`） | 64 | `VARCHAR(320)` |
| `parties.target_name`（自訂 `target_name`） | 64 | `VARCHAR(320)` |
| `parties.note`（`note`） | 500 | `TEXT` |
| `party_slots.note`（`slots[].note`、`POST/PATCH /slots`） | 500 | `VARCHAR(2500)` |
| 訪客／快速隊伍暱稱（`guest_display_name`） | 20 | 不入 SQL（Redis） |
| 快速隊伍 `title` / `note` | 64 / 500 | 不入 SQL（Redis） |
| `bug_reports.title` | 128 | `VARCHAR(640)` |
| `bug_reports.contact` | 128 | `VARCHAR(640)` |
| `bug_reports.description` | 2000 | `TEXT` |
| bug report `developer_reply` | 2000 | `TEXT` |
| 公會申請 `reject_reason` | 500 | `TEXT` |

`parties.channel` 僅允許數字（`validateChannel`，最多 4 位）、不會被跳脫，欄位維持 `VARCHAR(16)`。
