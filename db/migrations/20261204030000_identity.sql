-- 用途：建立 identity schema，放帳號、登入方式、遊戲角色、登入狀態（session）、封禁、
-- PIN 錯誤節流與帳號合併確認 token，以及給其他模組顯示角色用的 character_profiles_v。
-- 什麼時候會用到：`oneshort migrate up` 建表；欄位與規則說明見 docs/design/02 §2。
-- 時間欄位不設預設值，一律由程式以注入的 clock 寫入。
-- 約束命名規則：<資料表>_<欄位>_<pk|fk|uq|ck|ex|idx>（docs/framework/04 §5.4）。

-- +goose Up
CREATE SCHEMA identity;

-- 帳號：一個人。MEMBER 是正式會員，GUEST 是拋棄式訪客。
-- 訪客不能有 PIN、不能是管理員；升級時間與合併去向只會出現在會員，訪客過期時間只會出現在訪客。
-- merged_into：會員對會員合併後，來源帳號保留並指向目標帳號。
CREATE TABLE identity.accounts (
    id               uuid        NOT NULL,
    kind             text        NOT NULL,
    is_admin         boolean     NOT NULL DEFAULT false,
    pin_hash         text,
    created_at       timestamptz NOT NULL,
    upgraded_at      timestamptz,
    guest_expired_at timestamptz,
    merged_into      uuid,
    CONSTRAINT accounts_pk PRIMARY KEY (id),
    CONSTRAINT accounts_merged_into_fk FOREIGN KEY (merged_into) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT accounts_kind_ck CHECK (kind IN ('MEMBER', 'GUEST')),
    CONSTRAINT accounts_pin_hash_ck CHECK (kind = 'MEMBER' OR pin_hash IS NULL),
    CONSTRAINT accounts_is_admin_ck CHECK (kind = 'MEMBER' OR NOT is_admin),
    CONSTRAINT accounts_upgraded_at_ck CHECK (kind = 'MEMBER' OR upgraded_at IS NULL),
    CONSTRAINT accounts_guest_expired_at_ck CHECK (kind = 'GUEST' OR guest_expired_at IS NULL),
    CONSTRAINT accounts_merged_into_ck CHECK (
        merged_into IS NULL OR (kind = 'MEMBER' AND merged_into <> id)
    )
);
-- 刪除帳號時要找出指向它的合併來源帳號。
CREATE INDEX accounts_merged_into_idx ON identity.accounts (merged_into)
    WHERE merged_into IS NOT NULL;

-- 外部登入方式（目前只有 Discord）。同一個 Discord 帳號只能綁一個帳號，
-- 一個帳號也只能綁一個 Discord。快速登入不存在這裡（由角色代碼 + 帳號 PIN 推導）。
CREATE TABLE identity.auth_identities (
    id         uuid        NOT NULL,
    account_id uuid        NOT NULL,
    provider   text        NOT NULL,
    subject    text        NOT NULL,
    created_at timestamptz NOT NULL,
    CONSTRAINT auth_identities_pk PRIMARY KEY (id),
    CONSTRAINT auth_identities_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT auth_identities_provider_subject_uq UNIQUE (provider, subject),
    CONSTRAINT auth_identities_account_provider_uq UNIQUE (account_id, provider),
    CONSTRAINT auth_identities_provider_ck CHECK (provider IN ('DISCORD')),
    CONSTRAINT auth_identities_subject_ck CHECK (char_length(subject) BETWEEN 1 AND 64)
);

-- 遊戲角色。會員可有多個；訪客恰好一個且沒有角色代碼。刪除角色是軟刪除（deleted_at）。
-- code：已正規化（去空白、轉大寫）的角色代碼，只能是大寫英數字 1–8 碼，
-- 全系統唯一（包含已刪除的角色）。每個帳號最多一個未刪除的主角色。
CREATE TABLE identity.characters (
    id           uuid        NOT NULL,
    account_id   uuid        NOT NULL,
    code         text,
    name         text        NOT NULL,
    job_class_id smallint    NOT NULL,
    level        smallint    NOT NULL,
    is_primary   boolean     NOT NULL DEFAULT false,
    created_at   timestamptz NOT NULL,
    updated_at   timestamptz NOT NULL,
    deleted_at   timestamptz,
    CONSTRAINT characters_pk PRIMARY KEY (id),
    CONSTRAINT characters_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT characters_job_class_id_fk FOREIGN KEY (job_class_id) REFERENCES catalog.job_classes (id) ON DELETE RESTRICT,
    CONSTRAINT characters_code_ck CHECK (code ~ '^[A-Z0-9]{1,8}$'),
    CONSTRAINT characters_name_ck CHECK (char_length(name) BETWEEN 1 AND 20),
    CONSTRAINT characters_level_ck CHECK (level BETWEEN 1 AND 200)
);
CREATE UNIQUE INDEX characters_code_uq ON identity.characters (code)
    WHERE code IS NOT NULL;
CREATE UNIQUE INDEX characters_account_primary_uq ON identity.characters (account_id)
    WHERE is_primary AND deleted_at IS NULL;
CREATE INDEX characters_account_id_idx ON identity.characters (account_id);

