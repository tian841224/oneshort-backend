-- 用途：建立 party schema：隊伍、席位、成員（含歷史）、申請、快速隊伍的 visitor，以及密碼驗證後的短效檢視授權。
-- 一格一人、同隊一位隊長、同隊同角色一筆、活動排他（一個角色同時只在一個即時隊伍）都用約束表達。
-- guild_id 的外鍵由公會 schema 建立時補上；列表與閒置掃描的效能索引隨各自的查詢加入。
-- 時間欄位不設預設值，一律由程式以注入的 clock 寫入。
-- 約束命名規則：<資料表>_<欄位或用途>_<pk|fk|uq|ck|ex|idx>。

-- +goose Up
CREATE SCHEMA party;

-- 隊伍。kind／scope／timing 的合法組合與「目標欄位依 type 三擇一」由 CHECK 保證；
-- 密碼只存 AES-GCM 密文。revision 在隊伍、席位、成員任何變動時加一。
CREATE TABLE party.parties (
    id                   uuid        NOT NULL,
    kind                 text        NOT NULL,
    scope                text        NOT NULL,
    guild_id             uuid,
    timing               text        NOT NULL,
    scheduled_at         timestamptz,
    type                 text        NOT NULL,
    target_raid_id       uuid,
    target_map_id        integer,
    target_custom_name   text,
    title                text        NOT NULL,
    note                 text        NOT NULL,
    channel              text,
    requires_password    boolean     NOT NULL,
    password_ciphertext  bytea,
    requires_approval    boolean     NOT NULL,
    allow_unlinked       boolean     NOT NULL,
    show_channel_on_card boolean     NOT NULL,
    status               text        NOT NULL,
    hidden_reason        text,
    idle_stage           text,
    last_activity_at     timestamptz NOT NULL,
    active_until         timestamptz NOT NULL,
    close_reason         text,
    closed_at            timestamptz,
    revision             bigint      NOT NULL,
    created_at           timestamptz NOT NULL,
    updated_at           timestamptz NOT NULL,
    CONSTRAINT parties_pk PRIMARY KEY (id),
    CONSTRAINT parties_target_raid_id_fk FOREIGN KEY (target_raid_id) REFERENCES catalog.raid_targets (id) ON DELETE RESTRICT,
    CONSTRAINT parties_target_map_id_fk FOREIGN KEY (target_map_id) REFERENCES catalog.maps (id) ON DELETE RESTRICT,
    CONSTRAINT parties_kind_ck CHECK (kind IN ('STANDARD', 'QUICK')),
    CONSTRAINT parties_scope_ck CHECK (scope IN ('PUBLIC', 'GUILD')),
    CONSTRAINT parties_timing_ck CHECK (timing IN ('IMMEDIATE', 'SCHEDULED')),
    CONSTRAINT parties_type_ck CHECK (type IN ('BOSS', 'GROUP', 'TRAINING')),
    CONSTRAINT parties_status_ck CHECK (status IN ('RECRUITING', 'ACTIVE', 'HIDDEN', 'CLOSED')),
    CONSTRAINT parties_hidden_reason_ck CHECK (hidden_reason IS NULL OR hidden_reason IN ('MANUAL', 'IDLE')),
    CONSTRAINT parties_idle_stage_ck CHECK (idle_stage IS NULL OR idle_stage IN ('WARNED', 'FINAL_WARNED')),
    CONSTRAINT parties_close_reason_ck CHECK (close_reason IS NULL OR close_reason IN (
        'LEADER_CLOSED', 'IDLE_TIMEOUT', 'LEADER_EXPIRED', 'ADMIN', 'GUILD_DISBANDED', 'EMPTY'
    )),
    -- 公會隊伍必須有 guild_id，公開隊伍不能有。
    CONSTRAINT parties_guild_id_ck CHECK ((scope = 'GUILD') = (guild_id IS NOT NULL)),
    -- 預約隊伍必須有開始時間，即時隊伍不能有。
    CONSTRAINT parties_scheduled_at_ck CHECK ((timing = 'SCHEDULED') = (scheduled_at IS NOT NULL)),
    -- 快速隊伍只能是公開、即時；密碼與審核不能同時開啟。
    CONSTRAINT parties_quick_ck CHECK (kind <> 'QUICK' OR (scope = 'PUBLIC' AND timing = 'IMMEDIATE')),
    CONSTRAINT parties_quick_auth_ck CHECK (NOT (kind = 'QUICK' AND requires_password AND requires_approval)),
    -- BOSS／GROUP：目標清單或自訂名稱擇一，不能指定地圖；TRAINING：只能指定地圖。
    CONSTRAINT parties_target_ck CHECK (
        CASE type
            WHEN 'TRAINING' THEN target_map_id IS NOT NULL AND target_raid_id IS NULL AND target_custom_name IS NULL
            ELSE target_map_id IS NULL AND (target_raid_id IS NULL) <> (target_custom_name IS NULL)
        END
    ),
    CONSTRAINT parties_title_ck CHECK (char_length(title) BETWEEN 1 AND 64),
    CONSTRAINT parties_note_ck CHECK (char_length(note) <= 500),
    CONSTRAINT parties_target_custom_name_ck CHECK (target_custom_name IS NULL OR char_length(target_custom_name) BETWEEN 1 AND 64),
    CONSTRAINT parties_channel_ck CHECK (channel IS NULL OR channel ~ '^[0-9]{1,4}$'),
    CONSTRAINT parties_password_ck CHECK (requires_password = (password_ciphertext IS NOT NULL)),
    -- 隱藏中才有隱藏原因；閒置提醒階段只屬於閒置隱藏，且閒置隱藏一定有階段。
    CONSTRAINT parties_hidden_ck CHECK ((status = 'HIDDEN') = (hidden_reason IS NOT NULL)),
    CONSTRAINT parties_idle_stage_state_ck CHECK ((COALESCE(hidden_reason, '') = 'IDLE') = (idle_stage IS NOT NULL)),
    -- 已關閉才有關閉原因與時間。
    CONSTRAINT parties_closed_ck CHECK (
        (status = 'CLOSED') = (close_reason IS NOT NULL) AND (status = 'CLOSED') = (closed_at IS NOT NULL)
    ),
    CONSTRAINT parties_revision_ck CHECK (revision >= 1)
);
-- 刪除或更換目標時用外鍵找出使用它的隊伍。
CREATE INDEX parties_target_raid_id_idx ON party.parties (target_raid_id) WHERE target_raid_id IS NOT NULL;
CREATE INDEX parties_target_map_id_idx ON party.parties (target_map_id) WHERE target_map_id IS NOT NULL;

