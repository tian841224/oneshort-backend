-- Baseline: platform infrastructure and the catalog module.
-- Later phases add their own schemas in new migrations (docs/roadmap.md).
-- Constraint names: <table>_<columns>_<pk|fk|uq|ck|ex|idx> (docs/framework/04 §2).

-- +goose Up

-- platform ---------------------------------------------------------------
CREATE SCHEMA platform;

-- One row per cron job firing; the unique key makes each firing run at most once
-- and lets a restarted worker detect missed firings (docs/framework/06 §4).
CREATE TABLE platform.job_runs (
    job           text        NOT NULL,
    scheduled_for timestamptz NOT NULL,
    started_at    timestamptz NOT NULL,
    finished_at   timestamptz,
    status        text        NOT NULL,
    error         text,
    CONSTRAINT job_runs_pk PRIMARY KEY (job, scheduled_for),
    CONSTRAINT job_runs_status_ck CHECK (status IN ('RUNNING', 'SUCCEEDED', 'FAILED'))
);

-- catalog (read-only reference data, filled by `oneshort seed-catalog`) ---
CREATE SCHEMA catalog;

CREATE TABLE catalog.job_classes (
    id   smallint NOT NULL,
    name text     NOT NULL,
    CONSTRAINT job_classes_pk PRIMARY KEY (id),
    CONSTRAINT job_classes_name_ck CHECK (char_length(name) BETWEEN 1 AND 32)
);

-- id is a stable catalog-assigned id (seed order, same numbering as the old SERIAL id);
-- game_map_id is the in-game id and is NOT unique (the source data reuses some ids
-- across regions). code is the 5-digit display code kept from the old system.
CREATE TABLE catalog.maps (
    id          integer NOT NULL,
    game_map_id integer NOT NULL,
    code        text    NOT NULL,
    region      text    NOT NULL,
    name        text    NOT NULL,
    is_hidden   boolean NOT NULL DEFAULT false,
    sort_order  integer NOT NULL,
    CONSTRAINT maps_pk PRIMARY KEY (id),
    CONSTRAINT maps_code_uq UNIQUE (code),
    CONSTRAINT maps_code_ck CHECK (code ~ '^[0-9]{5}$'),
    CONSTRAINT maps_region_ck CHECK (char_length(region) BETWEEN 1 AND 64),
    CONSTRAINT maps_name_ck CHECK (char_length(name) BETWEEN 1 AND 64)
);
CREATE INDEX maps_sort_order_idx ON catalog.maps (sort_order);

-- BOSS and GROUP party targets (old raid_boss_options). Names are unique across kinds
-- because parties may resolve a target by name.
CREATE TABLE catalog.raid_targets (
    id         uuid     NOT NULL,
    kind       text     NOT NULL,
    name       text     NOT NULL,
    is_enabled boolean  NOT NULL DEFAULT true,
    sort_order smallint NOT NULL,
    CONSTRAINT raid_targets_pk PRIMARY KEY (id),
    CONSTRAINT raid_targets_name_uq UNIQUE (name),
    CONSTRAINT raid_targets_kind_ck CHECK (kind IN ('BOSS', 'GROUP')),
    CONSTRAINT raid_targets_name_ck CHECK (char_length(name) BETWEEN 1 AND 64)
);
CREATE INDEX raid_targets_kind_sort_order_idx ON catalog.raid_targets (kind, sort_order);

-- Published read views: the only catalog objects other modules may JOIN.
CREATE VIEW catalog.job_classes_v AS
    SELECT id, name FROM catalog.job_classes;
CREATE VIEW catalog.maps_v AS
    SELECT id, game_map_id, code, region, name, is_hidden, sort_order FROM catalog.maps;
CREATE VIEW catalog.raid_targets_v AS
    SELECT id, kind, name, is_enabled, sort_order FROM catalog.raid_targets;

-- +goose Down
DROP SCHEMA catalog CASCADE;
DROP SCHEMA platform CASCADE;
