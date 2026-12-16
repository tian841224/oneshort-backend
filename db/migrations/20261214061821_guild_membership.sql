-- 用途：保存入會申請、提供公會成員資格與角色顯示順序，支援成員和申請列表。

-- +goose Up
CREATE TABLE guild.guild_join_requests (
    id         uuid        NOT NULL,
    guild_id   uuid        NOT NULL,
    account_id uuid        NOT NULL,
    status     text        NOT NULL,
    reason     text,
    created_at timestamptz NOT NULL,
    decided_by uuid,
    decided_at timestamptz,
    CONSTRAINT guild_join_requests_pk PRIMARY KEY (id),
    CONSTRAINT guild_join_requests_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE CASCADE,
    CONSTRAINT guild_join_requests_account_id_fk FOREIGN KEY (account_id) REFERENCES identity.accounts (id) ON DELETE CASCADE,
    CONSTRAINT guild_join_requests_decided_by_fk FOREIGN KEY (decided_by) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT guild_join_requests_status_ck CHECK (status IN ('PENDING', 'ACCEPTED', 'REJECTED', 'CANCELLED')),
    CONSTRAINT guild_join_requests_reason_ck CHECK (
        reason IS NULL OR (status = 'REJECTED' AND char_length(reason) <= 500)
    ),
    CONSTRAINT guild_join_requests_decision_ck CHECK (
        (status = 'PENDING') = (decided_at IS NULL)
        AND (decided_at IS NULL OR decided_at >= created_at)
        AND (decided_by IS NULL OR status IN ('ACCEPTED', 'REJECTED'))
    )
);
CREATE UNIQUE INDEX guild_join_requests_pending_uq ON guild.guild_join_requests (guild_id, account_id)
    WHERE status = 'PENDING';
CREATE INDEX guild_join_requests_pending_idx ON guild.guild_join_requests (guild_id, created_at DESC, id DESC)
    WHERE status = 'PENDING';
CREATE INDEX guild_join_requests_guild_idx ON guild.guild_join_requests (guild_id);
CREATE INDEX guild_join_requests_account_idx ON guild.guild_join_requests (account_id);
CREATE INDEX guild_join_requests_decided_by_idx ON guild.guild_join_requests (decided_by) WHERE decided_by IS NOT NULL;

CREATE INDEX guild_members_list_idx ON guild.guild_members (guild_id, joined_at DESC, account_id DESC);
CREATE INDEX guild_members_mine_idx ON guild.guild_members (account_id, joined_at DESC, guild_id DESC);
DROP INDEX guild.guild_members_account_id_idx;

-- 沒有角色的會員仍可管理公會，帳號種類不能從目前角色推斷。
CREATE VIEW identity.member_accounts_v AS
SELECT id FROM identity.accounts WHERE kind = 'MEMBER';

CREATE VIEW guild.active_members_v AS
SELECT gm.guild_id, gm.account_id, gm.role
FROM guild.guild_members AS gm
JOIN guild.guilds AS g ON g.id = gm.guild_id
JOIN identity.member_accounts_v AS a ON a.id = gm.account_id
WHERE g.is_active;

-- 主要角色及等級相同時，以建立時間決定顯示名稱。
CREATE OR REPLACE VIEW identity.character_profiles_v AS
SELECT c.id, c.account_id, a.kind AS account_kind, c.name, c.code,
       c.job_class_id, c.level, c.is_primary, c.deleted_at, c.created_at
FROM identity.characters c
JOIN identity.accounts a ON a.id = c.account_id;

-- +goose Down
-- PostgreSQL 不能直接刪除檢視欄位，需連同引用它的訪客活動檢視一起還原。
DROP VIEW party.guest_activity_v;
DROP VIEW identity.character_profiles_v;
CREATE VIEW identity.character_profiles_v AS
SELECT c.id, c.account_id, a.kind AS account_kind, c.name, c.code,
       c.job_class_id, c.level, c.is_primary, c.deleted_at
FROM identity.characters c
JOIN identity.accounts a ON a.id = c.account_id;

CREATE VIEW party.guest_activity_v AS
SELECT c.account_id, a.party_id
FROM identity.character_profiles_v AS c
CROSS JOIN LATERAL (
    SELECT party_id FROM party.party_members WHERE character_id = c.id AND left_at IS NULL
    UNION ALL
    SELECT party_id FROM party.party_applications WHERE character_id = c.id AND status = 'PENDING'
    UNION ALL
    SELECT party_id FROM party.party_visitors WHERE character_id = c.id
    UNION ALL
    SELECT party_id FROM party.party_password_grants WHERE account_id = c.account_id
) AS a
WHERE c.account_kind = 'GUEST';

DROP VIEW guild.active_members_v;
DROP VIEW identity.member_accounts_v;
CREATE INDEX guild_members_account_id_idx ON guild.guild_members (account_id);
DROP INDEX guild.guild_members_mine_idx;
DROP INDEX guild.guild_members_list_idx;
DROP TABLE guild.guild_join_requests;