-- 席位：每隊 1–6 格。job_class_ids 是職業 OR 條件（空陣列代表不限）。
-- (id, party_id) 唯一，讓成員與申請的外鍵能保證席位屬於同一支隊伍。
CREATE TABLE party.party_slots (
    id            uuid     NOT NULL,
    party_id      uuid     NOT NULL,
    slot_order    smallint NOT NULL,
    job_class_ids smallint[] NOT NULL,
    min_level     smallint,
    max_level     smallint,
    is_required   boolean  NOT NULL,
    note          text     NOT NULL,
    CONSTRAINT party_slots_pk PRIMARY KEY (id),
    CONSTRAINT party_slots_party_id_fk FOREIGN KEY (party_id) REFERENCES party.parties (id) ON DELETE CASCADE,
    CONSTRAINT party_slots_id_party_uq UNIQUE (id, party_id),
    -- 可延遲到 commit 才檢查，整隊編輯換格、交換順序時不需要暫存順序。
    CONSTRAINT party_slots_party_order_uq UNIQUE (party_id, slot_order) DEFERRABLE INITIALLY DEFERRED,
    CONSTRAINT party_slots_order_ck CHECK (slot_order BETWEEN 1 AND 6),
    CONSTRAINT party_slots_min_level_ck CHECK (min_level IS NULL OR min_level BETWEEN 1 AND 200),
    CONSTRAINT party_slots_max_level_ck CHECK (max_level IS NULL OR max_level BETWEEN 1 AND 200),
    CONSTRAINT party_slots_level_range_ck CHECK (min_level IS NULL OR max_level IS NULL OR min_level <= max_level),
    CONSTRAINT party_slots_note_ck CHECK (char_length(note) <= 500)
);

