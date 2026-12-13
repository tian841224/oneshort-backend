// 用途：驗證訪客登入時，合併帳號的即時席位與可保留的待審申請。

package domain_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/party/domain"
)

func TestGuestActivityPlan(t *testing.T) {
	first, other := uuid.New(), uuid.New()
	for _, tc := range []struct {
		name    string
		member  []uuid.UUID
		guest   uuid.UUID
		adopted bool
		remove  bool
		cancel  []uuid.UUID
	}{
		{"都沒有席位", nil, uuid.Nil, false, false, nil},
		{"會員有席位，訪客還在待審", []uuid.UUID{first}, uuid.Nil, false, false, []uuid.UUID{other}},
		{"收養角色保留席位", nil, other, true, false, []uuid.UUID{first}},
		{"同隊多角", []uuid.UUID{first, first}, first, true, false, []uuid.UUID{other}},
		{"收養也不能跨隊", []uuid.UUID{first}, other, true, true, []uuid.UUID{other}},
		{"合併時會員優先", []uuid.UUID{first}, other, false, true, []uuid.UUID{other}},
		{"既有跨隊席位不再增加佔用", []uuid.UUID{first, other}, other, true, true, []uuid.UUID{first, other}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := domain.PlanGuestActivity(tc.member, tc.guest, tc.adopted, []uuid.UUID{first, other})
			require.Equal(t, tc.remove, plan.RemoveGuest)
			require.Equal(t, tc.cancel, plan.CancelAt)
		})
	}
}
