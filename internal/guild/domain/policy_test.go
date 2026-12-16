// 用途：驗證 guild domain 的授權政策（建立、更新、解散與公會即時房間訂閱），涵蓋全部角色與邊界。

package domain_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/platform/apperr"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestPolicy_CanCreate(t *testing.T) {
	cases := map[string]struct {
		actor    domain.Actor
		wantCode string
	}{
		"匿名不可建立": {
			actor:    domain.Actor{},
			wantCode: apperr.CodeAccessSessionRequired,
		},
		"訪客不可建立": {
			actor:    domain.Actor{HasSession: true, IsMemberAccount: false},
			wantCode: apperr.CodeAccessMemberRequired,
		},
		"一般會員可建立": {
			actor: domain.Actor{HasSession: true, IsMemberAccount: true},
		},
		"管理員可建立": {
			actor: domain.Actor{HasSession: true, IsMemberAccount: true, IsAdmin: true},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			err := domain.CanCreate(tc.actor)
			if tc.wantCode == "" {
				require.NoError(t, err)
				return
			}
			testkit.RequireCode(t, err, tc.wantCode)
		})
	}
}

func TestPolicy_CanManageGuild(t *testing.T) {
	memberActor := domain.Actor{HasSession: true, IsMemberAccount: true}
	adminActor := domain.Actor{HasSession: true, IsMemberAccount: true, IsAdmin: true}
	guestActor := domain.Actor{HasSession: true, IsMemberAccount: false}

	cases := map[string]struct {
		actor    domain.Actor
		isActive bool
		role     domain.Role
		wantCode string
	}{
		"匿名不可更新或解散": {
			actor:    domain.Actor{},
			isActive: true,
			wantCode: apperr.CodeAccessSessionRequired,
		},
		"訪客不可更新或解散": {
			actor:    guestActor,
			isActive: true,
			wantCode: apperr.CodeAccessMemberRequired,
		},
		"已解散公會對會長也回找不到": {
			actor:    memberActor,
			isActive: false,
			role:     domain.RoleLeader,
			wantCode: domain.ErrNotFound.Code,
		},
		"非成員回找不到（不洩漏存在與否）": {
			actor:    memberActor,
			isActive: true,
			role:     "",
			wantCode: domain.ErrNotFound.Code,
		},
		"非成員的管理員也不能透過一般端點修改他人的公會": {
			actor:    adminActor,
			isActive: true,
			role:     "",
			wantCode: domain.ErrNotFound.Code,
		},
		"一般成員回權限不足": {
			actor:    memberActor,
			isActive: true,
			role:     domain.RoleMember,
			wantCode: domain.ErrForbidden.Code,
		},
		"幹部不能編輯或解散公會": {
			actor:    memberActor,
			isActive: true,
			role:     domain.RoleOfficer,
			wantCode: domain.ErrForbidden.Code,
		},
		"會長可以編輯與解散": {
			actor:    memberActor,
			isActive: true,
			role:     domain.RoleLeader,
		},
	}

	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			for _, fn := range []func(domain.Actor, bool, domain.Role) error{domain.CanUpdate, domain.CanDisband} {
				err := fn(tc.actor, tc.isActive, tc.role)
				if tc.wantCode == "" {
					require.NoError(t, err)
					continue
				}
				testkit.RequireCode(t, err, tc.wantCode)
			}
		})
	}
}

func TestPolicy_CanSubscribeRoom(t *testing.T) {
	cases := map[string]struct {
		role         domain.Role
		officersOnly bool
		want         bool
	}{
		"非成員不可訂閱公會房":  {role: "", officersOnly: false, want: false},
		"非成員不可訂閱幹部房":  {role: "", officersOnly: true, want: false},
		"一般成員可訂閱公會房":  {role: domain.RoleMember, officersOnly: false, want: true},
		"一般成員不可訂閱幹部房": {role: domain.RoleMember, officersOnly: true, want: false},
		"幹部可訂閱公會房":    {role: domain.RoleOfficer, officersOnly: false, want: true},
		"幹部可訂閱幹部房":    {role: domain.RoleOfficer, officersOnly: true, want: true},
		"會長可訂閱公會房":    {role: domain.RoleLeader, officersOnly: false, want: true},
		"會長可訂閱幹部房":    {role: domain.RoleLeader, officersOnly: true, want: true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, tc.want, domain.CanSubscribeRoom(tc.role, tc.officersOnly))
		})
	}
}