-- 成員：不刪除、只結束（left_at）。character_id 為 NULL 代表手動佔位。
-- exclusive 表示這筆成員資格佔用活動排他（即時隊伍為 true）。
CREATE TABLE party.party_members (
    id                uuid        NOT NULL,
    party_id          uuid        NOT NULL,
    slot_id           uuid,
    character_id      uuid,
    role              text        NOT NULL,
    exclusive         boolean     NOT NULL,
    placeholder_label text,
    joined_at         timestamptz NOT NULL,
    left_at           timestamptz,
    leave_reason      text,
    CONSTRAINT party_members_pk PRIMARY KEY (id),
    CONSTRAINT party_members_party_id_fk FOREIGN KEY (party_id) REFERENCES party.parties (id) ON DELETE CASCADE,
    -- 席位被刪除時歷史成員只清掉 slot_id，party_id 保留。
    CONSTRAINT party_members_slot_fk FOREIGN KEY (slot_id, party_id) REFERENCES party.party_slots (id, party_id) ON DELETE SET NULL (slot_id),
    CONSTRAINT party_members_character_id_fk FOREIGN KEY (character_id) REFERENCES identity.characters (id) ON DELETE CASCADE,
    CONSTRAINT party_members_role_ck CHECK (role IN ('LEADER', 'MEMBER')),
    CONSTRAINT party_members_leave_reason_ck CHECK (leave_reason IS NULL OR leave_reason IN (
        'LEFT', 'KICKED', 'GUEST_EXPIRED', 'GUILD_LEFT', 'PARTY_CLOSED', 'MERGE_CONFLICT', 'REMOVED_BY_EDIT'
    )),
    CONSTRAINT party_members_left_ck CHECK ((left_at IS NULL) = (leave_reason IS NULL)),
    CONSTRAINT party_members_left_at_ck CHECK (left_at IS NULL OR left_at >= joined_at),
    CONSTRAINT party_members_leader_ck CHECK (role <> 'LEADER' OR character_id IS NOT NULL),
    CONSTRAINT party_members_placeholder_ck CHECK (
        (character_id IS NULL) = (placeholder_label IS NOT NULL)
        AND (placeholder_label IS NULL OR char_length(placeholder_label) BETWEEN 1 AND 20)
    ),
    CONSTRAINT party_members_exclusive_ck CHECK (NOT (exclusive AND character_id IS NULL)),
    -- 還在隊上的成員一定佔著一格。
    CONSTRAINT party_members_slot_ck CHECK (left_at IS NOT NULL OR slot_id IS NOT NULL),
    -- 一格一人；可延遲到 commit，整包編輯的換格與交換不需要暫存順序。
    CONSTRAINT party_members_slot_ex EXCLUDE USING btree (slot_id WITH =) WHERE (left_at IS NULL) DEFERRABLE INITIALLY DEFERRED
);
-- 同一角色不能在同一隊佔兩格。
CREATE UNIQUE INDEX party_members_party_character_uq ON party.party_members (party_id, character_id)
    WHERE left_at IS NULL AND character_id IS NOT NULL;
-- 活動排他：一個角色同時只能在一個即時隊伍。
CREATE UNIQUE INDEX party_members_exclusive_uq ON party.party_members (character_id)
    WHERE left_at IS NULL AND exclusive;
-- 每隊同時只有一位隊長。
CREATE UNIQUE INDEX party_members_leader_uq ON party.party_members (party_id)
    WHERE role = 'LEADER' AND left_at IS NULL;
CREATE INDEX party_members_party_id_idx ON party.party_members (party_id);
-- 角色刪除的連帶刪除與參與歷史查詢。
CREATE INDEX party_members_character_id_idx ON party.party_members (character_id) WHERE character_id IS NOT NULL;
CREATE INDEX party_members_slot_id_idx ON party.party_members (slot_id) WHERE slot_id IS NOT NULL;

