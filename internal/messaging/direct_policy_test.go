// 用途：驗證私訊參與資格與離開後的讀寫範圍。
package messaging

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/platform/principal"
)

func TestDirectLeavePolicy(t *testing.T) {
	for _, tc := range []struct {
		name           string
		side           directSide
		member, change bool
		want           error
	}{
		{"非參與者", directSide{}, false, false, ErrDirectNotFound},
		{"主動離開", directSide{}, true, true, nil},
		{"對方已離開", directSide{peerLeft: true}, true, true, nil},
		{"重複離開", directSide{left: true}, true, false, nil},
		{"兩人都離開", directSide{left: true, peerLeft: true}, true, false, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			change, err := canLeaveDirect(tc.side, tc.member)
			require.ErrorIs(t, err, tc.want)
			require.Equal(t, tc.change, change)
		})
	}
}

func TestDirectAccess(t *testing.T) {
	a, b := uuid.New(), uuid.New()
	for _, tc := range []struct {
		name   string
		caller principal.Principal
		peer   uuid.UUID
		want   error
	}{
		{"匿名", principal.Principal{}, b, apperr.ErrSessionRequired},
		{"沒有目前角色", principal.Principal{Kind: principal.KindMember, AccountID: a}, b, apperr.ErrValidation},
		{"自己", principal.Principal{Kind: principal.KindMember, AccountID: a, CharacterID: uuid.New()}, a, apperr.ErrValidation},
		{"會員", principal.Principal{Kind: principal.KindMember, AccountID: a, CharacterID: uuid.New()}, b, nil},
		{"訪客", principal.Principal{Kind: principal.KindGuest, AccountID: a, CharacterID: uuid.New()}, b, nil},
	} {
		t.Run(tc.name, func(t *testing.T) { require.ErrorIs(t, canOpenDirect(tc.caller, tc.peer), tc.want) })
	}
	for _, tc := range []struct {
		name       string
		side       directSide
		member     bool
		read, send error
	}{
		{"非參與者", directSide{}, false, ErrDirectNotFound, ErrDirectNotFound},
		{"雙方仍在", directSide{}, true, nil, nil},
		{"對方退出", directSide{peerLeft: true}, true, nil, ErrDirectClosed},
		{"自己退出", directSide{left: true}, true, ErrDirectNotFound, ErrDirectClosed},
		{"雙方退出", directSide{left: true, peerLeft: true}, true, ErrDirectNotFound, ErrDirectClosed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.ErrorIs(t, canUseDirect(tc.side, tc.member, false), tc.read)
			require.ErrorIs(t, canUseDirect(tc.side, tc.member, true), tc.send)
		})
	}
}
