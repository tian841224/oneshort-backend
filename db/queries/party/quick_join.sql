-- 用途：依大廳篩選與目前角色選出入席順序，取得隊伍鎖後以同一份條件重驗該房。

-- name: ListQuickJoinCandidates :many
SELECT p.id
FROM party.parties AS p
LEFT JOIN catalog.raid_targets_v AS rt ON rt.id = p.target_raid_id
LEFT JOIN catalog.maps_v AS mp ON mp.id = p.target_map_id
JOIN LATERAL (
    SELECT count(m.id) AS members,
           count(*) FILTER (WHERE m.id IS NULL AND s.is_open) AS vacancies
    FROM party.party_slots AS s
    LEFT JOIN party.party_members AS m ON m.party_id = p.id AND m.slot_id = s.id AND m.left_at IS NULL
    WHERE s.party_id = p.id
    HAVING bool_or(m.id IS NULL AND s.is_open
                   AND (cardinality(s.job_class_ids) = 0 OR sqlc.arg(character_job)::smallint = ANY (s.job_class_ids))
                   AND (s.min_level IS NULL OR s.min_level <= sqlc.arg(character_level)::smallint)
                   AND (s.max_level IS NULL OR s.max_level >= sqlc.arg(character_level)::smallint))
       AND bool_or(m.id IS NULL AND s.is_open
                   AND (sqlc.narg(job_class_id)::smallint IS NULL OR cardinality(s.job_class_ids) = 0 OR sqlc.narg(job_class_id)::smallint = ANY (s.job_class_ids))
                   AND (sqlc.narg(level)::smallint IS NULL OR (
                        (s.min_level IS NULL OR s.min_level <= sqlc.narg(level)::smallint)
                        AND (s.max_level IS NULL OR s.max_level >= sqlc.narg(level)::smallint))))
) AS seats ON true
WHERE p.scope = 'PUBLIC' AND p.timing = 'IMMEDIATE' AND p.status IN ('RECRUITING', 'ACTIVE')
  AND NOT p.requires_approval AND NOT p.requires_password
  AND (p.allow_unlinked OR sqlc.arg(linked)::boolean)
  AND (sqlc.narg(party_id)::uuid IS NULL OR p.id = sqlc.narg(party_id)::uuid)
  AND (sqlc.narg(status)::text IS NULL OR p.status = sqlc.narg(status)::text)
  AND (sqlc.narg(kind)::text IS NULL OR p.kind = sqlc.narg(kind)::text)
  AND (sqlc.narg(type)::text IS NULL OR p.type = sqlc.narg(type)::text)
  AND (sqlc.narg(target_name)::text IS NULL OR COALESCE(rt.name, mp.name, p.target_custom_name) = sqlc.narg(target_name)::text)
  -- 呼叫帳號被這支隊伍踢出達上限時不列入候選，免得逐一上鎖後才被拒絕。
  AND NOT EXISTS (
      SELECT 1 FROM party.party_members AS k
      JOIN identity.character_profiles_v AS kc ON kc.id = k.character_id
      WHERE k.party_id = p.id AND kc.account_id = sqlc.arg(account_id)::uuid AND k.leave_reason = 'KICKED'
      HAVING count(*) >= sqlc.arg(kick_limit)::bigint
  )
ORDER BY seats.members DESC, seats.vacancies, p.created_at, p.id
-- 只依序嘗試排名最前的幾間，避免候選很多時逐一上鎖拖長交易。
LIMIT 10;

-- 在角色鎖之後設立儲存點。換房前撤回整組隊伍鎖，讓下一次仍能依主鍵升序取得鎖。
-- name: SaveQuickJoinLocks :exec
SAVEPOINT quick_join;

-- name: ResetQuickJoinLocks :exec
ROLLBACK TO SAVEPOINT quick_join;
