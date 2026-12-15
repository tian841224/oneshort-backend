-- 用途：保存配對草案、已生成的隊伍與排程處理結果，並讓同一公會共用 Discord 綁定要求。

-- +goose Up
ALTER TABLE guild.guilds ADD COLUMN require_discord boolean NOT NULL DEFAULT false;

CREATE TABLE guild.guild_match_runs (
    id           uuid        NOT NULL,
    guild_id     uuid        NOT NULL,
    cycle_start  timestamptz NOT NULL,
    mode         text        NOT NULL,
    status       text        NOT NULL,
    plan         jsonb       NOT NULL,
    revision     integer     NOT NULL,
    created_by   uuid,
    created_at   timestamptz NOT NULL,
    generated_at timestamptz,
    CONSTRAINT guild_match_runs_pk PRIMARY KEY (id),
    CONSTRAINT guild_match_runs_guild_run_uq UNIQUE (guild_id, id),
    CONSTRAINT guild_match_runs_guild_id_fk FOREIGN KEY (guild_id) REFERENCES guild.guilds (id) ON DELETE CASCADE,
    CONSTRAINT guild_match_runs_created_by_fk FOREIGN KEY (created_by) REFERENCES identity.accounts (id) ON DELETE SET NULL,
    CONSTRAINT guild_match_runs_cycle_start_ck CHECK (
        EXTRACT(ISODOW FROM cycle_start AT TIME ZONE 'Asia/Taipei') = 1
        AND (cycle_start AT TIME ZONE 'Asia/Taipei')::time = TIME '00:00:00'
    ),
    CONSTRAINT guild_match_runs_mode_ck CHECK (mode IN ('MANUAL', 'SCHEDULED')),
    CONSTRAINT guild_match_runs_status_ck CHECK (status IN ('DRAFT', 'GENERATED', 'CANCELLED')),
    CONSTRAINT guild_match_runs_scheduled_ck CHECK (mode <> 'SCHEDULED' OR (status <> 'DRAFT' AND created_by IS NULL)),
    CONSTRAINT guild_match_runs_revision_ck CHECK (revision > 0),
    CONSTRAINT guild_match_runs_generated_at_ck CHECK (
        (status = 'GENERATED') = (generated_at IS NOT NULL) AND generated_at >= created_at
    ),
    CONSTRAINT guild_match_runs_plan_ck CHECK (
        jsonb_typeof(plan) = 'object' AND plan ? 'parties' AND jsonb_typeof(plan->'parties') = 'array'
        AND (status = 'CANCELLED' OR plan->'parties' <> '[]'::jsonb)
    )
);
CREATE INDEX guild_match_runs_guild_cycle_idx ON guild.guild_match_runs (guild_id, cycle_start);
CREATE INDEX guild_match_runs_created_by_idx ON guild.guild_match_runs (created_by) WHERE created_by IS NOT NULL;
CREATE UNIQUE INDEX guild_match_runs_draft_uq ON guild.guild_match_runs (guild_id, cycle_start) WHERE status = 'DRAFT';
-- 排程即使沒有成團或因現有草案跳過，也要能辨識該公會已處理完畢。
CREATE UNIQUE INDEX guild_match_runs_scheduled_uq ON guild.guild_match_runs (guild_id, cycle_start) WHERE mode = 'SCHEDULED';
CREATE INDEX guild_match_runs_history_idx ON guild.guild_match_runs (guild_id, generated_at DESC, id DESC) WHERE status = 'GENERATED';

ALTER TABLE party.parties
    ADD COLUMN generated_by_match_run_id uuid,
    -- 批次 ID 放在首欄，讓來源批次與隊伍對照的外鍵檢查共用索引。
    ADD CONSTRAINT parties_match_run_id_uq UNIQUE (generated_by_match_run_id, id),
    ADD CONSTRAINT parties_generated_by_match_run_id_fk FOREIGN KEY (guild_id, generated_by_match_run_id) REFERENCES guild.guild_match_runs (guild_id, id) ON DELETE RESTRICT,
    ADD CONSTRAINT parties_match_scope_ck CHECK (generated_by_match_run_id IS NULL OR scope = 'GUILD');
CREATE INDEX parties_guild_boss_schedule_idx ON party.parties (guild_id, scheduled_at, id)
    WHERE scope = 'GUILD' AND timing = 'SCHEDULED' AND type = 'BOSS' AND status IN ('RECRUITING', 'ACTIVE');

CREATE TABLE guild.guild_match_run_parties (
    run_id      uuid    NOT NULL,
    party_index integer NOT NULL,
    party_id    uuid    NOT NULL,
    CONSTRAINT guild_match_run_parties_pk PRIMARY KEY (run_id, party_index),
    CONSTRAINT guild_match_run_parties_party_id_uq UNIQUE (party_id),
    CONSTRAINT guild_match_run_parties_party_index_ck CHECK (party_index >= 0),
    CONSTRAINT guild_match_run_parties_run_id_fk FOREIGN KEY (run_id) REFERENCES guild.guild_match_runs (id) ON DELETE CASCADE,
    CONSTRAINT guild_match_run_parties_party_id_fk FOREIGN KEY (party_id, run_id) REFERENCES party.parties (id, generated_by_match_run_id) ON DELETE RESTRICT
);

-- +goose Down
DROP TABLE guild.guild_match_run_parties;
DROP INDEX party.parties_guild_boss_schedule_idx;
ALTER TABLE party.parties DROP COLUMN generated_by_match_run_id;
DROP TABLE guild.guild_match_runs;
ALTER TABLE guild.guilds DROP COLUMN require_discord;
