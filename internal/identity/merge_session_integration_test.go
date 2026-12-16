//go:build integration

// 用途：驗證帳號合併以交易內最新 session 保留目前角色，忽略呼叫端過時的角色快照。

package identity_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/identity"
	"github.com/tian841224/oneshort-backend/internal/identity/discord"
)

func TestAccountMerge_PreservesLatestSessionCharacter(t *testing.T) {
	m, dc, _, _, _ := newDiscordModule(t)
	ctx := t.Context()
	_, source := registerMemberPrincipal(t, m, "LATEST1", "1111", "來源角色")
	sourceAuth, err := m.AuthorizeDiscord(ctx, source, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("latest-source", discord.User{ID: "dc-latest-source"})
	_, err = m.LinkDiscord(ctx, source, identity.LinkDiscordInput{
		Code: "latest-source", State: extractStateFromAuthURL(t, sourceAuth.AuthorizeURL), StateCookie: sourceAuth.StateCookie,
	})
	require.NoError(t, err)

	_, stale := registerMemberPrincipal(t, m, "LATEST2", "2222", "原本角色")
	second, err := m.CreateCharacter(ctx, stale, identity.CreateCharacterInput{
		Code: "LATEST3", Name: "目前角色", JobClassID: 0, Level: 50,
	})
	require.NoError(t, err)
	targetAuth, err := m.AuthorizeDiscord(ctx, stale, identity.DiscordIntentLink)
	require.NoError(t, err)
	dc.SetUser("latest-target", discord.User{ID: "dc-latest-source"})
	preview, err := m.LinkDiscord(ctx, stale, identity.LinkDiscordInput{
		Code: "latest-target", State: extractStateFromAuthURL(t, targetAuth.AuthorizeURL), StateCookie: targetAuth.StateCookie,
	})
	require.NoError(t, err)
	require.NotNil(t, preview.MergePreview)
	require.NotNil(t, preview.MergePreview.MergeToken)
	_, err = m.SwitchSessionCharacter(ctx, stale, second.ID)
	require.NoError(t, err)

	merged, err := m.ConfirmAccountMerge(ctx, stale, identity.ConfirmAccountMergeInput{MergeToken: *preview.MergePreview.MergeToken})
	require.NoError(t, err)
	require.NotNil(t, merged.Character)
	require.Equal(t, second.ID, merged.Character.ID)
	fresh, err := m.Resolve(ctx, merged.Token)
	require.NoError(t, err)
	require.Equal(t, second.ID, fresh.CharacterID)
}
