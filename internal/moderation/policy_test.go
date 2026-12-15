// 用途：檢查管理資格、公告狀態變更、公開通知時機與公告和跑馬燈的字數界線。

package moderation

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/kernel/opt"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func TestCanManageContent(t *testing.T) {
	require.ErrorIs(t, canManageContent(principal.Principal{}), apperr.ErrSessionRequired)
	require.ErrorIs(t, canManageContent(principal.Principal{Kind: principal.KindGuest, IsAdmin: true}), apperr.ErrAdminRequired)
	require.ErrorIs(t, canManageContent(principal.Principal{Kind: principal.KindMember}), apperr.ErrAdminRequired)
	require.NoError(t, canManageContent(principal.Principal{Kind: principal.KindMember, IsAdmin: true}))
}

func TestContentBoundaries(t *testing.T) {
	for _, limit := range []int{240, 4000} {
		require.NoError(t, validateContent(strings.Repeat("字", limit), limit))
		for _, bad := range []string{"", "　\n\t\u00a0", "文\x00字", "\xff", strings.Repeat("字", limit) + " "} {
			require.ErrorIs(t, validateContent(bad, limit), ErrInvalid)
		}
	}
}

func TestAnnouncementPublication(t *testing.T) {
	const raw = "  # 測試\n    內容  "
	original, err := (createInput{Content: raw}).values()
	require.NoError(t, err)
	require.Equal(t, announcementValues{Content: raw, Active: true}, original)
	hidden, err := (createInput{Content: raw, Active: opt.Of(false), Pinned: opt.Of(true)}).values()
	require.NoError(t, err)
	require.Equal(t, announcementValues{Content: raw, Pinned: true}, hidden)
	for _, tc := range []struct {
		name      string
		before    announcementValues
		edit      updateInput
		want      announcementValues
		broadcast bool
	}{
		{"unchanged", original, updateInput{Content: opt.Of(raw)}, original, false},
		{"pin", original, updateInput{Pinned: opt.Of(true)}, announcementValues{Content: raw, Active: true, Pinned: true}, true},
		{"edit", original, updateInput{Content: opt.Of("新內容")}, announcementValues{Content: "新內容", Active: true}, true},
		{"disable", original, updateInput{Active: opt.Of(false)}, announcementValues{Content: raw}, true},
		{"draft", hidden, updateInput{Content: opt.Of("草稿"), Pinned: opt.Of(false)}, announcementValues{Content: "草稿"}, false},
		{"enable", hidden, updateInput{Active: opt.Of(true)}, announcementValues{Content: raw, Active: true, Pinned: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.edit.apply(tc.before)
			require.NoError(t, err)
			require.Equal(t, tc.want, got)
			require.Equal(t, tc.broadcast, tc.before.publicChanged(got))
		})
	}
	for _, bad := range []createInput{{Content: raw, Pinned: opt.Null[bool]()}, {Content: raw, Active: opt.Null[bool]()}, {Content: "\n"}} {
		_, err := bad.values()
		require.ErrorIs(t, err, ErrInvalid)
	}
	for _, bad := range []updateInput{{}, {Active: opt.Null[bool]()}, {Pinned: opt.Null[bool]()}, {Content: opt.Null[string]()}, {Content: opt.Of(" \t")}} {
		_, err := bad.apply(original)
		require.ErrorIs(t, err, ErrInvalid)
	}
}
