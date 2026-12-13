-- 用途：鎖定現有示範隊伍，補建缺少的範例後記住新隊伍 ID。

-- name: GetDemoPartiesForUpdate :many
SELECT d.sample, p.status
FROM party.demo_parties AS d
JOIN party.parties AS p ON p.id = d.party_id
ORDER BY p.id
FOR UPDATE OF p;

-- name: UpsertDemoParty :exec
INSERT INTO party.demo_parties (sample, party_id) VALUES (sqlc.arg(sample), sqlc.arg(party_id))
ON CONFLICT ON CONSTRAINT demo_parties_pk DO UPDATE SET party_id = EXCLUDED.party_id;
