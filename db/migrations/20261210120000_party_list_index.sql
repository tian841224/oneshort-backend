-- 用途：公開隊伍列表的 keyset 分頁索引。列表固定以 (created_at, id) 降序分頁，
-- 只列公開、招募中或已滿員的隊伍，所以用部分索引直接依排序順序讀取；
-- 若改用 (scope, status, timing, type, created_at)，status 取兩個值時無法依 created_at 排序。

-- +goose Up
CREATE INDEX parties_public_list_idx ON party.parties (created_at DESC, id DESC)
    WHERE scope = 'PUBLIC' AND status IN ('RECRUITING', 'ACTIVE');

-- +goose Down
DROP INDEX party.parties_public_list_idx;
