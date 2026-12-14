-- 用途：建立公會配對用的 BOSS 設定、角色偏好與每週參與確認資料表。
-- 時間欄位不設預設值，一律由程式以注入的 clock 寫入。

-- +goose Up
CREATE TABLE guild.guild_boss_configs (
    guild_id       uuid        NOT NULL,
    raid_target_id uuid        NOT NULL,
    max_members    smallint    NOT NULL,
    min_level      smallint    NOT NULL,
    job_slots      jsonb       NOT NULL,
    enabled        boolean     NOT NULL,
    updated_at     timestamptz NOT NULL,
    CONSTRAINT guild_boss_configs_pk PRIMARY KEY (guild_id, raid_target_id),
    CONSTRAINT guild_boss_configs_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE CASCADE,
    CONSTRAINT guild_boss_configs_raid_target_id_fk FOREIGN KEY (raid_target_id) REFERENCES catalog.raid_targets (id) ON DELETE RESTRICT,
    CONSTRAINT guild_boss_configs_max_members_ck CHECK (max_members BETWEEN 1 AND 6),
    CONSTRAINT guild_boss_configs_min_level_ck CHECK (min_level BETWEEN 1 AND 200),
    CONSTRAINT guild_boss_configs_job_slots_ck CHECK (jsonb_typeof(job_slots) = 'array')
);
CREATE INDEX guild_boss_configs_raid_target_id_idx ON guild.guild_boss_configs (raid_target_id);

CREATE TABLE guild.guild_member_preferences (
    guild_id      uuid        NOT NULL,
    character_id  uuid        NOT NULL,
    boss_ids      uuid[]      NOT NULL,
    time_slots    bit(336)    NOT NULL,
    auto_schedule boolean     NOT NULL,
    updated_at    timestamptz NOT NULL,
    CONSTRAINT guild_member_preferences_pk PRIMARY KEY (guild_id, character_id),
    CONSTRAINT guild_member_preferences_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE CASCADE,
    CONSTRAINT guild_member_preferences_character_id_fk FOREIGN KEY (character_id) REFERENCES identity.characters (id) ON DELETE CASCADE,
    CONSTRAINT guild_member_preferences_boss_ids_ck CHECK (array_ndims(boss_ids) = 1 AND cardinality(boss_ids) >= 1 AND array_position(boss_ids, NULL) IS NULL),
    CONSTRAINT guild_member_preferences_time_slots_ck CHECK (bit_count(time_slots) > 0)
);
CREATE INDEX guild_member_preferences_character_id_idx ON guild.guild_member_preferences (character_id);

CREATE TABLE guild.guild_weekly_participations (
    guild_id     uuid        NOT NULL,
    character_id uuid        NOT NULL,
    cycle_start  timestamptz NOT NULL,
    confirmed_at timestamptz NOT NULL,
    CONSTRAINT guild_weekly_participations_pk PRIMARY KEY (guild_id, character_id, cycle_start),
    CONSTRAINT guild_weekly_participations_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE CASCADE,
    CONSTRAINT guild_weekly_participations_character_id_fk FOREIGN KEY (character_id) REFERENCES identity.characters (id) ON DELETE CASCADE,
    CONSTRAINT guild_weekly_participations_cycle_start_ck CHECK (EXTRACT(ISODOW FROM cycle_start AT TIME ZONE 'Asia/Taipei') = 1 AND (cycle_start AT TIME ZONE 'Asia/Taipei')::time = TIME '00:00:00')
);
CREATE INDEX guild_weekly_participations_character_id_idx ON guild.guild_weekly_participations (character_id);
CREATE INDEX guild_weekly_participations_cycle_idx ON guild.guild_weekly_participations (guild_id, cycle_start);

-- +goose Down
DROP TABLE guild.guild_weekly_participations;
DROP TABLE guild.guild_member_preferences;
DROP TABLE guild.guild_boss_configs;
