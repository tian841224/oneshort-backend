// 用途：驗證公會入會與審核的容量邊界、成員授權與交接事件。

package domain_test

import (
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/guild/domain"
	"github.com/tian841224/oneshort-backend/internal/testkit"
)

func TestMembership_KickPolicy(t *testing.T) {
	actor := domain.Actor{HasSession: true, IsMemberAccount: true, IsAdmin: true}
	for _, tc := range []struct {
		role, target domain.Role
		allowed      bool
	}{
		{domain.RoleLeader, domain.RoleOfficer, true},
		{domain.RoleLeader, domain.RoleMember, true},
		{domain.RoleOfficer, domain.RoleMember, true},
		{domain.RoleOfficer, domain.RoleLeader, false},
		{domain.RoleOfficer, domain.RoleOfficer, false},
		{domain.RoleMember, domain.RoleMember, false},
		{domain.RoleLeader, domain.RoleLeader, false},
	} {
		t.Run(string(tc.role)+"-"+string(tc.target), func(t *testing.T) {
			err := domain.CanKick(actor, tc.role, tc.target)
			if tc.allowed {
				require.NoError(t, err)
			} else {
				testkit.RequireCode(t, err, "GUILD_FORBIDDEN")
			}
		})
	}
	testkit.RequireCode(t, domain.CanKick(actor, "", domain.RoleMember), "GUILD_NOT_FOUND")
	testkit.RequireCode(t, domain.CanKick(actor, domain.RoleLeader, ""), "GUILD_MEMBER_NOT_FOUND")
}

func TestMembership_JoinAndReview(t *testing.T) {
	id, applicant, requestID := uuid.New(), uuid.New(), uuid.New()
	capacity := int32(2)
	g := domain.Rehydrate(domain.Snapshot{ID: id, IsActive: true, Capacity: &capacity, JoinMode: domain.JoinModeApproval})
	out, err := g.RequestJoin(applicant, requestID, false, 2)
	require.NoError(t, err)
	require.Equal(t, domain.JoinPending, out)
	require.Equal(t, []domain.Event{domain.JoinRequestCreated{GuildID: id, RequestID: requestID}}, g.PullEvents())
	err = g.ReviewJoinRequest(requestID, applicant, domain.ReviewAccept, nil, 2)
	testkit.RequireCode(t, err, "GUILD_FULL")
	require.Empty(t, g.PullEvents())
	reason := strings.Repeat("字", 501)
	err = g.ReviewJoinRequest(requestID, applicant, domain.ReviewReject, &reason, 2)
	testkit.RequireCode(t, err, "GUILD_INVALID")
	require.Empty(t, g.PullEvents())
	require.NoError(t, g.ReviewJoinRequest(requestID, applicant, domain.ReviewAccept, nil, 1))
	require.Equal(t, []domain.Event{
		domain.MemberJoined{GuildID: id, AccountID: applicant},
		domain.JoinRequestReviewed{GuildID: id, AccountID: applicant, RequestID: requestID, Status: "ACCEPTED"},
	}, g.PullEvents())
	require.Empty(t, g.PullEvents())
}

func TestMembership_TransferAndRoleChanges(t *testing.T) {
	id, leader, target := uuid.New(), uuid.New(), uuid.New()
	g := domain.Rehydrate(domain.Snapshot{ID: id, IsActive: true})
	actor := domain.Actor{HasSession: true, IsMemberAccount: true}
	testkit.RequireCode(t, g.Transfer(actor, leader, domain.RoleMember, target, domain.RoleOfficer), "GUILD_FORBIDDEN")
	testkit.RequireCode(t, g.Transfer(actor, leader, domain.RoleLeader, leader, domain.RoleLeader), "GUILD_FORBIDDEN")
	testkit.RequireCode(t, g.ChangeRole(actor, domain.RoleLeader, target, domain.RoleMember, domain.RoleLeader), "GUILD_INVALID")
	require.Empty(t, g.PullEvents())
	require.NoError(t, g.ChangeRole(actor, domain.RoleLeader, target, domain.RoleMember, domain.RoleMember))
	require.Empty(t, g.PullEvents())
	require.NoError(t, g.Transfer(actor, leader, domain.RoleLeader, target, domain.RoleOfficer))
	require.Equal(t, []domain.Event{
		domain.MemberRoleChanged{GuildID: id, AccountID: leader, Previous: domain.RoleLeader, Role: domain.RoleMember},
		domain.MemberRoleChanged{GuildID: id, AccountID: target, Previous: domain.RoleOfficer, Role: domain.RoleLeader},
	}, g.PullEvents())
}

func TestMembership_MergeAccounts(t *testing.T) {
	guildID, sourceID, targetID := uuid.New(), uuid.New(), uuid.New()
	earlier := testkit.DefaultNow
	later := earlier.Add(time.Hour)
	left := domain.MemberLeft{GuildID: guildID, AccountID: sourceID}
	for _, tc := range []struct {
		source, target, want domain.Role
		joinedAt             time.Time
		events               []domain.Event
	}{
		{domain.RoleLeader, "", domain.RoleLeader, later, []domain.Event{left, domain.MemberJoined{GuildID: guildID, AccountID: targetID}}},
		{domain.RoleOfficer, domain.RoleMember, domain.RoleOfficer, earlier, []domain.Event{left, domain.MemberRoleChanged{
			GuildID: guildID, AccountID: targetID, Previous: domain.RoleMember, Role: domain.RoleOfficer,
		}}},
		{domain.RoleOfficer, domain.RoleLeader, domain.RoleLeader, earlier, []domain.Event{left}},
		{domain.RoleMember, domain.RoleOfficer, domain.RoleOfficer, earlier, []domain.Event{left}},
		{domain.RoleMember, domain.RoleMember, domain.RoleMember, earlier, []domain.Event{left}},
	} {
		t.Run(string(tc.source)+"-"+string(tc.target), func(t *testing.T) {
			source := domain.AccountMembership{AccountID: sourceID, Role: tc.source, JoinedAt: later}
			target := domain.AccountMembership{AccountID: targetID, Role: tc.target, JoinedAt: earlier}
			result := domain.MergeAccounts(guildID, source, target)
			require.Equal(t, tc.want, result.Role)
			require.Equal(t, tc.joinedAt, result.JoinedAt)
			require.Equal(t, tc.events, result.Events)
		})
	}
}
