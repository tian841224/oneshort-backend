-- 用途：記錄因隊伍設定變動而取消的待審申請。
-- +goose Up
ALTER TABLE party.party_applications DROP CONSTRAINT party_applications_cancel_reason_ck,
    ADD CONSTRAINT party_applications_cancel_reason_ck CHECK (cancel_reason IS NULL OR cancel_reason IN (
        'APPLICANT', 'ACCEPTED_ELSEWHERE', 'NO_COMPATIBLE_SLOT', 'PARTY_CLOSED', 'REMOVED_BY_EDIT', 'GUILD_LEFT', 'GUEST_EXPIRED', 'SETTINGS_CHANGED'
    ));

-- +goose Down
-- 還原時將設定異動歸入既有的編輯移除原因。
UPDATE party.party_applications SET cancel_reason='REMOVED_BY_EDIT' WHERE cancel_reason='SETTINGS_CHANGED';
ALTER TABLE party.party_applications DROP CONSTRAINT party_applications_cancel_reason_ck,
    ADD CONSTRAINT party_applications_cancel_reason_ck CHECK (cancel_reason IS NULL OR cancel_reason IN (
        'APPLICANT', 'ACCEPTED_ELSEWHERE', 'NO_COMPATIBLE_SLOT', 'PARTY_CLOSED', 'REMOVED_BY_EDIT', 'GUILD_LEFT', 'GUEST_EXPIRED'
    ));
