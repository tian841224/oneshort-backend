-- 用途：記住各組示範資料對應的隊伍，改名、隱藏或調整開始時間後仍能辨認。

-- +goose Up
CREATE TABLE party.demo_parties (
    sample   text NOT NULL,
    party_id uuid NOT NULL,
    CONSTRAINT demo_parties_pk PRIMARY KEY (sample),
    CONSTRAINT demo_parties_sample_ck CHECK (sample IN ('QUICK', 'SCHEDULED')),
    CONSTRAINT demo_parties_party_id_uq UNIQUE (party_id),
    CONSTRAINT demo_parties_party_id_fk FOREIGN KEY (party_id) REFERENCES party.parties (id) ON DELETE CASCADE
);

-- +goose Down
DROP TABLE party.demo_parties;
