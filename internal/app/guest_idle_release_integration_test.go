//go:build integration

// 用途：從排程工作驗證訪客離線滿 30 分鐘後釋放席位並清除帳號，以及沒有人執行配對時不會自動建隊。

package app_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/tian841224/oneshort-backend/internal/platform/scheduler"
)

func (s identityServer) runGuestExpiry(t *testing.T) {
	t.Helper()
	require.NoError(t, retentionJob(t, s.container, "identity.guest-expiry").Run(t.Context(), s.clk.Now()))
}

func TestGuestIdle_HeartbeatKeepsSeat(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	room := s.approvalParty(t, guest, s.firstRaidTargetID(t))
	p, err := s.container.Identity.Resolve(t.Context(), guest.token)
	require.NoError(t, err)
	for range 4 * 60 {
		s.clk.Advance(30 * time.Second)
		_, err := s.container.Identity.Touch(t.Context(), p.SessionID)
		require.NoError(t, err)
	}

	s.runGuestExpiry(t)

	require.True(t, s.partyDetail(t, guest, room.ID).Viewer.IsMember, "兩小時只有心跳，席位仍保留")
}

func TestGuestIdle_ReturnWithinTenMinutesKeepsSeat(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	room := s.approvalParty(t, guest, s.firstRaidTargetID(t))
	s.clk.Advance(10 * time.Minute)

	s.runGuestExpiry(t)

	require.True(t, s.partyDetail(t, guest, room.ID).Viewer.IsMember)
}

func TestGuestIdle_ReleasesSeatAndCancelsApplication(t *testing.T) {
	s := newIdentityServer(t)
	host := s.member(t, "IDLEHOST", 80)
	guest, applicant := s.guestActor(t), s.guestActor(t)
	room := s.approvalParty(t, host, s.firstRaidTargetID(t), `"slots":[{},{},{}]`)
	joined, _ := s.apply(t, guest, room.ID, "", http.StatusCreated)
	s.review(t, host, room.ID, joined.ID, "accept", http.StatusOK)
	pending, _ := s.apply(t, applicant, room.ID, "", http.StatusCreated)
	// 近期大廳發言讓申請人的帳號延後清除，才能查到申請的取消原因。
	_, err := s.pool.Exec(t.Context(), `INSERT INTO messaging.chat_messages
		(channel_type,channel_id,sender_character_id,client_msg_id,body,created_at)
		VALUES ('LOBBY',NULL,$1,gen_random_uuid(),'徵隊',$2)`, applicant.characterID, s.clk.Now())
	require.NoError(t, err)
	seated := func() int {
		n := 0
		for _, slot := range s.partyDetail(t, host, room.ID).Slots {
			if slot.Member != nil {
				n++
			}
		}
		return n
	}
	require.Equal(t, 2, seated())

	s.clk.Advance(30 * time.Minute)
	s.runGuestExpiry(t)

	require.Equal(t, 1, seated(), "只剩隊長")
	status, reason := s.applicationStatus(t, pending.ID)
	require.Equal(t, "CANCELLED", status)
	require.Equal(t, "GUEST_EXPIRED", *reason)
	me, _ := s.send(t, http.MethodGet, "/me", randomIP(), guest.token, "")
	require.Equal(t, http.StatusUnauthorized, me.status, "逾時後須重新建立訪客")
}

func TestGuestIdle_LoneLeaderClosesParty(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	room := s.approvalParty(t, guest, s.firstRaidTargetID(t))
	s.clk.Advance(30 * time.Minute)

	s.runGuestExpiry(t)

	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM party.parties WHERE id=$1 AND status='CLOSED'`, room.ID))
}

func TestGuestIdle_ExpiredGuestIsPurgedInSameRun(t *testing.T) {
	s := newIdentityServer(t)
	guest := s.guestActor(t)
	s.clk.Advance(30 * time.Minute)

	s.runGuestExpiry(t)

	require.Zero(t, s.retentionCount(t, `SELECT count(*) FROM identity.characters WHERE id=$1`, guest.characterID))
}

// 某位訪客無法標記過期時，同一輪仍要清除其他已過期的訪客，並回報部分失敗讓排程重試。
func TestGuestIdle_ExpiryFailureStillPurges(t *testing.T) {
	s := newIdentityServer(t)
	stuck := s.guestActor(t)
	purgeable := uuid.New()
	s.retentionExec(t, `INSERT INTO identity.accounts (id,kind,created_at,guest_expired_at) VALUES ($1,'GUEST',$2,$2)`, purgeable, s.clk.Now())
	s.retentionExec(t, `CREATE FUNCTION identity.reject_expiry() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION '測試過期失敗'; END $$;
		CREATE TRIGGER reject_expiry BEFORE UPDATE OF guest_expired_at ON identity.accounts FOR EACH ROW EXECUTE FUNCTION identity.reject_expiry()`)
	s.clk.Advance(30 * time.Minute)

	err := retentionJob(t, s.container, "identity.guest-expiry").Run(t.Context(), s.clk.Now())

	require.ErrorIs(t, err, scheduler.ErrPartial)
	require.Zero(t, s.retentionCount(t, `SELECT count(*) FROM identity.accounts WHERE id=$1`, purgeable))
	require.Equal(t, 1, s.retentionCount(t, `SELECT count(*) FROM identity.characters WHERE id=$1`, stuck.characterID))
}

func TestGuildMatching_NothingIsCreatedOnThursdayMorning(t *testing.T) {
	f := newMatchingFixture(t) // 台北時間週四 08:00，名冊與偏好都足以成團。

	f.runTimedJobs(t)

	f.requireGuildCount(t, 0, "SELECT count(*) FROM guild.guild_match_runs")
	f.requireGuildCount(t, 0, "SELECT count(*) FROM party.parties")
}