-- 登入狀態。cookie 只放隨機 token，這裡只存它的 SHA-256（32 bytes）。
-- expires_at 是滑動到期時間；absolute_expires_at 是會員的絕對上限，訪客沒有上限（NULL）。
CREATE TABLE identity.sessions (
    id                   uuid        NOT NULL,
    token_hash           bytea       NOT NULL,
    account_id           uuid        NOT NULL,
    current_character_id uuid,
    created_at           timestamptz NOT NULL,
    last_seen_at         timestamptz NOT NULL,
    expires_at           timestamptz NOT NULL,
    absolute_expires_at  timestamptz,
    revoked_at           timestamptz,
    user_agent           text,
    ip                   inet,
    CONSTRAINT sessions_pk PRIMARY KEY (id),
    CONSTRAINT sessions_token_hash_uq UNIQUE (token_hash),
    CONSTRAINT sessions_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT sessions_current_character_id_fk FOREIGN KEY (current_character_id) REFERENCES identity.characters (id) ON DELETE SET NULL,
    CONSTRAINT sessions_token_hash_ck CHECK (octet_length(token_hash) = 32),
    CONSTRAINT sessions_expires_at_ck CHECK (
        absolute_expires_at IS NULL OR expires_at <= absolute_expires_at
    ),
    CONSTRAINT sessions_user_agent_ck CHECK (char_length(user_agent) <= 512)
);
-- 撤銷一個帳號的所有 session、檢查訪客是否還有有效 session 時使用。
CREATE INDEX sessions_account_id_idx ON identity.sessions (account_id);

-- 封禁：以登入方式（provider + subject）為對象，banned_until 為 NULL 表示永久。
-- 解除封禁不刪資料，記下 lifted_at／lifted_by。同一個登入方式同時最多一筆有效封禁，
-- 「有效」取決於現在時間，資料庫無法用約束表達，由寫入封禁的交易上鎖後檢查。
CREATE TABLE identity.bans (
    id           uuid        NOT NULL,
    provider     text        NOT NULL,
    subject      text        NOT NULL,
    reason       text,
    banned_by    uuid,
    banned_until timestamptz,
    created_at   timestamptz NOT NULL,
    lifted_at    timestamptz,
    lifted_by    uuid,
    CONSTRAINT bans_pk PRIMARY KEY (id),
    CONSTRAINT bans_banned_by_fk FOREIGN KEY (banned_by) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT bans_lifted_by_fk FOREIGN KEY (lifted_by) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT bans_provider_ck CHECK (provider IN ('DISCORD')),
    CONSTRAINT bans_subject_ck CHECK (char_length(subject) BETWEEN 1 AND 64),
    CONSTRAINT bans_banned_until_ck CHECK (banned_until IS NULL OR banned_until > created_at),
    CONSTRAINT bans_lifted_ck CHECK (lifted_by IS NULL OR lifted_at IS NOT NULL)
);
-- 登入、合併時查某個登入方式有沒有有效封禁。
CREATE INDEX bans_provider_subject_idx ON identity.bans (provider, subject);

-- PIN 錯誤節流的計數。key 是「來源 × 帳號」「來源」「全站」三層之一，
-- 存在資料庫是為了 Redis 清空時計數不會被重置。
CREATE TABLE identity.auth_throttles (
    key               text        NOT NULL,
    failures          integer     NOT NULL,
    window_started_at timestamptz NOT NULL,
    locked_until      timestamptz,
    CONSTRAINT auth_throttles_pk PRIMARY KEY (key),
    CONSTRAINT auth_throttles_key_ck CHECK (char_length(key) BETWEEN 1 AND 128),
    CONSTRAINT auth_throttles_failures_ck CHECK (failures >= 0)
);

-- 帳號合併的一次性確認 token：綁定 Discord 時發現它已屬於另一個帳號，
-- 使用者確認後把來源帳號合併到目標帳號。只存 token 的 SHA-256，用過即刪除。
CREATE TABLE identity.merge_intents (
    token_hash        bytea       NOT NULL,
    source_account_id uuid        NOT NULL,
    target_account_id uuid        NOT NULL,
    expires_at        timestamptz NOT NULL,
    CONSTRAINT merge_intents_pk PRIMARY KEY (token_hash),
    CONSTRAINT merge_intents_source_account_id_fk FOREIGN KEY (source_account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT merge_intents_target_account_id_fk FOREIGN KEY (target_account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT merge_intents_token_hash_ck CHECK (octet_length(token_hash) = 32),
    CONSTRAINT merge_intents_accounts_ck CHECK (source_account_id <> target_account_id)
);

-- 公開 view：其他模組顯示角色時只能 JOIN 這個 view，不能直接讀上面的表（AGENTS.md 鐵則 3、9）。
CREATE VIEW identity.character_profiles_v AS
    SELECT c.id, c.account_id, a.kind AS account_kind, c.name, c.code,
           c.job_class_id, c.level, c.is_primary, c.deleted_at
    FROM identity.characters c
    JOIN identity.accounts a ON a.id = c.account_id;

-- +goose Down
DROP SCHEMA identity CASCADE;
