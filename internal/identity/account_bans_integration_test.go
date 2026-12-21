//go:build integration

// 用途：即使登入仍在，Discord 綁定和解除綁定都必須重查平台帳號封禁。

package identity_test

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestAccountBan_BlocksDiscordChanges(t *testing.T) {
	m, dc, pool, clk, broadcast := newDiscordModule(t)
	ctx := t.Context()
	_, unlinked := registerMemberPrincipal(t, m, "ACCTONE", "1234", "甲")
	_, linked := registerMemberPrincipal(t, m, "ACCTTWO", "1234", "乙")
	link := banLinkInput(t, m, dc, unlinked, "201")
	_, err := m.LinkDiscord(ctx, linked, banLinkInput(t, m, dc, linked, "202"))
	require.NoError(t, err)
	for _, id := range []uuid.UUID{unlinked.AccountID, linked.AccountID} {
		_, err = pool.Exec(ctx, `INSERT INTO identity.bans(id,provider,account_id,created_at)
			VALUES ($1,'ACCOUNT',$2,$3)`, uuid.New(), id, clk.Now())
		require.NoError(t, err)
	}
	_, err = m.LinkDiscord(ctx, unlinked, link)
	testkit.RequireCode(t, err, identity.ErrAccountBanned.Code)
	testkit.RequireCode(t, m.UnlinkDiscord(ctx, linked), identity.ErrAccountBanned.Code)
	var subjects []string
	require.NoError(t, pool.QueryRow(ctx, `SELECT array_agg(subject ORDER BY subject) FROM identity.auth_identities`).Scan(&subjects))
	require.Equal(t, []string{"202"}, subjects)
	require.ElementsMatch(t, []uuid.UUID{unlinked.SessionID, linked.SessionID}, broadcast.sessions())
}