-- 申請。decided_by 是審核者角色，系統自動接受或取消時為 NULL。
CREATE TABLE party.party_applications (
    id                uuid        NOT NULL,
    party_id          uuid        NOT NULL,
    character_id      uuid        NOT NULL,
    preferred_slot_id uuid,
    status            text        NOT NULL,
    cancel_reason     text,
    created_at        timestamptz NOT NULL,
    decided_at        timestamptz,
    decided_by        uuid,
    CONSTRAINT party_applications_pk PRIMARY KEY (id),
    CONSTRAINT party_applications_party_id_fk FOREIGN KEY (party_id) REFERENCES party.parties (id) ON DELETE CASCADE,
    CONSTRAINT party_applications_character_id_fk FOREIGN KEY (character_id) REFERENCES identity.characters (id) ON DELETE CASCADE,
    CONSTRAINT party_applications_preferred_slot_fk FOREIGN KEY (preferred_slot_id, party_id) REFERENCES party.party_slots (id, party_id) ON DELETE SET NULL (preferred_slot_id),
    CONSTRAINT party_applications_decided_by_fk FOREIGN KEY (decided_by) REFERENCES identity.characters (id) ON DELETE SET NULL,
    CONSTRAINT party_applications_status_ck CHECK (status IN ('PENDING', 'ACCEPTED', 'REJECTED', 'CANCELLED')),
    CONSTRAINT party_applications_cancel_reason_ck CHECK (cancel_reason IS NULL OR cancel_reason IN (
        'APPLICANT', 'ACCEPTED_ELSEWHERE', 'NO_COMPATIBLE_SLOT', 'PARTY_CLOSED', 'REMOVED_BY_EDIT', 'GUILD_LEFT', 'GUEST_EXPIRED'
    )),
    CONSTRAINT party_applications_pending_ck CHECK ((status = 'PENDING') = (decided_at IS NULL)),
    CONSTRAINT party_applications_cancel_ck CHECK ((status = 'CANCELLED') = (cancel_reason IS NOT NULL))
);
-- 同隊同角色同時只有一筆待審申請。
CREATE UNIQUE INDEX party_applications_pending_uq ON party.party_applications (party_id, character_id)
    WHERE status = 'PENDING';
CREATE INDEX party_applications_party_id_idx ON party.party_applications (party_id);
CREATE INDEX party_applications_character_id_idx ON party.party_applications (character_id);
CREATE INDEX party_applications_preferred_slot_id_idx ON party.party_applications (preferred_slot_id)
    WHERE preferred_slot_id IS NOT NULL;
CREATE INDEX party_applications_decided_by_idx ON party.party_applications (decided_by)
    WHERE decided_by IS NOT NULL;

-- 快速隊伍的 visitor：進入房間但尚未入隊的角色。
CREATE TABLE party.party_visitors (
    party_id          uuid        NOT NULL,
    character_id      uuid        NOT NULL,
    password_verified boolean     NOT NULL,
    entered_at        timestamptz NOT NULL,
    CONSTRAINT party_visitors_pk PRIMARY KEY (party_id, character_id),
    CONSTRAINT party_visitors_party_id_fk FOREIGN KEY (party_id) REFERENCES party.parties (id) ON DELETE CASCADE,
    CONSTRAINT party_visitors_character_id_fk FOREIGN KEY (character_id) REFERENCES identity.characters (id) ON DELETE CASCADE
);
CREATE INDEX party_visitors_character_id_idx ON party.party_visitors (character_id);

-- 密碼驗證成功後的短效檢視授權（只讓帳號檢視詳情，不代表成為成員）。
CREATE TABLE party.party_password_grants (
    party_id   uuid        NOT NULL,
    account_id uuid        NOT NULL,
    granted_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL,
    CONSTRAINT party_password_grants_pk PRIMARY KEY (party_id, account_id),
    CONSTRAINT party_password_grants_party_id_fk FOREIGN KEY (party_id) REFERENCES party.parties (id) ON DELETE CASCADE,
    CONSTRAINT party_password_grants_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT party_password_grants_expiry_ck CHECK (expires_at > granted_at)
);
CREATE INDEX party_password_grants_account_id_idx ON party.party_password_grants (account_id);
-- 過期授權的定期清除。
CREATE INDEX party_password_grants_expires_at_idx ON party.party_password_grants (expires_at);

-- +goose Down
DROP SCHEMA party CASCADE;
