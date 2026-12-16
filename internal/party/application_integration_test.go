//go:build integration

// 用途：直接驗證資料庫查詢以隊伍與申請兩個 ID 限定範圍。

package party_test

import (
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/sqlcgen"
	"github.com/tian841224/oneshort-backend/internal/platform/db"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestApplicationQueryRequiresParent(t *testing.T) {
	ctx := t.Context()
	pool := testkit.NewDB(t)
	q := sqlcgen.New(pool)
	a, b, app, character, slot := uuid.New(), uuid.New(), uuid.New(), uuid.New(), uuid.New()
	now := time.Date(2026, 12, 13, 0, 0, 0, 0, time.UTC)
	_, err := pool.Exec(ctx, `INSERT INTO catalog.job_classes (id,name) VALUES (100,'戰士')`)
	require.NoError(t, err)
	account := uuid.New()
	_, err = pool.Exec(ctx, `INSERT INTO identity.accounts(id,kind,created_at) VALUES ($1,'GUEST',$2)`, account, now)
	require.NoError(t, err)
	_, err = pool.Exec(ctx, `INSERT INTO identity.characters (id,account_id,name,job_class_id,level,is_primary,created_at,updated_at)
 VALUES ($1,$2,'訪客',100,60,true,$3,$3)`, character, account, now)
	require.NoError(t, err)
	for _, id := range []uuid.UUID{a, b} {
		_, err = pool.Exec(ctx, `INSERT INTO party.parties
 (id,kind,scope,timing,type,target_custom_name,title,note,requires_password,requires_approval,allow_unlinked,show_channel_on_card,status,last_activity_at,active_until,revision,created_at,updated_at)
 VALUES ($1,'STANDARD','PUBLIC','IMMEDIATE','BOSS','測試','招募','',false,true,true,false,'RECRUITING',$2,$3,1,$2,$2)`, id, now, now.Add(time.Hour))
		require.NoError(t, err)
	}
	require.NoError(t, q.InsertSlot(ctx, sqlcgen.InsertSlotParams{ID: slot, PartyID: b, SlotOrder: 1, JobClassIds: []int16{}}))
	require.NoError(t, q.InsertApplication(ctx, sqlcgen.InsertApplicationParams{ID: app, PartyID: b, CharacterID: character, PreferredSlotID: &slot, CreatedAt: now}))
	_, err = q.GetApplication(ctx, sqlcgen.GetApplicationParams{PartyID: a, ID: app})
	require.True(t, db.IsNoRows(err))
	n, err := q.DecideApplication(ctx, sqlcgen.DecideApplicationParams{PartyID: a, ID: app, Status: "REJECTED", DecidedAt: &now})
	require.NoError(t, err)
	require.Zero(t, n)
	reason := "APPLICANT"
	n, err = q.CancelApplication(ctx, sqlcgen.CancelApplicationParams{PartyID: a, ID: app, CancelReason: &reason, DecidedAt: &now})
	require.NoError(t, err)
	require.Zero(t, n)
	require.NoError(t, q.RepointApplication(ctx, sqlcgen.RepointApplicationParams{PartyID: a, ID: app, PreferredSlotID: nil}))
	got, err := q.GetApplication(ctx, sqlcgen.GetApplicationParams{PartyID: b, ID: app})
	require.NoError(t, err)
	require.Equal(t, "PENDING", got.Status)
	require.Equal(t, &slot, got.PreferredSlotID)
}
